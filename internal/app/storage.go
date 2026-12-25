package app

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"slices"

	"nixplore/internal/model"
	"nixplore/internal/store"
)

const mib = 1 << 20

func folderSize(dir string) int64 {
	total := int64(0)
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil // git may have packed it meanwhile
		}
		if st, err := d.Info(); err == nil {
			total += st.Size()
		}
		return nil
	})
	return total
}

// stored is how many bytes an account uses: flakes with their history and
// releases, uploads and images. Images in the Nix store of this server are not
// counted, nixplore only links to them.
func (a *App) stored(ctx context.Context, user int64) (int64, error) {
	total, err := a.Store.Stored(ctx, user)
	if err != nil {
		return 0, err
	}
	flakes, _, err := a.Store.Flakes(ctx, store.FlakeFilter{Owner: user, All: true, Limit: 100000})
	for _, f := range flakes {
		total += folderSize(a.repoDir(f)) + folderSize(a.resultDir(f))
	}
	return total, err
}

// room makes sure that the actor may store more bytes.
func (a *App) room(ctx context.Context, extra int64) error {
	x := ActorFrom(ctx)
	if x.User == nil {
		return nil
	}
	limit := a.limits(x).StorageMiB
	if limit <= 0 {
		return nil
	}
	used, err := a.stored(ctx, x.User.ID)
	if err != nil || used+extra <= int64(limit)*mib {
		return err
	}
	if err := a.cleanBlobs(ctx, x.User.ID); err != nil {
		return err
	}
	if used, err = a.stored(ctx, x.User.ID); err != nil || used+extra <= int64(limit)*mib {
		return err
	}
	return problem(Limited, "your account may store %d MiB on this server, and %.1f MiB are in use. Delete flakes that you do not need any more, or images and earlier versions with: nixplore results delete FLAKE --history", limit, float64(used)/mib)
}

func documentSize(doc *model.Flake) int64 {
	data, _ := json.Marshal(doc)
	return int64(len(data))
}

// ResultsRequest says what can go.
type ResultsRequest struct {
	Flake   string `json:"flake" jsonschema:"name of the flake"`
	History bool   `json:"history,omitempty" jsonschema:"also delete the earlier versions of the flake and the uploads that only they use, so that nobody can go back to them; releases stay"`
}

// DeleteResults deletes the images of a flake.
func (a *App) DeleteResults(ctx context.Context, in ResultsRequest) (Done, error) {
	f, err := a.own(ctx, in.Flake)
	if err != nil {
		return Done{}, err
	}
	done := "Deleted the images of " + f.Ref()
	if !in.History {
		return Done{done}, a.deleteResults(ctx, f)
	}
	active, err := a.Store.ActiveJobs(ctx)
	if err != nil {
		return Done{}, err
	}
	if slices.ContainsFunc(active, func(j *store.Job) bool { return j.FlakeID == f.ID }) {
		return Done{}, problem(Conflict, "a job of %s is still running, wait for it or cancel it first", f.Ref())
	}
	if err := a.deleteResults(ctx, f); err != nil {
		return Done{}, err
	}
	n, err := a.Store.ForgetHistory(ctx, f.ID)
	if err != nil {
		return Done{}, err
	}
	return Done{done + " and " + plural(int(n), "earlier version")}, a.cleanBlobs(ctx, f.OwnerID)
}
