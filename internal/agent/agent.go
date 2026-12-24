// Package agent offers the operations of nixplore to AI agents through the
// Model Context Protocol, and explains nixplore to them.
package agent

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nixplore/internal/app"
)

//go:embed guide.md
var guide string

//go:embed cli.md
var commands string

// Guide explains how to work with nixplore from the command line.
func Guide() string { return guide + commands }

// tools is the part of the instructions that is about MCP.
const tools = `
## Tools

Start with list_flakes and list_wizards. Tools that start a job wait up to 45
seconds for it. When the job is still running after that, follow it with
get_job and wait. Large results can be limited, see the parameters.
`

// Call performs an operation.
type Call func(ctx context.Context, o *app.Op, in json.RawMessage) (any, error)

// Tools lists the operations that are offered to an actor. Accounts and
// tokens are not the business of an agent.
func Tools(who app.Actor) []*app.Op {
	var out []*app.Op
	for _, o := range app.Ops() {
		if !o.Account && who.Allowed(o.Scope) {
			out = append(out, o)
		}
	}
	return out
}

// New creates an MCP server with a tool for every operation.
func New(ops []*app.Op, call Call) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "nixplore", Title: "nixplore", Version: app.Version},
		&mcp.ServerOptions{Instructions: guide + tools, Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}})
	for _, o := range ops {
		no, open, destructive := false, o.Open, o.Destructive
		notes := &mcp.ToolAnnotations{Title: o.Title, ReadOnlyHint: o.ReadOnly(), IdempotentHint: o.Idempotent, OpenWorldHint: &open, DestructiveHint: &no}
		if destructive {
			notes.DestructiveHint = &destructive
		}
		s.AddTool(&mcp.Tool{Name: o.Name, Title: o.Title, Description: o.Description, InputSchema: o.In, Annotations: notes}, handler(o, call))
	}
	return s
}

// patience is how long a tool waits for the job it started. Many clients give
// up on a call after a minute.
const patience = 45 * time.Second

func handler(o *app.Op, call Call) mcp.ToolHandler {
	return func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		out, err := call(ctx, o, r.Params.Arguments)
		if j, ok := out.(*app.JobView); ok && err == nil && !j.Status.Done() && o.Name != "get_job" {
			out, err = follow(ctx, r, j, call)
		}
		if err != nil {
			return result(map[string]any{"error": app.Describe(err)}, true)
		}
		return result(out, false)
	}
}

// follow waits for a job and reports its progress.
func follow(ctx context.Context, r *mcp.CallToolRequest, j *app.JobView, call Call) (any, error) {
	get := app.Lookup("get_job")
	end := time.Now().Add(patience)
	last, seen := "", j.Seen
	for {
		// It returns when a step changes. An older server only knows the end.
		ask := app.JobRequest{ID: j.ID, Wait: 3, Seen: seen, NoLog: true}
		if left := int(time.Until(end).Seconds()); seen != "" {
			ask.Wait = max(1, left)
		}
		in, _ := json.Marshal(ask)
		out, err := call(ctx, get, in)
		if err != nil {
			return nil, err
		}
		v := out.(*app.JobView)
		if seen = v.Seen; v.Status.Done() || time.Now().After(end) {
			in, _ = json.Marshal(app.JobRequest{ID: j.ID, Tail: 30})
			return call(ctx, get, in)
		}
		if token := r.Params.GetProgressToken(); token != nil {
			done, now := 0, v.Title
			for _, s := range v.Steps {
				if s.Status.Done() {
					done++
				} else if s.Status == "running" {
					now = s.Title
				}
			}
			if text := fmt.Sprint(done, now); text != last {
				last = text
				r.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Message: now, Progress: float64(done), Total: float64(len(v.Steps))})
			}
		}
	}
}

// result is a compact JSON document. Agents pay for every character.
func result(v any, failed bool) (*mcp.CallToolResult, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSpace(b.String())}}, IsError: failed}, nil
}
