package cli

import (
	"os"

	"github.com/spf13/cobra"

	"nixplore/internal/app"
	"nixplore/internal/runner"
)

// buildMachine adds the command behind the virtual machines for builds. The
// service of the machines runs it, and so does ssh to connect to one.
func (c *cli) buildMachine(root *cobra.Command) {
	var m runner.Machines
	var socket, key string
	cmd := c.command(root, command{use: "build-machine", short: "Run a virtual machine for one build", group: "Server", min: 0, max: 0,
		long: "Starts a virtual machine for the SSH connection on standard input and output, and removes it when the connection ends. " +
			"The NixOS module starts it for nixplore serve --build-on vm, you do not need it yourself.",
		run: func(cmd *cobra.Command, args []string) error {
			if socket != "" {
				return runner.Connect(socket, key, c.in, c.out)
			}
			if m.Image == "" {
				return &app.Problem{Code: app.Invalid, Message: "--image is missing"}
			}
			return m.Serve(cmd.Context(), c.in, c.out, os.Stderr)
		}})
	cmd.Hidden = true
	f := cmd.Flags()
	f.StringVar(&m.Image, "image", "", "folder with the system of the machine")
	f.IntVar(&m.MemoryMiB, "memory", 8192, "memory in MiB")
	f.IntVar(&m.Cores, "cores", 4, "processor cores")
	f.IntVar(&m.DiskGiB, "disk", 60, "size of the disk in GiB")
	f.BoolVar(&m.Open, "open-network", false, "start it although it can reach this computer and its network, for tests")
	f.StringVar(&socket, "connect", "", "connect to the service at this socket instead")
	f.StringVar(&key, "key", "", "with --connect: file with the public key that may log in")
}
