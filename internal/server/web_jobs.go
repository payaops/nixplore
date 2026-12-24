package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"nixplore/internal/app"
	"nixplore/internal/jobs"
	"nixplore/internal/store"
)

// jobStep is a step together with its output.
type jobStep struct {
	store.Step
	Log  []jobs.Line
	More int // lines that were left out
}

// Open reports whether the output is shown right away.
func (x jobStep) Open() bool { return x.Status == store.Running || x.Status == store.Failed }

// maxLog limits the lines of a step on the page.
const maxLog = 1500

type jobPage struct {
	*app.JobView
	Steps   []jobStep
	Problem *app.Problem
	Mine    bool

	// The result, depending on the kind of the job.
	Check      *app.CheckResult
	Release    *store.Release
	Image      *app.ImageResult
	Deployment *app.Deployment
	Text       string
}

func (s *Server) loadJob(r *http.Request) (*jobPage, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, &app.Problem{Code: app.NotFound, Message: "there is no such job"}
	}
	j, err := run[*app.JobView](s, r, "get_job", app.JobRequest{ID: id, Tail: -1})
	if err != nil {
		return nil, err
	}
	p := &jobPage{JobView: j}
	logs := map[string][]jobs.Line{}
	for _, l := range j.Log {
		logs[l.Step] = append(logs[l.Step], l)
	}
	for _, st := range j.Job.Steps {
		x := jobStep{Step: st, Log: logs[st.ID]}
		if n := len(x.Log); n > maxLog {
			x.More, x.Log = n-maxLog, x.Log[n-maxLog:]
		}
		p.Steps = append(p.Steps, x)
	}
	if len(j.Error) > 0 {
		p.Problem = &app.Problem{}
		if json.Unmarshal(j.Error, p.Problem) != nil || p.Problem.Message == "" {
			p.Problem.Message = string(j.Error)
		}
	}
	if len(j.Result) > 0 {
		switch j.Kind {
		case "check", "update":
			p.Check = &app.CheckResult{}
			err = json.Unmarshal(j.Result, p.Check)
		case "release":
			p.Release = &store.Release{}
			err = json.Unmarshal(j.Result, p.Release)
		case "image":
			p.Image = &app.ImageResult{}
			err = json.Unmarshal(j.Result, p.Image)
		case "deploy":
			p.Deployment = &app.Deployment{}
			err = json.Unmarshal(j.Result, p.Deployment)
		default:
			var text string
			if json.Unmarshal(j.Result, &text) == nil {
				p.Text = text
			}
		}
		if err != nil {
			s.log.Warn("the result of a job could not be read", "job", id, "error", err)
		}
	}
	return p, nil
}

func (s *Server) job(w http.ResponseWriter, r *http.Request) error {
	p, err := s.loadJob(r)
	if err != nil {
		return err
	}
	if r.FormValue("part") != "" {
		s.piece(w, p, "job")
		return nil
	}
	s.page(w, http.StatusOK, "job", s.view(w, r, p.Title, p))
	return nil
}

// jobMore sends what is new since the last request: the state of the steps
// and further output. The request waits for that, so output shows up right
// away, and the page sends the next one as soon as it has the answer.
func (s *Server) jobMore(w http.ResponseWriter, r *http.Request) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	from, _ := strconv.ParseInt(r.FormValue("from"), 10, 64)
	in := app.JobRequest{ID: id, From: from, Seen: r.FormValue("seen"), Wait: patience, Tail: -1}
	j, err := run[*app.JobView](s, r, "get_job", in)
	pause := 0
	if p := new(app.Problem); errors.As(err, &p) && p.Code == app.Limited {
		// Too many pages wait already, so this one asks now and then.
		in.Wait, pause = 0, 5
		j, err = run[*app.JobView](s, r, "get_job", in)
	}
	if err != nil {
		return err
	}
	if j.Status.Done() || number(r, "steps") != len(j.Job.Steps) {
		// Draw everything again, with the result or the new steps.
		w.Header().Set("HX-Retarget", "#job")
		w.Header().Set("HX-Reswap", "outerHTML")
		p, err := s.loadJob(r)
		if err != nil {
			return err
		}
		s.piece(w, p, "job")
		return nil
	}
	logs := map[string][]jobs.Line{}
	for _, l := range j.Log {
		logs[l.Step] = append(logs[l.Step], l)
	}
	s.piece(w, data{"Job": j, "Pause": pause, "Steps": j.Job.Steps, "Logs": logs}, "job-more")
	return nil
}

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, err := run[*app.JobView](s, r, "cancel_job", app.JobRef{ID: id}); err != nil {
		return err
	}
	return leave(w, r, fmt.Sprintf("/jobs/%d", id))
}
