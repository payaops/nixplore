package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/pflag"

	"nixplore/internal/app"
	"nixplore/internal/cloud"
	"nixplore/internal/runner"
	"nixplore/internal/store"
)

// buildOptions say where a server runs Nix, and how much.
type buildOptions struct {
	on, socket, tokenFile, size, location string
	limits                                app.Limits // -1 when nothing was chosen
}

func (o *buildOptions) flags(f *pflag.FlagSet) {
	f.StringVar(&o.on, "build-on", "here", "where Nix runs for the accounts: here, vm for a new virtual machine for each job, or hetzner or digitalocean for a new server there for each job")
	f.StringVar(&o.socket, "build-socket", "/run/nixplore-build.sock", "with --build-on vm: socket of the service that starts the virtual machines")
	f.StringVar(&o.tokenFile, "build-token-file", "", "with --build-on hetzner or digitalocean: file with an API token of the account that pays")
	f.StringVar(&o.size, "build-size", "", "with --build-on hetzner or digitalocean: size of the servers; the cheapest with 4 cores and 8 GiB of memory by default")
	f.StringVar(&o.location, "build-location", "", "with --build-on hetzner or digitalocean: location of the servers; the cheapest by default")
	p := app.PublicLimits
	for _, x := range []struct {
		value *int
		name  string
		usage string
		open  int
	}{
		{&o.limits.Minutes, "limit-minutes", "minutes of builds that each account has in 24 hours", p.Minutes},
		{&o.limits.AllMinutes, "limit-all-minutes", "minutes of builds that all accounts together have in 24 hours", p.AllMinutes},
		{&o.limits.JobMinutes, "limit-job-minutes", "minutes until a job is stopped", p.JobMinutes},
		{&o.limits.Jobs, "limit-jobs", "jobs of an account that run at the same time", p.Jobs},
		{&o.limits.Waiting, "limit-waiting", "jobs of an account that wait or run", p.Waiting},
		{&o.limits.StorageMiB, "limit-storage", "MiB of flakes, uploads and images that each account can keep", p.StorageMiB},
		{&o.limits.KeepDays, "keep-days", "days until images are deleted", p.KeepDays},
		{&o.limits.Flakes, "limit-flakes", "flakes that each account can have", p.Flakes},
	} {
		usage := x.usage + "; 0 for no limit"
		if x.open > 0 {
			usage += fmt.Sprintf(", which is the default without --sign-up-role builder, and %d with it", x.open)
		}
		f.IntVar(x.value, x.name, -1, usage)
		f.Lookup(x.name).DefValue = "0" // not shown
	}
}

func (o *buildOptions) config(cfg *app.Config) error {
	invalid := func(format string, args ...any) error {
		return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf(format, args...)}
	}
	public := cfg.NewRole == store.Builder
	switch o.on {
	case "", "here":
		if public {
			return invalid("--sign-up-role builder lets everybody on the internet run programs. On this machine they could read the accounts, keys and tokens of nixplore, " +
				"so each job needs a machine of its own: add --build-on vm, hetzner or digitalocean, or use --sign-up-role member")
		}
		if o.tokenFile != "" || o.size != "" || o.location != "" {
			return invalid("--build-token-file, --build-size and --build-location need --build-on hetzner or digitalocean")
		}
	case "vm":
		if o.socket == "" {
			return invalid("--build-on vm needs --build-socket")
		}
		cfg.Builds = &runner.VM{Socket: o.socket}
	default:
		p, ok := cloud.Find(cloud.Providers(), cloud.ID(o.on))
		if !ok {
			return invalid("--build-on is here, vm, hetzner or digitalocean, not %q", o.on)
		}
		x := p.About()
		if o.tokenFile == "" {
			return invalid("--build-on %s needs --build-token-file with an API token that has %s. Create one at %s", x.ID, strings.TrimSuffix(x.TokenRights, "."), x.TokenPage)
		}
		token, err := secretFrom("build-token-file", o.tokenFile)
		if err != nil {
			return err
		}
		id, err := app.Instance(cfg.Dir)
		if err != nil {
			return err
		}
		cfg.Builds = &runner.Cloud{Provider: p, Token: token, Size: o.size, Location: o.location, Instance: id}
	}
	std := app.Limits{}
	if public {
		std = app.PublicLimits
	}
	l := o.limits
	for _, x := range []struct {
		value *int
		std   int
	}{{&l.Minutes, std.Minutes}, {&l.AllMinutes, std.AllMinutes}, {&l.JobMinutes, std.JobMinutes}, {&l.Jobs, std.Jobs}, {&l.Waiting, std.Waiting}, {&l.StorageMiB, std.StorageMiB}, {&l.KeepDays, std.KeepDays}, {&l.Flakes, std.Flakes}} {
		if *x.value < 0 {
			*x.value = x.std
		}
	}
	cfg.Limits = l
	return nil
}
