package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"nixplore/internal/deploy"
)

// VM uses virtual machines on this computer. A service of its own starts one
// for every connection to its socket, see nix/module.nix, so that a program
// that breaks out of the machine does not find the data of nixplore.
type VM struct {
	Socket  string
	Program string // the command nixplore; this program when it is empty
}

// Title describes the machines.
func (v *VM) Title() string { return "a new virtual machine" }

// Start connects to the socket and waits for the machine.
func (v *VM) Start(ctx context.Context, _ int64, log func(string)) (*Machine, error) {
	id, err := newIdentity()
	if err != nil {
		return nil, err
	}
	self := v.Program
	if self == "" {
		if self, err = os.Executable(); err != nil {
			id.remove()
			return nil, err
		}
	}
	var words []string
	for _, w := range []string{self, "build-machine", "--connect", v.Socket, "--key", id.key() + ".pub"} {
		words = append(words, strings.ReplaceAll(deploy.Quote(w), "%", "%%"))
	}
	conn, err := deploy.Dial(ctx, deploy.Host{Address: "root@build-machine", Key: id.key(), KnownHosts: id.knownHosts(), Proxy: strings.Join(words, " "), Patience: 10 * time.Minute})
	if err != nil {
		id.remove()
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, fmt.Errorf("the virtual machine for this job does not start; its log is in the journal of nixplore-build@: %w", err)
	}
	return NewMachine(ctx, conn, id.remove, log)
}

// Sweep has nothing to do: a machine ends together with its connection.
func (v *VM) Sweep(context.Context, func() []int64) error { return nil }

// Connect joins standard input and output with the socket of the service and
// tells the new machine which key may log in.
func Connect(socket, keyFile string, in io.Reader, out io.Writer) error {
	key, err := os.ReadFile(keyFile)
	if err != nil {
		return err
	}
	c, err := net.Dial("unix", socket)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.Write([]byte(strings.TrimSpace(string(key)) + "\n")); err != nil {
		return err
	}
	return join(in, out, c)
}

// join copies in both directions until one side ends.
func join(in io.Reader, out io.Writer, c io.ReadWriter) error {
	done := make(chan error, 2)
	go func() { _, err := io.Copy(c, in); done <- err }()
	go func() { _, err := io.Copy(out, c); done <- err }()
	return <-done
}

// Machines says what the virtual machines are like.
type Machines struct {
	Image     string // folder with kernel, initrd, store and cmdline
	MemoryMiB int
	Cores     int
	DiskGiB   int
	// Open starts machines although they reach the network of this computer,
	// for tests.
	Open bool
}

// closed makes sure that the firewall of the service works: what this process
// can reach, the machine can reach as well. systemd says nothing when the
// kernel does not support it, as in many containers.
func closed() error {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		return err
	}
	defer l.Close()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	open := make(chan string, len(addresses))
	for _, a := range addresses {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.IsLinkLocalUnicast() {
			open <- ""
			continue
		}
		go func() {
			c, err := net.DialTimeout("tcp", net.JoinHostPort(n.IP.String(), strconv.Itoa(l.Addr().(*net.TCPAddr).Port)), time.Second)
			if err != nil {
				open <- ""
				return
			}
			c.Close()
			open <- n.IP.String()
		}()
	}
	for range addresses {
		if ip := <-open; ip != "" {
			return fmt.Errorf("the firewall of this service does not work: a virtual machine could reach this computer at %s, so none is started. "+
				"The settings IPAddressDeny and RestrictNetworkInterfaces of systemd need BPF, which containers often do not allow. "+
				"Give the machines a network of their own, on NixOS with services.nixplore.builds.ownNetwork, or use a server that is not a container, or --build-on with a cloud provider", ip)
		}
	}
	return nil
}

// Serve starts a machine for the connection on standard input and output, and
// removes it when that ends. The first line is the key that may log in.
// This changes the working directory, a process serves only one machine.
func (m Machines) Serve(ctx context.Context, in io.Reader, out, log io.Writer) error {
	r := bufio.NewReader(in)
	key, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(key, "ssh-ed25519 ") || len(key) > 1000 {
		return errors.New("the connection does not start with a key")
	}
	if !m.Open {
		if err := closed(); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "nixplore-build")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// The path of a socket has to be short, so it is relative.
	keyFile, disk, socket := filepath.Join(dir, "key"), filepath.Join(dir, "disk"), "s"
	if err := errors.Join(os.Chdir(dir), os.WriteFile(keyFile, []byte(key), 0o600), os.WriteFile(disk, nil, 0o600), os.Truncate(disk, int64(m.DiskGiB)<<30)); err != nil {
		return err
	}
	cmdline, err := os.ReadFile(filepath.Join(m.Image, "cmdline"))
	if err != nil {
		return err
	}
	program, machine, console := "qemu-system-x86_64", "q35", "ttyS0"
	if runtime.GOARCH == "arm64" {
		program, machine, console = "qemu-system-aarch64", "virt,gic-version=max", "ttyAMA0"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "-nodefaults", "-no-user-config", "-display", "none", "-no-reboot",
		"-machine", machine+",accel=kvm:tcg", "-cpu", "max", "-m", strconv.Itoa(m.MemoryMiB), "-smp", strconv.Itoa(m.Cores),
		"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny",
		"-kernel", filepath.Join(m.Image, "kernel"), "-initrd", filepath.Join(m.Image, "initrd"),
		"-append", strings.TrimSpace(string(cmdline))+" console="+console,
		"-drive", "if=none,id=store,format=raw,readonly=on,file="+filepath.Join(m.Image, "store"), "-device", "virtio-blk-pci,drive=store,serial=store",
		"-drive", "if=none,id=disk,format=raw,cache=unsafe,discard=unmap,file="+disk, "-device", "virtio-blk-pci,drive=disk,serial=disk",
		"-device", "virtio-serial-pci", "-chardev", "socket,id=ssh,server=on,wait=off,path="+socket, "-device", "virtserialport,chardev=ssh,name=nixplore",
		"-netdev", "user,id=net", "-device", "virtio-net-pci,netdev=net", "-device", "virtio-rng-pci",
		"-fw_cfg", "name=opt/nixplore/key,file="+keyFile, "-serial", "stdio")
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	var c net.Conn
	for c == nil {
		if c, err = net.Dial("unix", socket); err == nil {
			break
		}
		select {
		case err := <-ended:
			return fmt.Errorf("%s ended: %w", program, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	defer c.Close()
	joined := make(chan error, 1)
	go func() { joined <- join(r, out, c) }()
	select {
	case err = <-ended:
		return err
	case <-joined:
	case <-ctx.Done():
	}
	cancel()
	<-ended
	return nil
}
