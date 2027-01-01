package runners_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"slices"

	"github.com/egdaemon/eg/cmd/migrations"
	"github.com/egdaemon/eg/internal/computex"
	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/internal/md5x"
	"github.com/egdaemon/eg/internal/sqltestx"
	"github.com/egdaemon/eg/internal/testx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/runners"
	"github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/require"
)

// repoBuckets mirrors the production cachebuckets hash chain
// (md5(accountID+vcsURI), then repeated md5 of the previous key) so tests
// can pre-claim the exact candidates beginwork would try.
func repoBuckets(accountID, vcsURI string, n int) []string {
	buckets := make([]string, 0, n)
	key := md5x.String(accountID + vcsURI)
	for range n {
		buckets = append(buckets, key)
		key = md5x.String(key)
	}
	return buckets
}

type completion struct {
	done  context.CancelCauseFunc
	id    string
	d     time.Duration
	err   error
	calls int
	logs  []byte
}

func (t *completion) Upload(ctx context.Context, id string, duration time.Duration, cause error, logs io.Reader, analytics io.Reader) (err error) {
	t.id = id
	t.d = duration
	t.calls++
	if t.logs, err = io.ReadAll(logs); err != nil {
		return err
	}
	if t.err != nil {
		return t.err
	}

	t.done(cause)
	return nil
}

func TestQueue(t *testing.T) {
	t.Run("records_the_completed_workload", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		db := testx.MustT(migrations.Open(t.Context(), sqltestx.Path(t)))(t)
		defer db.Close()
		logs := t.TempDir()
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionHistory(db, logs))
		require.ErrorIs(t, err, context.Canceled)

		var entry computex.Entry
		require.NoError(t, computex.EntryFindByID(t.Context(), db, uid.String()).Scan(&entry))
		require.Equal(t, filepath.Join(logs, uid.String()+".log"), entry.LogsPath)
		require.FileExists(t, entry.LogsPath)
	})

	t.Run("uploads_the_tail_of_logs_exceeding_the_maximum", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		db := testx.MustT(migrations.Open(t.Context(), sqltestx.Path(t)))(t)
		defer db.Close()
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionHistory(db, t.TempDir()), runners.QueueOptionLogUploadMaximum(16))
		require.ErrorIs(t, err, context.Canceled)

		var entry computex.Entry
		require.NoError(t, computex.EntryFindByID(t.Context(), db, uid.String()).Scan(&entry))
		complete, err := os.ReadFile(entry.LogsPath)
		require.NoError(t, err)
		require.Greater(t, len(complete), 16)
		require.Equal(t, complete[len(complete)-16:], c.logs)
	})

	t.Run("discards_the_workload_when_the_completion_is_forbidden", func(t *testing.T) {
		// regression: an expired access token is rejected with a 403 forever, the runner used to keep the workload and retry.
		dirs := runners.NewSpoolDir(t.TempDir())
		createTestWorkload(t, dirs.Queued, uuidx.NewV4(), "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		// a retry is delayed by less than a second, so a runner that keeps the workload uploads it again within the window.
		ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
		defer done()
		forbidden := httpx.ErrorCode(&http.Response{StatusCode: http.StatusForbidden, Status: "403 Forbidden"})
		c := completion{err: forbidden}
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 1, c.calls)

		running, err := os.ReadDir(dirs.Running)
		require.NoError(t, err)
		require.Empty(t, running)
	})

	t.Run("discards_a_workload_whose_access_token_expired", func(t *testing.T) {
		// regression: a workload recovered after its token expired could never fetch credentials or be completed.
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		workdir := filepath.Dir(createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm"))))
		expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour))}).SignedString([]byte("secret"))
		require.NoError(t, err)
		metadata := map[string]any{}
		encoded, err := os.ReadFile(filepath.Join(workdir, "metadata.json"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(encoded, &metadata))
		metadata["access_token"] = expired
		encoded, err = json.Marshal(metadata)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(workdir, "metadata.json"), encoded, 0644))

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithTimeout(t.Context(), 2*time.Second)
		defer done()
		c := completion{done: func(error) {}}
		err = runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 0, c.calls)

		_, err = dirs.Dequeue()
		require.ErrorIs(t, err, io.EOF)
		running, err := os.ReadDir(dirs.Running)
		require.NoError(t, err)
		require.Empty(t, running)
	})

	t.Run("runs_a_workload_whose_access_token_is_still_valid", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		workdir := filepath.Dir(createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm"))))
		valid, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}).SignedString([]byte("secret"))
		require.NoError(t, err)
		metadata := map[string]any{}
		encoded, err := os.ReadFile(filepath.Join(workdir, "metadata.json"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(encoded, &metadata))
		metadata["access_token"] = valid
		encoded, err = json.Marshal(metadata)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(workdir, "metadata.json"), encoded, 0644))

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		err = runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c))
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, uid.String(), c.id)
	})

	t.Run("mounts_an_entry_nested_in_the_archive", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "containers/clear/main.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		db := testx.MustT(migrations.Open(t.Context(), sqltestx.Path(t)))(t)
		defer db.Close()
		logs := t.TempDir()
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionHistory(db, logs))
		require.ErrorIs(t, err, context.Canceled)

		var entry computex.Entry
		require.NoError(t, computex.EntryFindByID(t.Context(), db, uid.String()).Scan(&entry))
		log, err := os.ReadFile(entry.LogsPath)
		require.NoError(t, err)
		require.NotContains(t, string(log), "no such file or directory")
	})

	t.Run("runs_a_single_workload_and_completes", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		createTestWorkload(t, dirs.Queued, uuidx.NewV4(), "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		debugx.SetOutput(os.Stderr)
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionLogVerbosity(4))
		require.ErrorIs(t, err, context.Canceled)

		// Ensure the workload directory is gone
		_, err = dirs.Dequeue()
		require.ErrorIs(t, err, io.EOF)
	})

	t.Run("replaces_a_leftover_container_with_the_same_name", func(t *testing.T) {
		testx.SkipInCICD(t, "containers replacement test disabled in CI/CD - requires podman access")
		t.SkipNow() // some thing is busted in the network layer.

		// simulates recovery: a container from a crashed prior attempt is
		// still occupying the name this workload is about to run under.
		// podman refuses to start a new container over that name unless
		// --replace is present, so this guards against that flag being
		// dropped from the podman invocation queue.go builds.
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))

		cname := fmt.Sprintf("eg-%s", uid.String())
		out, err := exec.Command("podman", "run", "--detach", "--name", cname, "localhost/eg", "sleep", "infinity").CombinedOutput()
		require.NoError(t, err, "podman run output: %s", out)
		t.Cleanup(func() { _ = exec.Command("podman", "rm", "-f", cname).Run() })

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		c := completion{done: done}
		err = runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionLogVerbosity(4))
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("workload_timeout", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		createTestWorkload(t, dirs.Queued, uuidx.NewV4(), "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())

		reload := make(chan error, 1)
		ctx, _done := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer _done()

		c := completion{done: func(cause error) {}}
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionLogVerbosity(4))
		require.ErrorIs(t, err, context.DeadlineExceeded)

		// Ensure the workload directory is gone
		_, err = dirs.Dequeue()
		require.ErrorIs(t, err, io.EOF)
	})

	t.Run("workload for the same repo runs concurrently instead of blocking", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		createTestWorkload(t, dirs.Queued, uuidx.NewV4(), "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		createTestWorkload(t, dirs.Queued, uuidx.NewV4(), "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)

		// same repo (account_id/vcs_uri) for both items: with the 8-way
		// bucket fan-out a second workload for the same repo should claim
		// a different bucket and run alongside the first, exactly like
		// the different-repos case below.
		ctx1, done1 := context.WithCancelCause(t.Context())
		ctx2, done2 := context.WithCancelCause(t.Context())
		c1 := completion{done: done1}
		c2 := completion{done: done2}

		var (
			wg         sync.WaitGroup
			err1, err2 error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			err1 = runners.RunOne(ctx1, 0, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c1))
		}()
		go func() {
			defer wg.Done()
			err2 = runners.RunOne(ctx2, 1, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c2))
		}()
		wg.Wait()

		require.ErrorIs(t, err1, context.Canceled)
		require.ErrorIs(t, err2, context.Canceled)
	})

	t.Run("workload is deferred once every repo bucket is claimed, and resumes once one is released", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))

		// simulate 8 other workers already active for this repo by
		// claiming every candidate bucket beginwork would try (account_id
		// "" / vcs_uri "uri" match what createTestWorkload writes).
		buckets := repoBuckets(uuidx.Nil().String(), "uri", 8)
		res := runners.NewCacheResolution(dirs, 1)
		for _, bucket := range buckets {
			_, err := res.Claim(t.Context(), slices.Values([]string{bucket}), "")
			require.NoError(t, err)
		}

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)
		ctx, done := context.WithTimeout(t.Context(), 2*time.Second)
		defer done()

		uploaded := false
		c := completion{done: func(cause error) { uploaded = true }}
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c), runners.QueueOptionLogVerbosity(4))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, uploaded, "workload should not have run while every repo bucket was already claimed")

		// no resources should have been reserved for a workload that never ran.
		require.Equal(t, runners.RuntimeResources{}, rm.Snapshot())

		// the item should have been parked under the last candidate bucket, not run.
		last := buckets[len(buckets)-1]
		entries, err := os.ReadDir(filepath.Join(dirs.Blocked, last))
		require.NoError(t, err)
		require.Len(t, entries, 1)

		// one of the 8 "active" workers finishes and releases its bucket,
		// which requeues the parked item.
		require.NoError(t, res.Release(last))
		_, err = dirs.Dequeue()
		require.NoError(t, err)
	})

	t.Run("workloads for different repos run without blocking each other", func(t *testing.T) {
		dirs := runners.NewSpoolDir(t.TempDir())
		createTestWorkloadFor(t, dirs.Queued, uuidx.NewV4(), uuidx.Nil().String(), "repo-a", "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		createTestWorkloadFor(t, dirs.Queued, uuidx.NewV4(), uuidx.Nil().String(), "repo-b", "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))

		rm := runners.NewResourceManager(runners.NewRuntimeResources())
		reload := make(chan error, 1)

		// each worker owns its own cancel-on-upload context, exactly like
		// runs_a_single_workload_and_completes above: since the two repos
		// don't collide, both should independently claim, run, and
		// complete their own item.
		ctx1, done1 := context.WithCancelCause(t.Context())
		ctx2, done2 := context.WithCancelCause(t.Context())
		c1 := completion{done: done1}
		c2 := completion{done: done2}

		var (
			wg         sync.WaitGroup
			err1, err2 error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			err1 = runners.RunOne(ctx1, 0, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c1))
		}()
		go func() {
			defer wg.Done()
			err2 = runners.RunOne(ctx2, 1, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionCompletion(&c2))
		}()
		wg.Wait()

		require.ErrorIs(t, err1, context.Canceled)
		require.ErrorIs(t, err2, context.Canceled)
	})

	t.Run("workload with no metadata", func(t *testing.T) {
		testx.SkipInCICD(t, "workload missing metadata test disabled in CI/CD - requires podman access")

		dirs := runners.NewSpoolDir(t.TempDir())
		uid := uuidx.NewV4()
		createTestWorkload(t, dirs.Queued, uid, "entry.wasm", testx.Read(testx.Fixture("example.1.wasm")))
		fsx.PrintFS(os.DirFS(dirs.Queued))
		require.NoError(t, os.RemoveAll(filepath.Join(dirs.Queued, runners.Queued().Dirname(uid), "metadata.json")))
		fsx.PrintFS(os.DirFS(dirs.Queued))
		rm := runners.NewResourceManager(runners.NewRuntimeResources())

		reload := make(chan error, 1)
		ctx, done := context.WithCancelCause(t.Context())
		err := runners.RunOne(ctx, 99, 0, httpx.NewFixedStatusClient(http.StatusNotImplemented), rm, &dirs, reload, runners.QueueOptionLogVerbosity(4), runners.QueueOptionFailure(done))
		require.ErrorIs(t, err, context.Canceled)

		expected := new(fs.PathError)
		require.ErrorAs(t, context.Cause(ctx), &expected)
		require.Equal(t, "open", expected.Op)
		require.Equal(t, filepath.Join(dirs.Running, runners.Queued().Dirname(uid), "metadata.json"), expected.Path)

		// Ensure the workload directory is gone
		_, err = dirs.Dequeue()
		require.ErrorIs(t, err, io.EOF)
	})
}

// createTestWorkload is a helper function to set up a dummy workload directory
// for testing purposes.
func createTestWorkload(t *testing.T, baseDir string, uid uuidx.UUID, entrypoint string, src io.Reader) string {
	return createTestWorkloadFor(t, baseDir, uid, uuidx.Nil().String(), "uri", entrypoint, src)
}

// createTestWorkloadFor is like createTestWorkload but allows the account_id
// and vcs_uri to be set explicitly, so tests can construct workloads that
// belong to distinct (or identical) repos.
func createTestWorkloadFor(t *testing.T, baseDir string, uid uuidx.UUID, accountID, vcsURI, entrypoint string, src io.Reader) string {
	workloadDir := filepath.Join(baseDir, runners.Queued().Dirname(uid))
	require.NoError(t, os.MkdirAll(workloadDir, 0755))
	dst, err := os.Create(filepath.Join(workloadDir, "archive.tar.gz"))
	require.NoError(t, err)

	metadataContent := []byte(`{"enqueued":{"id":"` + uid.String() + `", "account_id":"` + accountID + `", "vcs_uri":"` + vcsURI + `", "ttl":3600, "entry":"` + entrypoint + `"}}`)
	require.NoError(t, os.WriteFile(filepath.Join(workloadDir, "metadata.json"), metadataContent, 0644))
	gw := gzip.NewWriter(dst)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()

	module, err := io.ReadAll(src)
	require.NoError(t, err)

	// like tarx.Pack, directories precede the files within them.
	var parents []string
	for dir := filepath.Dir(entrypoint); dir != "."; dir = filepath.Dir(dir) {
		parents = append([]string{dir}, parents...)
	}
	for _, dir := range parents {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0755}))
	}
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: entrypoint, Size: int64(len(module)), Mode: 0644}))
	_, err = io.Copy(tw, bytes.NewReader(module))
	require.NoError(t, err)

	return dst.Name()
}
