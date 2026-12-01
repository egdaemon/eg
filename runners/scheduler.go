package runners

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/egdaemon/eg/computeapi"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/backoff"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
)

func workloadtarget() float64 {
	return envx.Float64(0.8, eg.EnvComputeWorkloadTargetLoad)
}

func AutoDownload(ctx context.Context, authedclient *http.Client, m *ResourceManager) {
	s := backoff.New(
		backoff.Exponential(200*time.Millisecond),
		backoff.Maximum(envx.Duration(time.Minute, eg.EnvScheduleMaximumDelay)),
		backoff.Jitter(0.02),
	)

	autodownload(ctx, authedclient, m, s, DefaultSpoolDirs())
}

func autodownload(ctx context.Context, authedclient *http.Client, m *ResourceManager, s backoff.Strategy, spool SpoolDirs) {
	w := backoff.Chan()

	capacity := workloadcapacity()
	targetload := workloadtarget()
	targetlower := targetload / 2
	for {
		select {
		case <-ctx.Done():
			log.Println("auto enqueue done", ctx.Err())
			return
		case <-w.Await(s):
		case <-m.Completed():
		}

		if dent, err := os.ReadDir(spool.Running); err != nil {
			log.Println(errorsx.Wrap(err, "unable to read spool running directory"))
			continue
		} else if len(dent) >= capacity {
			log.Printf("current tasks are in the running queue, not downloading any new tasks r(%d) >= cap(%d)\n", len(dent), capacity)
			continue
		}

		if dent, err := os.ReadDir(spool.Queued); err != nil {
			log.Println(errorsx.Wrap(err, "unable to read spool queued directory"))
			continue
		} else if len(dent) > 0 {
			log.Println("current tasks are queued, not downloading any new tasks", len(dent))
			continue
		}

		var (
			err      error
			workload *computeapi.EnqueuedDequeueResponse
		)

		if workload, err = NewWorkloadClient(authedclient, m).Download(ctx, m.Available()); err != nil {
			log.Println(errorsx.Wrap(err, "unable to locate workload"))
			continue
		}

		c := m.Snapshot()
		wants := NewRuntimeResourcesFromDequeued(workload.Enqueued)
		if projected := DetermineLoad(m.Limit, c.Reserve(wants)); projected > targetload {
			log.Printf(
				"skipping workload %s: projected load %.2f exceeds target %.2f wants(cores=%d memory=%d vram=%d) limit(cores=%d memory=%d vram=%d)\n",
				workload.Enqueued.Id, projected, targetload,
				wants.Cores, wants.Memory, wants.Vram,
				m.Limit.Cores, m.Limit.Memory, m.Limit.Vram,
			)
			continue
		}

		if err = NewDownloadClient(authedclient).Download(ctx, workload); httpx.IsStatusError(err, http.StatusConflict, http.StatusNotFound) != nil {
			// when we see 404s or conflict status codes it means we're working through a backlog.
			// and we should treat them as successful by resetting the attempts.
			log.Println(errorsx.Wrap(err, "unable to download workload"))
			w.Reset()
			continue
		} else if err != nil {
			log.Println(errorsx.Wrap(err, "unable to download workload"))
			continue
		}

		if currentload := DetermineLoad(m.Limit, c.Reserve(wants)); currentload > targetlower {
			continue
		}

		w.Reset() // reset attempts
	}
}
