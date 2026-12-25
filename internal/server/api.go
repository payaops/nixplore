package server

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nixplore/internal/agent"
	"nixplore/internal/app"
	"nixplore/internal/secret"
	"nixplore/internal/store"
)

const (
	maxBody = 16 << 20
	// maxUpload is for requests with files, which are encoded as base64.
	maxUpload = 48 << 20
)

// bodyLimit is how much an operation may be sent.
func bodyLimit(r *http.Request, op string) int64 {
	if (op == "upload_file" || op == "import_flake") && app.ActorFrom(r.Context()).Allowed(store.WriteScope) {
		return maxUpload
	}
	return maxBody
}

func (s *Server) apiRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1", s.apiList)
	m.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		doc := openapi(documented(app.ActorFrom(r.Context())))
		doc["servers"] = []any{map[string]any{"url": s.base(r) + "/api/v1"}}
		writeJSON(w, http.StatusOK, doc)
	})
	m.HandleFunc("POST /api/login", s.apiLogin)
	m.HandleFunc("GET /api/v1/{op}", s.apiGet)
	m.HandleFunc("POST /api/v1/{op}", s.apiPost)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, &app.Problem{Code: app.NotFound, Message: "there is nothing at this address; GET /api/v1 lists the operations"})
	})

	tools := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		who := app.ActorFrom(r.Context())
		return agent.New(agent.Tools(who), func(ctx context.Context, o *app.Op, in json.RawMessage) (any, error) {
			return s.app.Call(app.WithActor(ctx, who), o.Name, in)
		})
	}, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true}) // the origin is checked for all requests
	m.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if app.ActorFrom(r.Context()).User == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="nixplore"`)
			http.Error(w, "this needs an access token, create one in the settings or with: nixplore token create NAME", http.StatusUnauthorized)
			return
		}
		tools.ServeHTTP(w, r)
	})
}

// apiLogin exchanges a name and a password for an access token. The command
// line uses it.
func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Password, Client string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		s.fail(w, r, &app.Problem{Code: app.Invalid, Message: "send name and password as JSON"})
		return
	}
	session, _, err := s.login(r, in.Name, in.Password)
	if err == nil {
		defer s.app.Store.DeleteSession(r.Context(), secret.Digest(session))
		var who app.Actor
		if who, err = s.app.Authenticate(r.Context(), session); err == nil {
			var t *app.NewToken
			if t, err = s.app.CreateToken(app.WithActor(r.Context(), who), app.TokenRequest{Name: strings.TrimSpace("nixplore login " + in.Client), Scope: store.AdminScope}); err == nil {
				writeJSON(w, http.StatusOK, t)
				return
			}
		}
	}
	s.fail(w, r, err)
}

// call performs an operation for the REST API.
func (s *Server) call(w http.ResponseWriter, r *http.Request, in json.RawMessage) {
	out, err := s.app.Call(r.Context(), r.PathValue("op"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiPost(w http.ResponseWriter, r *http.Request) {
	// Forms on other sites cannot send this type.
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" && r.ContentLength != 0 {
		s.fail(w, r, &app.Problem{Code: app.Invalid, Message: "send the parameters as application/json"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit(r, r.PathValue("op"))))
	if err != nil {
		s.fail(w, r, &app.Problem{Code: app.Invalid, Message: "the request is too large"})
		return
	}
	s.call(w, r, body)
}

// apiGet performs operations that only read, with the parameters in the
// address.
func (s *Server) apiGet(w http.ResponseWriter, r *http.Request) {
	o := app.Lookup(r.PathValue("op"))
	if o == nil {
		s.fail(w, r, &app.Problem{Code: app.NotFound, Message: "there is no operation " + r.PathValue("op") + "; GET /api/v1 lists them"})
		return
	}
	if !o.ReadOnly() {
		if err := app.ActorFrom(r.Context()).Check(o.Scope); err != nil {
			s.fail(w, r, err)
			return
		}
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": app.Problem{Code: app.Invalid, Message: o.Name + " changes something, use POST"}})
		return
	}
	in := map[string]any{}
	for name, values := range r.URL.Query() {
		in[name] = fromQuery(o.In.Properties[name], values)
	}
	data, _ := json.Marshal(in)
	s.call(w, r, data)
}

// fromQuery converts a parameter to the type the schema asks for.
func fromQuery(schema *jsonschema.Schema, values []string) any {
	is := func(t string) bool { return schema != nil && (schema.Type == t || slices.Contains(schema.Types, t)) }
	v := values[0]
	switch {
	case is("array"):
		if len(values) == 1 {
			return strings.Split(v, ",")
		}
		return values
	case is("integer"):
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	case is("boolean"):
		return v != "false" && v != "0"
	case is("object"):
		if json.Valid([]byte(v)) {
			return json.RawMessage(v)
		}
	}
	return v
}

// Operation describes an operation for programs.
type Operation struct {
	Name        string             `json:"name"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Group       string             `json:"group"`
	Command     string             `json:"command"`
	Scope       string             `json:"scope"`
	ReadOnly    bool               `json:"read_only"`
	Destructive bool               `json:"destructive,omitempty"`
	Input       *jsonschema.Schema `json:"input"`
}

// documented lists the operations that the website explains to somebody. Those
// for administrators are only shown to administrators.
func documented(who app.Actor) []*app.Op {
	var out []*app.Op
	for _, o := range app.Ops() {
		if o.Scope != store.AdminScope || who.Allowed(store.AdminScope) {
			out = append(out, o)
		}
	}
	return out
}

// Operations describes operations of the API.
func Operations(ops []*app.Op) []Operation {
	var out []Operation
	for _, o := range ops {
		out = append(out, Operation{o.Name, o.Title, o.Description, o.Group, "nixplore " + o.Use, string(o.Scope), o.ReadOnly(), o.Destructive, o.In})
	}
	return out
}

func (s *Server) apiList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"about":      "POST /api/v1/NAME with a JSON object performs an operation. Operations that only read also work with GET and query parameters. Log in with the header Authorization: Bearer TOKEN.",
		"openapi":    s.base(r) + "/api/v1/openapi.json",
		"operations": Operations(documented(app.ActorFrom(r.Context()))),
	})
}

// openapi describes the API for tools that generate clients.
func openapi(ops []*app.Op) map[string]any {
	doc := maps.Clone(openapiBase())
	all, paths := doc["paths"].(map[string]any), map[string]any{}
	for _, o := range ops {
		paths["/"+o.Name] = all["/"+o.Name]
	}
	doc["paths"] = paths
	return doc
}

var openapiBase = sync.OnceValue(func() map[string]any {
	paths := map[string]any{}
	problem := map[string]any{"description": "The operation failed", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}}
	for _, o := range app.Ops() {
		body := map[string]any{"required": len(o.In.Required) > 0, "content": map[string]any{"application/json": map[string]any{"schema": o.In}}}
		paths["/"+o.Name] = map[string]any{"post": map[string]any{
			"operationId": o.Name, "summary": o.Title, "description": o.Description, "tags": []string{o.Group}, "requestBody": body,
			"responses": map[string]any{
				"200":     map[string]any{"description": "The result", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{}}}},
				"default": problem,
			},
		}}
	}
	failure, _ := jsonschema.For[struct {
		Error app.Problem `json:"error"`
	}](nil)
	return map[string]any{
		"openapi":  "3.1.0",
		"info":     map[string]any{"title": "nixplore", "version": app.Version, "description": "Make Nix configurations and packages."},
		"security": []any{map[string]any{}, map[string]any{"token": []any{}}},
		"paths":    paths,
		"components": map[string]any{
			"schemas":         map[string]any{"Error": failure},
			"securitySchemes": map[string]any{"token": map[string]any{"type": "http", "scheme": "bearer"}},
		},
	}
})
