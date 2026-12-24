package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"nixplore/internal/app"
	"nixplore/internal/store"
)

// followJob adds the command that shows a job while it runs.
func (c *cli) followJob(root *cobra.Command) {
	c.command(parent(root, []string{"job"}, "Jobs"), command{use: "follow ID", short: "Show the output of a job while it runs", min: 1, max: 1,
		long: "Prints the output of a job from the start, and everything that is added until the job ends. Ctrl+C stops only this command, the job continues.",
		run: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return &app.Problem{Code: app.Invalid, Message: fmt.Sprintf("%q is not the number of a job, see: nixplore job list", args[0])}
			}
			v, err := c.call(cmd.Context(), app.Lookup("get_job"), map[string]any{"id": id, "no_log": true})
			if err != nil {
				return err
			}
			c.looking, c.verbose = true, true
			return c.follow(cmd.Context(), v.(*app.JobView))
		}})
}

// watch prints changes as they happen, until Ctrl+C or until the time of
// --wait is over.
func (c *cli) watch(ctx context.Context, o *app.Op, in map[string]any) error {
	var ask app.WatchRequest
	data, err := json.Marshal(in)
	if err == nil {
		err = json.Unmarshal(data, &ask)
	}
	if err != nil {
		return err
	}
	if ask.Wait > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, time.Duration(ask.Wait)*time.Second)
		defer stop()
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	s := c.style
	line := func(at time.Time, flake, text string) {
		if ask.Flake == "" && flake != "" {
			text = s.bold(flake) + "  " + text
		}
		c.printf("%s  %s\n", s.dim(at.Local().Format("15:04:05")), text)
	}
	jobs, release := map[int64]store.Status{}, 0
	for first := ask.Seen == ""; ; first = false {
		ask.Wait = 25
		data, _ := json.Marshal(ask)
		out, err := c.backend.call(ctx, o, data)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		v := out.(*app.Changes)
		if first {
			what := "everything of yours"
			if v.Flake != "" {
				what = v.Flake
			}
			fmt.Fprintln(c.err, s.dim("Following "+what+". Stop with Ctrl+C."))
		}
		if ask.Flake != "" {
			ask.Flake = v.Flake // it may have a new name
		}
		for _, e := range v.Edits {
			line(e.Created, e.Flake, strings.ReplaceAll(e.Summary, "\n", "\n          "))
		}
		if v.Release > release && !first {
			line(time.Now(), v.Flake, s.green(fmt.Sprintf("v%d is released", v.Release)))
		}
		release = v.Release
		for i := len(v.Jobs) - 1; i >= 0; i-- {
			j := v.Jobs[i]
			if old := jobs[j.ID]; old != j.Status && !(first && j.Status.Done()) {
				line(time.Now(), "", fmt.Sprintf("%s  %s  %s", j.Title, c.status(string(j.Status)), s.dim(fmt.Sprintf("job %d", j.ID))))
			}
			jobs[j.ID] = j.Status
		}
		ask.Seen = v.Seen
	}
}
