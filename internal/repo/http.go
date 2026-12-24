package repo

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ServeInfo answers the first request of a clone or fetch. Repositories can
// only be read.
func (r *Repo) ServeInfo(w http.ResponseWriter, req *http.Request) {
	if s := req.URL.Query().Get("service"); s != "git-upload-pack" {
		http.Error(w, "nixplore repositories are read-only, change the flake in nixplore instead", http.StatusForbidden)
		return
	}
	env, v2 := protocol(req)
	cmd, err := command(req.Context(), env, "upload-pack", "--stateless-rpc", "--advertise-refs", r.Dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
	w.Header().Set("Cache-Control", "no-cache")
	if !v2 {
		io.WriteString(w, "001e# service=git-upload-pack\n0000")
	}
	cmd.Stdout = w
	cmd.Run()
}

// ServePack sends the objects the client asks for.
func (r *Repo) ServePack(w http.ResponseWriter, req *http.Request) {
	var body io.Reader = http.MaxBytesReader(w, req.Body, 16<<20)
	if req.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body = io.LimitReader(z, 64<<20)
	}
	env, _ := protocol(req)
	cmd, err := command(req.Context(), env, "upload-pack", "--stateless-rpc", r.Dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	cmd.Stdin, cmd.Stdout = body, flusher{w}
	cmd.Run()
}

func protocol(req *http.Request) (env []string, v2 bool) {
	env = append(env, isolated...)
	if p := req.Header.Get("Git-Protocol"); p != "" && strings.Trim(p, "abcdefghijklmnopqrstuvwxyz0123456789=:") == "" {
		env = append(env, fmt.Sprintf("GIT_PROTOCOL=%s", p))
		v2 = strings.Contains(p, "version=2")
	}
	return env, v2
}

// flusher sends progress messages at once.
type flusher struct{ http.ResponseWriter }

func (f flusher) Write(p []byte) (int, error) {
	n, err := f.ResponseWriter.Write(p)
	http.NewResponseController(f.ResponseWriter).Flush()
	return n, err
}
