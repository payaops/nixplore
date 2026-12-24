package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"nixplore/internal/cloud"
	"nixplore/internal/deploy"
	"nixplore/internal/repo"
)

// Cloud rents a server for every job.
type Cloud struct {
	Provider cloud.Provider
	Token    string
	Size     string // chosen by its price when it is empty
	Location string
	// Instance tells the machines of several installations apart.
	Instance string
}

// Title describes the machines.
func (c *Cloud) Title() string { return "a new server at " + c.Provider.About().Title }

const (
	minCores  = 4
	minMemory = 7600 // providers count differently
	minDisk   = 75
)

// choose finds the sizes and locations to try, the cheapest first.
func (c *Cloud) choose(ctx context.Context) ([]cloud.Request, error) {
	sizes, err := c.Provider.Sizes(ctx, c.Token)
	if err != nil {
		return nil, err
	}
	type choice struct {
		size  string
		offer cloud.Offer
	}
	var all []choice
	for _, s := range sizes {
		fits := s.System == "x86_64-linux" && s.Cores >= minCores && s.MemoryMiB >= minMemory && s.DiskGB >= minDisk
		if s.ID != c.Size && (c.Size != "" || !fits) {
			continue
		}
		for _, o := range s.Offers {
			if c.Location == "" || o.Location == c.Location {
				all = append(all, choice{s.ID, o})
			}
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%s has no server for builds at the moment. The administrator can choose another size or location", c.Provider.About().Title)
	}
	slices.SortStableFunc(all, func(a, b choice) int {
		switch {
		case a.offer.Hourly < b.offer.Hourly:
			return -1
		case a.offer.Hourly > b.offer.Hourly:
			return 1
		}
		return 0
	})
	var out []cloud.Request
	for _, x := range all[:min(3, len(all))] {
		out = append(out, cloud.Request{Size: x.size, Location: x.offer.Location, Tag: c.tag()})
	}
	return out, nil
}

func (c *Cloud) tag() string           { return "build-" + c.Instance }
func (c *Cloud) name(job int64) string { return fmt.Sprintf("nixplore-%s-%d", c.tag(), job) }

// Start rents a server and prepares it.
func (c *Cloud) Start(ctx context.Context, job int64, log func(string)) (*Machine, error) {
	requests, err := c.choose(ctx)
	if err != nil {
		return nil, c.explain(err)
	}
	id, err := newIdentity()
	if err != nil {
		return nil, err
	}
	hostKey, hostPublic, err := repo.NewKey("nixplore")
	if err != nil {
		id.remove()
		return nil, err
	}
	var s cloud.Server
	for _, r := range requests {
		r.Name, r.Script = c.name(job), cloud.Script(hostKey, hostPublic, id.public)
		// The answer matters even when the job is cancelled meanwhile: a server
		// that exists has to be deleted.
		limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		s, err = c.Provider.Create(limited, c.Token, r)
		cancel()
		if err == nil {
			log(fmt.Sprintf("Started %s in %s", r.Size, r.Location))
			break
		}
		log(fmt.Sprintf("%s in %s: %s", r.Size, r.Location, err))
	}
	if err != nil {
		id.remove()
		return nil, c.explain(err)
	}
	stop := func() {
		id.remove()
		c.delete(s.ID)
	}
	conn, err := Reach(ctx, c.Provider, c.Token, s, hostPublic, deploy.Host{Key: id.key(), KnownHosts: id.knownHosts()}, log)
	if err != nil {
		stop()
		return nil, err
	}
	return NewMachine(ctx, conn, stop, log)
}

// explain keeps details about the account of the administrator away from
// people who build.
func (c *Cloud) explain(err error) error {
	if errors.Is(err, cloud.ErrLogin) {
		return fmt.Errorf("%s refuses the token of this server, tell the administrator", c.Provider.About().Title)
	}
	return err
}

// bootTime is how long a new server may take to answer.
const bootTime = 6 * time.Minute

// Reach waits until a new server has an address and can be logged in to as
// root. known is its host key; it is written to h.KnownHosts.
func Reach(ctx context.Context, p cloud.Provider, token string, s cloud.Server, known string, h deploy.Host, log func(string)) (*deploy.Conn, error) {
	limited, cancel := context.WithTimeoutCause(ctx, bootTime, fmt.Errorf("the new server at %s did not answer in time, try it again", p.About().Title))
	defer cancel()
	for s.IP == "" {
		if err := pause(limited, 3*time.Second); err != nil {
			return nil, err
		}
		next, err := p.Server(limited, token, s.ID)
		switch {
		case err == nil:
			s = next
		case errors.Is(err, cloud.ErrNotFound) || errors.Is(err, cloud.ErrLogin):
			return nil, fmt.Errorf("the new server at %s has disappeared", p.About().Title)
		}
	}
	log("Waiting for " + s.IP)
	fields := strings.Fields(known)
	if err := Trust(h.KnownHosts, s.IP, strings.Join(fields[:2], " ")); err != nil {
		return nil, err
	}
	h.Address, h.Strict = "root@"+s.IP, true
	for {
		// Until the script has run, the server has another host key or does
		// not answer at all.
		conn, err := deploy.Dial(limited, h)
		if err == nil {
			return conn, nil
		}
		if err := pause(limited, 3*time.Second); err != nil {
			return nil, err
		}
	}
}

var trusting sync.Mutex // held while a known_hosts file is rewritten

// Trust writes the key of a machine to a known_hosts file, in place of older
// keys for its address. Providers use addresses again.
func Trust(file, host, key string) error {
	trusting.Lock()
	defer trusting.Unlock()
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var out strings.Builder
	for _, l := range strings.Split(string(data), "\n") {
		if name, _, _ := strings.Cut(l, " "); l != "" && !slices.Contains(strings.Split(name, ","), host) {
			out.WriteString(l + "\n")
		}
	}
	out.WriteString(host + " " + key + "\n")
	return os.WriteFile(file, []byte(out.String()), 0o600)
}

// delete tries for a while. What it does not manage is left to Sweep.
func (c *Cloud) delete(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for {
		err := c.Provider.Delete(ctx, c.Token, id)
		if err == nil || pause(ctx, 5*time.Second) != nil {
			return err
		}
	}
}

// Sweep deletes servers whose job is over. They would cost money forever.
func (c *Cloud) Sweep(ctx context.Context, running func() []int64) error {
	servers, err := c.Provider.List(ctx, c.Token, c.tag())
	if err != nil {
		return err
	}
	jobs := running()
	for _, s := range servers {
		job, ok := strings.CutPrefix(s.Name, "nixplore-"+c.tag()+"-")
		id, bad := strconv.ParseInt(job, 10, 64)
		if !ok || bad != nil || slices.Contains(jobs, id) {
			continue
		}
		err = errors.Join(err, c.Provider.Delete(ctx, c.Token, s.ID))
	}
	return err
}
