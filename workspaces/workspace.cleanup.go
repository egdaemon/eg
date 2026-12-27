package workspaces

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/langx"
)

// Cleanup removes stale cache entries from the workspace cache directory:
//   - any folder with content older than 30 days is removed outright.
//   - only the 3 most recent wazero compilation cache entries are kept.
//   - only the 3 most recent .gen entries are kept.
//
// options adjust how entries are found, see fsx.Find.
func (c Context) Cleanup(ctx context.Context, dryrun bool, options ...fsx.FilterOption) {
	if dryrun {
		log.Println("---------------------------------------------- workspace cleanup initiated ----------------------------------------------")
		defer log.Println("---------------------------------------------- workspace cleanup completed ----------------------------------------------")
	}

	for path := range fsx.Find(c.CacheDir, fsx.MaxAge(30*24*time.Hour), fsx.Levels(8), langx.Compose(options...)).Each(ctx) {
		if dryrun {
			log.Println("cache removal", path)
		} else {
			errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(path), "cache cleanup: %s", path))
		}
	}

	for path := range fsx.KeepNewestN(3, fsx.Find(c.CacheDirWazero, fsx.Levels(8), langx.Compose(options...))).Each(ctx) {
		if dryrun {
			debugx.Println("cache removal", path)
		} else {
			errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(path), "wazero cache cleanup: %s", path))
		}
	}

	for path := range fsx.KeepNewestN(3, fsx.Find(filepath.Join(c.CacheDir, eg.DefaultModuleDirectory(), ".gen"), fsx.Levels(8), langx.Compose(options...))).Each(ctx) {
		if dryrun {
			debugx.Println("cache removal", path)
		} else {
			errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(path), "gen cache cleanup: %s", path))
		}
	}
}
