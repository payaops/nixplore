package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"nixplore/internal/app"
	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

// follow shows the progress of a job until it ends.
func (c *cli) follow(ctx context.Context, j *app.JobView) error {
	id := j.ID
	get := func(ctx context.Context, in app.JobRequest) (*app.JobView, error) {
		in.ID = id
		data, _ := json.Marshal(in)
		v, err := c.backend.call(ctx, app.Lookup("get_job"), data)
		if err != nil {
			return nil, err
		}
		return v.(*app.JobView), nil
	}
	p := &progress{c: c, s: newStyle(c.err), shown: map[string]store.Status{}, logs: map[string][]string{}}
	if !c.json {
		fmt.Fprintln(c.err, p.s.bold(j.Title))
		if !c.backend.local() {
			fmt.Fprintln(c.err, p.s.dim(fmt.Sprintf("Job %d on the server", id)))
		}
	}
	from, seen := int64(0), ""
	for {
		var v *app.JobView
		var err error
		if c.json {
			v, err = get(ctx, app.JobRequest{Wait: 60, NoLog: true})
		} else if seen != "" {
			v, err = get(ctx, app.JobRequest{From: from, Tail: -1, Seen: seen, Wait: 25})
		} else {
			v, err = get(ctx, app.JobRequest{From: from, Tail: -1})
		}
		if err != nil {
			if ctx.Err() != nil {
				return c.interrupted(id)
			}
			return err
		}
		if !c.json {
			from, seen = v.Next, v.Seen
			p.show(v)
		}
		if v.Status.Done() {
			if c.json {
				if v, err = get(ctx, app.JobRequest{Tail: 100}); err != nil {
					return err
				}
			}
			return c.finished(v, p)
		}
		pause := time.Duration(0)
		if !c.json && seen == "" {
			pause = time.Second // an older server, whose answers do not wait for news
		}
		select {
		case <-ctx.Done():
			return c.interrupted(id)
		case <-time.After(pause):
		}
	}
}

// interrupted stops a job of this process. Jobs on a server continue, and so
// do those that somebody only looks at.
func (c *cli) interrupted(id int64) error {
	if c.looking {
		fmt.Fprintf(c.err, "\nThe job continues. Go on with: nixplore job follow %d\n", id)
		return exit(exitInterrupted)
	}
	if !c.backend.local() {
		fmt.Fprintf(c.err, "\nThe job continues on the server. Go on with: nixplore job follow %d\n", id)
		return exit(exitInterrupted)
	}
	fmt.Fprintln(c.err, "\nStopping")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data, _ := json.Marshal(app.JobRef{ID: id})
	c.backend.call(ctx, app.Lookup("cancel_job"), data)
	return exit(exitInterrupted)
}

type progress struct {
	c     *cli
	s     style
	shown map[string]store.Status
	logs  map[string][]string
	step  string
	place string
}

func (p *progress) show(v *app.JobView) {
	if place := ""; v.Queue != nil {
		if place = v.Queue.String(); place != p.place {
			fmt.Fprintln(p.c.err, p.s.dim(place))
		}
		p.place = place
	}
	p.steps(v, true)
	for _, l := range v.Log {
		p.log(l)
	}
	p.steps(v, false)
}

// steps prints what changed about the steps. Those that begin come before
// their output, all others after it.
func (p *progress) steps(v *app.JobView, begin bool) {
	w := p.c.err
	for _, st := range v.Steps {
		if p.shown[st.ID] == st.Status || begin != (st.Status == store.Running) {
			continue
		}
		p.shown[st.ID] = st.Status
		note := st.Note
		if st.Seconds >= 1 {
			note += fmt.Sprintf(" %s", duration(st.Seconds))
		}
		switch st.Status {
		case store.Running:
			if !isTerminal(w) && !p.c.verbose {
				continue // the end of a step is enough for scripts
			}
			fmt.Fprintf(w, "%s %s\n", p.s.yellow("•"), st.Title)
		case store.Succeeded:
			fmt.Fprintf(w, "%s %s  %s\n", p.s.green("✓"), st.Title, p.s.dim(note))
		case store.Skipped:
			fmt.Fprintf(w, "%s %s  %s\n", p.s.dim("–"), st.Title, p.s.dim(note))
		case store.Cancelled:
			if st.Seconds > 0 {
				fmt.Fprintf(w, "%s %s  %s\n", p.s.dim("–"), st.Title, p.s.dim("stopped"))
			}
		case store.Failed:
			fmt.Fprintf(w, "%s %s  %s\n", p.s.red("✗"), st.Title, note)
			if !p.c.verbose {
				lines := p.logs[st.ID]
				for _, l := range lines[max(0, len(lines)-25):] {
					fmt.Fprintln(w, p.s.dim("  │ "+l))
				}
			}
		}
	}
}

func (p *progress) log(l jobs.Line) {
	if p.c.verbose {
		if p.step != l.Step {
			p.step = l.Step
			fmt.Fprintln(p.c.err, p.s.dim("── "+l.Step))
		}
		fmt.Fprintln(p.c.err, p.s.dim("  │ "+l.Text))
		return
	}
	p.logs[l.Step] = append(p.logs[l.Step], l.Text)
}

func duration(seconds float64) string {
	if seconds < 90 {
		return fmt.Sprintf("(%.0f s)", seconds)
	}
	return fmt.Sprintf("(%.0f min %02.0f s)", float64(int(seconds)/60), float64(int(seconds)%60))
}

// finished prints the result of a job.
func (c *cli) finished(v *app.JobView, p *progress) error {
	if c.json {
		if err := c.print(v); err != nil {
			return err
		}
	} else if v.Status == store.Succeeded {
		if err := c.jobResult(v); err != nil {
			return err
		}
	}
	switch v.Status {
	case store.Succeeded:
		return nil
	case store.Cancelled:
		if !c.json {
			fmt.Fprintln(c.err, "The job was cancelled.")
		}
		return exit(exitInterrupted)
	}
	var e app.Problem
	json.Unmarshal(v.Error, &e)
	if !c.json {
		fmt.Fprintf(c.err, "\n%s %s\n", p.s.red("error:"), e.Message)
		c.explain(c.err, p.s, &e)
	}
	code := exitCode(&e)
	if v.Kind == "check" && code == exitFailed {
		code = exitRejected
	}
	return exit(code)
}
