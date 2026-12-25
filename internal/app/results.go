package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nixplore/internal/store"
)

// expires says when a result is deleted, and whether it is still there.
func (a *App) expires(link string) (time.Time, bool) {
	i, err := os.Lstat(link)
	if err != nil {
		return time.Time{}, false
	}
	if a.Limits.KeepDays <= 0 {
		return time.Time{}, true
	}
	return i.ModTime().Add(time.Duration(a.Limits.KeepDays) * 24 * time.Hour).UTC(), true
}

// dated adds to the result of a job that built an image how long the image can
// be downloaded.
func (a *App) dated(j *store.Job) {
	var res ImageResult
	if j.Kind != "image" || j.Status != store.Succeeded || json.Unmarshal(j.Result, &res) != nil {
		return
	}
	expires, there := a.expires(filepath.Join(a.Dir, "results", fmt.Sprint(j.FlakeID), resultName(res.Unit, res.Format)))
	res.Expires, res.Deleted = expires, !there
	if data, err := json.Marshal(res); err == nil {
		j.Result = data
	}
}

// deleteResult deletes the result of a build. When it is only a link to the
// Nix store of this server, it goes from there as well.
func (a *App) deleteResult(ctx context.Context, path string) error {
	target, _ := os.Readlink(path)
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	if filepath.Dir(target) == "/nix/store" && a.Nix.Available() {
		limited, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		a.Nix.Delete(limited, target) // Nix refuses it when something else needs it
	}
	return nil
}

// deleteResults deletes all results of a flake.
func (a *App) deleteResults(ctx context.Context, f *store.Flake) error {
	entries, err := os.ReadDir(a.resultDir(f))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for _, e := range entries {
		err = errors.Join(err, a.deleteResult(ctx, filepath.Join(a.resultDir(f), e.Name())))
	}
	return errors.Join(err, os.RemoveAll(a.resultDir(f)))
}
