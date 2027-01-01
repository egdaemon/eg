package runners

import (
	"context"
	"crypto/md5"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/egdaemon/eg/internal/bytesx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/jsonx"

	"github.com/egdaemon/eg/computeapi"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/backoff"
	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/execx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/gcpx"
	"github.com/egdaemon/eg/internal/gitx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/internal/iox"
	"github.com/egdaemon/eg/internal/jwtx"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/internal/md5x"
	"github.com/egdaemon/eg/internal/numericx"
	"github.com/egdaemon/eg/internal/podmanx"
	"github.com/egdaemon/eg/internal/tarx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/internal/wasix"
	"github.com/egdaemon/eg/interp/c8sproxy"
	"github.com/egdaemon/eg/interp/events"
	"github.com/egdaemon/eg/secrets"
	"github.com/egdaemon/eg/workspaces"
	"github.com/fsnotify/fsnotify"

	"github.com/alitto/pond/v2"
)

const (
	workdirname = "work"

	// DaemonLogName is the file within a workload's runtime directory its output is written to.
	DaemonLogName = "daemon.log"

	// DaemonAnalyticsName is the file within a workload's runtime directory its analytics are written to.
	DaemonAnalyticsName = computeapi.DaemonAnalyticsName

	// cachedirs is how many concurrent cache/lock buckets a repo may
	// claim at once; a workload only defers once all of them are claimed.
	cachedirs = 8

	// logUploadMaximum is the default size of the largest log uploaded for a completed workload.
	logUploadMaximum = bytesx.Unit(bytesx.GiB)
)

type downloader interface {
	Download(ctx context.Context) error
}

type completion interface {
	Upload(ctx context.Context, id string, duration time.Duration, cause error, logs io.Reader, analytics io.Reader) (err error)
}

type noopcompletion struct{}

func (t noopcompletion) Upload(ctx context.Context, id string, duration time.Duration, cause error, logs io.Reader, analytics io.Reader) (err error) {
	log.Println("noop completion is being used", id)
	return nil
}

// localdownloader waits for workloads to appear in the queued directory of dirs.
type localdownloader struct {
	dirs SpoolDirs
}

func (t localdownloader) Download(ctx context.Context) (err error) {
	var (
		pending *fsnotify.Watcher
	)

	dirs := t.dirs

	if pending, err = fsnotify.NewWatcher(); err != nil {
		return errorsx.Wrap(err, "failed to watch queued directory")
	}
	defer func() { errorsx.Log(errorsx.Wrap(pending.Close(), "failed to close fs watch")) }()

	if err = pending.Add(dirs.Queued); err != nil {
		return errorsx.Wrap(err, "failed to watch queued directory")
	}

	for {
		// take a final peek after we've added the directory.
		// there is a chance between the first call to dequeue
		// and pending.Add that a directory was created.
		if _, err := peek(dirs.Queued, 1); err == nil {
			return nil
		}

		select {
		case evt := <-pending.Events:
			if evt.Op == fsnotify.Create {
				return nil
			}
		case <-time.After(10*time.Minute + backoff.RandomFromRange(10*time.Second)):
			// periodically check
			continue
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type workloadstate struct {
	*computeapi.Enqueued
	initiated time.Time
	deadline  time.Time
}

type metadata struct {
	id           int
	logVerbosity int
	logMaximum   bytesx.Unit
	reload       chan error
	downloader
	completion
	history    *historyrecorder
	authclient *http.Client
	failure    func(cause error)
	dirs       *SpoolDirs
	rm         *ResourceManager
	agentopts  []AgentOption
	gpu        bool
}

type QueueOption func(*metadata)

func QueueOptionNoop(m *metadata) {}
func QueueOptionAgentOptions(options ...AgentOption) QueueOption {
	return func(m *metadata) {
		m.agentopts = options
	}
}

func QueueOptionCompletion(c completion) QueueOption {
	return func(m *metadata) {
		m.completion = c
	}
}

// QueueOptionHistory records the outcome and logs of every completed workload into db, with the
// logs kept within the directory logs.
func QueueOptionHistory(db *sql.DB, logs string) QueueOption {
	return func(m *metadata) {
		m.history = &historyrecorder{db: db, logs: logs}
	}
}

func QueueOptionLogVerbosity(n int) QueueOption {
	return func(m *metadata) {
		m.logVerbosity = n
	}
}

// QueueOptionLogUploadMaximum bounds the log uploaded for a completed workload, the start of a larger log is dropped.
func QueueOptionLogUploadMaximum(n bytesx.Unit) QueueOption {
	return func(m *metadata) {
		m.logMaximum = n
	}
}

func QueueOptionGPU(enabled bool) QueueOption {
	return func(m *metadata) {
		m.gpu = enabled
	}
}

func QueueOptionFailure(fn func(cause error)) QueueOption {
	return func(m *metadata) {
		m.failure = fn
	}
}

func BuildRootContainer(ctx context.Context, options ...string) error {
	tmpdir, err := os.MkdirTemp("", "eg.container.build")
	if err != nil {
		return errorsx.Wrap(err, "unable to preprate root container")
	}
	defer os.RemoveAll(tmpdir)
	rootc := filepath.Join(tmpdir, "Containerfile")

	return BuildRootContainerPath(ctx, eg.WorkingDirectory, tmpdir, rootc, "", options...)
}

// BuildRootContainerPath builds the root container from the Containerfile at path, which is written from the
// embedded default or, when src is not blank, from the Containerfile at src. the image is tagged name, the
// default container is expected to use eg.WorkingDirectory.
func BuildRootContainerPath(ctx context.Context, name, dir, path, src string, options ...string) (err error) {
	debugx.Println("building root container initiated")
	defer debugx.Println("building root container completed")

	if err = eg.PrepareRootContainer(path, src); err != nil {
		return errorsx.Wrapf(err, "preparing root container failed: %s", path)
	}

	return BuildContainer(ctx, name, dir, path, options...)
}

func BuildContainer(ctx context.Context, name, dir, path string, options ...string) (err error) {
	debugx.Println("building container initiated")
	defer debugx.Println("building container completed")
	cmd, err := podmanx.Build(ctx, name, dir, path, options...)
	if err != nil {
		return err
	}

	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout

	if err = execx.MaybeRun(cmd); err != nil {
		return errorsx.Wrap(err, "build failed")
	}

	return nil
}

func RunOne(ctx context.Context, id int, delay time.Duration, authclient *http.Client, rm *ResourceManager, dirs *SpoolDirs, reload chan error, options ...func(*metadata)) error {
	var (
		s state = newdelay(
			delay,
			idle(langx.Clone(
				metadata{
					id:         id,
					rm:         rm,
					reload:     reload,
					completion: noopcompletion{},
					logMaximum: logUploadMaximum,
					authclient: authclient,
					downloader: localdownloader{dirs: *dirs},
					failure: func(cause error) {
						log.Println(cause)
					},
					dirs: dirs,
				},
				options...,
			)),
		)
	)

	defer debugx.Printf("completed %d\n", id)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			debugx.Printf("running %d - %T\n", id, s)
			s = s.Update(ctx)
		}

		if s == nil {
			return nil
		}
	}
}

func workloadcapacity() int {
	return numericx.Max(envx.Int(0, eg.EnvComputeWorkloadCapacity), 1)
}

// runs the scheduler until the context is cancelled. authclient is the runner's
// authenticated client, used to report the progress of workloads pushed to this
// runner to the control plane.
func Queue(ctx context.Context, authclient *http.Client, rm *ResourceManager, options ...func(*metadata)) (err error) {
	return QueueN(ctx, workloadcapacity(), authclient, DefaultSpoolDirs(), rm, options...)
}

// runs the scheduler until the context is cancelled.
func QueueN(ctx context.Context, n int, authclient *http.Client, dirs SpoolDirs, rm *ResourceManager, options ...func(*metadata)) (err error) {
	// monitor for reload signals, can't use the context because we
	// dont want to interrupt running work but only want to stop after a run.
	reload := make(chan error, 1)
	go debugx.OnSignal(func() error {
		reload <- errorsx.String("reload daemon signal received")
		close(reload)
		return nil
	})(ctx, syscall.SIGHUP)

	var (
		md = langx.Clone(
			metadata{
				id:         0,
				rm:         rm,
				reload:     reload,
				completion: noopcompletion{},
				logMaximum: logUploadMaximum,
				authclient: authclient,
				downloader: localdownloader{dirs: dirs},
				dirs:       &dirs,
			},
			options...,
		)
	)

	if cause := recover(ctx, md); cause != nil {
		log.Println("recovery failed, continuing", cause)
	}

	pool := pond.NewPool(n)
	workers := make([]pond.Task, 0, pool.MaxConcurrency())

	for i := 0; i < pool.MaxConcurrency(); i++ {
		// we defer startup of workloads to avoid thundering herd and synchronization
		delay := backoff.DynamicHashDuration(time.Second, strconv.FormatInt(int64(i), 36))
		log.Println("workload", i, "deferred", delay)
		workers = append(workers, pool.SubmitErr(func() error {
			return RunOne(ctx, i, delay, authclient, rm, &dirs, reload, options...)
		}))
	}

	pool.StopAndWait()

	for _, t := range workers {
		if err := t.Wait(); err != nil {
			return err
		}
	}

	return nil
}

type state interface {
	Update(context.Context) state
}

func terminate(cause error) state {
	return stateterminated{
		cause: cause,
	}
}

type stateterminated struct {
	cause error
}

func (t stateterminated) Update(ctx context.Context) state {
	log.Println(errorsx.Wrap(t.cause, "terminating scheduler due to error"))
	return nil
}

func failure(md metadata, cause error, n state) state {
	return statefailure{
		metadata: md,
		cause:    cause,
		next:     n,
	}
}

type statefailure struct {
	metadata
	cause error
	next  state
}

func (t statefailure) Update(ctx context.Context) state {
	t.failure(t.cause)
	return t.next
}

func newdelay(d time.Duration, next state) state {
	return statedelay{
		d:    d,
		next: next,
	}
}

type statedelay struct {
	d    time.Duration
	next state
}

func (t statedelay) Update(ctx context.Context) state {
	select {
	case <-ctx.Done():
		return terminate(ctx.Err())
	case <-time.After(t.d):
		return t.next
	}
}

func idle(md metadata) stateidle {
	return stateidle{
		metadata: md,
	}
}

type stateidle struct {
	metadata
}

func (t stateidle) Update(ctx context.Context) state {
	select {
	case <-ctx.Done():
		return failure(t.metadata, ctx.Err(), nil)
	case cause := <-t.metadata.reload:
		return failure(t.metadata, cause, nil)
	default:
	}

	// check if we have work in the queue.
	if dir, err := t.metadata.dirs.Dequeue(); err == nil {
		return beginwork(ctx, t.metadata, dir)
	} else if iox.IgnoreEOF(err) != nil {
		log.Println("unable to dequeue", err)
	}

	// check the spool directory....
	if err := t.metadata.Download(ctx); errors.Is(err, context.DeadlineExceeded) {
		return terminate(err)
	} else if errors.Is(err, context.Canceled) {
		return nil
	} else if err != nil {
		return failure(t.metadata, err, t)
	}

	return t
}

func recover(_ context.Context, md metadata) error {
	if err := fs.WalkDir(os.DirFS(md.dirs.Running), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if path == "." {
			return nil
		}

		// cancelled workloads must not come back after a restart.
		if IsCancelled(filepath.Join(md.dirs.Running, d.Name())) {
			errorsx.Log(errorsx.Wrap(md.dirs.Discard(filepath.Join(md.dirs.Running, d.Name())), "failed to clear cancelled workload"))
			return fs.SkipDir
		}

		// reset the working directory prior to restarting.
		if err = os.RemoveAll(filepath.Join(md.dirs.Running, d.Name(), workdirname)); err != nil {
			return err
		}

		// ensure the queue directory is available.
		if err = os.RemoveAll(filepath.Join(md.dirs.Queued, d.Name())); err != nil {
			return err
		}

		if cause := os.Rename(filepath.Join(md.dirs.Running, d.Name()), filepath.Join(md.dirs.Queued, d.Name())); fsx.ErrIsNotExist(cause) != nil {
			return fs.SkipDir
		} else if cause != nil {
			return cause
		}

		return fs.SkipDir
	}); err != nil {
		return err
	}

	// on a fresh start nothing is actually running, so any stale repo-block
	// markers left behind by a prior crash must be released, otherwise those
	// repos would be blocked forever.
	return fs.WalkDir(os.DirFS(md.dirs.Blocked), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if path == "." {
			return nil
		}

		if err := NewCacheResolution(*md.dirs, cachedirs).Release(d.Name()); err != nil {
			return err
		}

		return fs.SkipDir
	})
}

func beginwork(ctx context.Context, md metadata, dir string) state {
	var (
		err      error
		encoded  []byte
		workload = &computeapi.EnqueuedDequeueResponse{
			Enqueued: &computeapi.Enqueued{Entry: "main.wasm"},
		}
	)

	log.Println("initializing runner", dir)

	// cancelled while queued, the control plane already holds the outcome.
	if IsCancelled(dir) {
		log.Println("workload cancelled before starting, discarding", dir)
		errorsx.Log(errorsx.Wrap(md.dirs.Discard(dir), "failed to clear cancelled workload"))
		return idle(md)
	}

	if encoded, err = os.ReadFile(filepath.Join(dir, "metadata.json")); err != nil {
		errorsx.Log(errorsx.Wrap(md.dirs.Discard(dir), "failed to clear invalid workload"))
		return failure(md, err, idle(md))
	}

	if err = jsonx.Unmarshal(encoded, workload); err != nil {
		errorsx.Log(errorsx.Wrap(md.dirs.Discard(dir), "failed to clear invalid workload"))
		return failure(md, err, idle(md))
	}

	log.Println("metadata", workload.Enqueued.Id)

	// the access token is issued once, when the control plane hands the workload over. a workload that outlived it,
	// for example one recovered after the runner was down, can neither fetch its credentials nor be completed,
	// the control plane requeues it once its ttl is exceeded.
	if jwtx.Expired(workload.AccessToken) {
		log.Println("workload access token expired, discarding", workload.Enqueued.Id)
		errorsx.Log(errorsx.Wrap(md.dirs.Discard(dir), "failed to clear expired workload"))
		return idle(md)
	}

	bucket, err := NewCacheResolution(*md.dirs, cachedirs).Claim(ctx, cachebuckets(workload.Enqueued), dir)
	if errors.Is(err, ErrRepoBlocked) {
		log.Println("repo already active, deferring workload", workload.Enqueued.VcsUri)
		return idle(md)
	} else if err != nil {
		return failure(md, errorsx.Wrap(err, "unable to claim repo lock"), idle(md))
	}

	md.rm.Reserve(NewRuntimeResourcesFromDequeued(workload.Enqueued))

	return stateprepare{
		metadata:    md,
		workload:    workload.Enqueued,
		accesstoken: workload.AccessToken,
		bucket:      bucket,
		dir:         dir,
	}
}

// stateprepare readies the workload to run: sets up the workspace, unpacks the archive, builds the environment and the agent.
type stateprepare struct {
	metadata
	workload    *computeapi.Enqueued
	accesstoken string
	bucket      string
	dir         string
}

// failed records the cause within the log of the workload, which is uploaded on completion, before completing.
func (t stateprepare) failed(work workloadstate, ws workspaces.Context, cause error) state {
	logdst, err := os.OpenFile(filepath.Join(ws.RuntimeDir, DaemonLogName), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		log.Println(errorsx.Wrap(err, "unable to record failure in the workload logs"))
		return completed(work, t.metadata, t.bucket, ws, 0, cause)
	}
	defer logdst.Close()

	log.New(logdst, "", log.Flags()).Println(cause)

	return completed(work, t.metadata, t.bucket, ws, 0, cause)
}

func (t stateprepare) Update(ctx context.Context) state {
	var (
		err     error
		ragent  *Agent
		ws      workspaces.Context
		archive *os.File
	)

	ts := time.Now()
	work := workloadstate{
		Enqueued:  t.workload,
		initiated: ts,
		deadline:  ts.Add(time.Duration(t.workload.Ttl) + 5*time.Minute),
	}

	if archive, err = os.Open(filepath.Join(t.dir, "archive.tar.gz")); err != nil {
		return completed(work, t.metadata, t.bucket, ws, 0, errorsx.Wrap(err, "unable to read archive"))
	}

	// errorsx.Log(tarx.Inspect(archive))

	cachedir := userx.DefaultCacheDirectory("wcache", cacheprefix(t.workload), t.bucket, "workloadcache")
	log.Println("workload cachedir", cachedir)

	// failures with workspace setup cannot be moved into stateinit. the runtime directory
	// (where the logs live) is derived by workspaces.New, which returns a zero context on error,
	// so there is nowhere to record the cause until the workspace exists. these failures complete
	// without logs.
	if ws, err = workspaces.NewQueued(
		ctx,
		md5.New(),
		filepath.Join(t.dir, workdirname),
		eg.DefaultModuleDirectory(),
		workspaces.OptionSymlinkCache(cachedir),
		workspaces.OptionEnsureWorkingDirectory,
	); err != nil {
		return completed(work, t.metadata, t.bucket, ws, 0, errorsx.Wrap(err, "unable to setup workspace"))
	}

	// stateinit continues with a nil next state, anything else is its failure.
	if failed := initialize(work, t.metadata, t.bucket, ws, nil).Update(ctx); failed != nil {
		return failed
	}

	// debugx.Println("workspace", spew.Sdump(ws))

	if err = tarx.Unpack(ctx, ws.RuntimeDir, archive); err != nil {
		return t.failed(work, ws, errorsx.Wrap(err, "unable to unpack archive"))
	}

	// fsx.PrintFS(os.DirFS(ws.RuntimeDir))

	if err = wasix.WarmCacheDirectory(ctx, filepath.Join(ws.Root, ws.BuildDir), ws.CacheDirWazero); err != nil {
		log.Println("unable to prewarm wasi cache", err)
	} else {
		log.Println("wasi cache prewarmed", ws.CacheDirWazero)
	}

	environpath := filepath.Join(ws.RuntimeDir, eg.EnvironFile)

	// requesting vram implies the workload needs a gpu, in addition to whatever
	// this daemon was configured with.
	gpuenabled := t.metadata.gpu || t.workload.Vram > 0

	// the runner resolves the secrets with its own credentials so only references
	// travel with the workload. scheme validation is repeated here since the
	// uris originate from the enqueuing side.
	if err = secrets.ValidateRemote(t.workload.SecretUris...); err != nil {
		return t.failed(work, ws, errorsx.Wrap(err, "invalid secret uris"))
	}

	gcpadc, err := gcpx.ProvisionCredentials(ctx, &http.Client{Timeout: 30 * time.Second}, ws.RuntimeDir, t.accesstoken)
	if err != nil {
		return t.failed(work, ws, err)
	}

	// secrets are read as the workload's account when it has a gcp identity connection.
	envb := envx.Build().
		FromReader(secrets.Env().GCP(gcpadc).NewReader(ctx, t.workload.SecretUris...)).
		FromPath(environpath).
		Var(gitx.EnvAuthEGAccessToken, t.accesstoken).
		Var(eg.EnvCI, "true").
		Var(eg.EnvComputeOS, runtime.GOOS).
		Var(eg.EnvComputeArch, runtime.GOARCH).
		Var(eg.EnvComputeRunID, t.workload.Id).
		Var(eg.EnvComputeAccountID, t.workload.AccountId).
		Var(eg.EnvComputeVCS, t.workload.VcsUri).
		Var(eg.EnvComputeTTL, time.Duration(t.workload.Ttl)).
		Var(eg.EnvComputeGPU, strconv.FormatBool(gpuenabled)).
		Var(eg.EnvComputeLoggingVerbosity, envx.String(strconv.Itoa(t.metadata.logVerbosity), eg.EnvComputeLoggingVerbosity))

	// envx.Debug(errorsx.Zero(envb.Environ())...)

	if err = envb.WriteTo(environpath); err != nil {
		return t.failed(work, ws, errorsx.Wrap(err, "failed to update environment file"))
	}

	gpu, err := AgentOptionGPU(gpuenabled)
	if err != nil {
		return t.failed(work, ws, errorsx.Wrap(err, "unable to configure gpu support"))
	}

	aopts := make([]AgentOption, 0, len(t.metadata.agentopts)+32)
	aopts = append(aopts, t.metadata.agentopts...)
	aopts = append(
		aopts,
		AgentOptionEGBin(errorsx.Zero(exec.LookPath(os.Args[0]))),
		AgentOptionEnvironFile(environpath),
		AgentOptionCores(t.workload.Cores),
		AgentOptionMemory(t.workload.Memory),
		AgentOptionHostOS(),
		gpu,
	)

	m := NewManager(
		ctx,
	)

	if ragent, err = m.NewRun(ctx, ws, t.workload.Id, aopts...); err != nil {
		return t.failed(work, ws, errorsx.Wrap(err, "run failure"))
	}

	return status(t.metadata.authclient, ReadCandidateToken(t.dir), StatusRunning, work, staterunning{metadata: t.metadata, workload: work, ws: ws, ragent: ragent, dir: t.dir, bucket: t.bucket})
}

// initialize prepares the log and analytics of the workload before anything that can fail
// so the cause of the failures can be reported to the user, then continues with next.
func initialize(workload workloadstate, md metadata, bucket string, ws workspaces.Context, next state) stateinit {
	return stateinit{
		workload: workload,
		bucket:   bucket,
		ws:       ws,
		metadata: md,
		next:     next,
	}
}

type stateinit struct {
	metadata
	workload workloadstate
	bucket   string
	ws       workspaces.Context
	next     state
}

func (t stateinit) Update(ctx context.Context) state {
	var (
		containerdir  = userx.DefaultCacheDirectory("wcache", cacheprefix(t.workload.Enqueued), t.bucket, "containers")
		repocache     = userx.DefaultCacheDirectory("wcache", cacheprefix(t.workload.Enqueued), "repos")
		logpath       = filepath.Join(t.ws.RuntimeDir, DaemonLogName)
		analyticspath = filepath.Join(t.ws.RuntimeDir, DaemonAnalyticsName)
	)

	if err := fsx.MkDirs(0770, containerdir, repocache); err != nil {
		return completed(t.workload, t.metadata, t.bucket, t.ws, 0, errorsx.Wrap(err, "unable to setup container and cache directories"))
	}

	logdst, err := os.Create(logpath)
	if err != nil {
		return completed(t.workload, t.metadata, t.bucket, t.ws, 0, err)
	}

	if err = logdst.Close(); err != nil {
		return completed(t.workload, t.metadata, t.bucket, t.ws, 0, err)
	}

	if err = events.InitializeDB(ctx, analyticspath); err != nil {
		return completed(t.workload, t.metadata, t.bucket, t.ws, 0, err)
	}

	return t.next
}

// status reports the progress of a workload pushed to this runner to the
// control plane before transitioning to next. reporting is best effort, it
// never fails the workload.
func status(authclient *http.Client, token string, phase string, workload workloadstate, next state) statestatus {
	return statestatus{
		authclient: authclient,
		token:      token,
		phase:      phase,
		workload:   workload,
		next:       next,
	}
}

type statestatus struct {
	authclient *http.Client
	token      string
	phase      string
	workload   workloadstate
	next       state
}

func (t statestatus) Update(ctx context.Context) state {
	if err := NewStatusClient(t.authclient).Status(ctx, t.token, t.phase, t.workload.Enqueued); err != nil {
		log.Println(errorsx.Wrapf(err, "unable to report workload status: %s", t.workload.Id))
	}

	return t.next
}

func cacheprefix(enq *computeapi.Enqueued) string {
	if prefix, _, ok := strings.Cut(enq.AccountId, "-"); ok {
		return prefix
	}

	return enq.AccountId
}

// cachebuckets returns an unbounded deterministic hash chain of candidate
// cache/lock keys for a repo, seeded from the repo's identity hash. It's up
// to the caller (via CacheResolution's configured fan-out) to decide how
// many candidates to actually try.
func cachebuckets(enq *computeapi.Enqueued) iter.Seq[string] {
	return func(yield func(string) bool) {
		for key := md5x.String(enq.AccountId + enq.VcsUri); ; key = md5x.String(key) {
			if !yield(key) {
				return
			}
		}
	}
}

type staterunning struct {
	metadata
	workload workloadstate
	ws       workspaces.Context
	ragent   *Agent
	dir      string
	bucket   string
}

func (t staterunning) Update(ctx context.Context) state {
	select {
	case <-ctx.Done():
		return terminate(ctx.Err())
	default:
	}

	var (
		err          error
		logdst       *os.File
		containerdir = userx.DefaultCacheDirectory("wcache", cacheprefix(t.workload.Enqueued), t.bucket, "containers")
		repocache    = userx.DefaultCacheDirectory("wcache", cacheprefix(t.workload.Enqueued), "repos")
		logpath      = filepath.Join(t.ws.RuntimeDir, DaemonLogName)
	)

	if logdst, err = os.OpenFile(logpath, os.O_WRONLY|os.O_APPEND, 0); err != nil {
		return completed(t.workload, t.metadata, t.bucket, t.ws, 0, err)
	}
	defer logdst.Close()

	options := append(
		t.ragent.Options(),
		"--volume", AgentMountReadWrite(containerdir, "/var/lib/containers"),
		"--volume", AgentMountReadWrite(repocache, eg.DefaultMountRoot("repos")),
		"--volume", AgentMountReadOnly(filepath.Join(t.ws.RuntimeDir, t.workload.Entry), eg.ModuleMount()),
		"--volume", AgentMountReadWrite(t.ws.RuntimeDir, eg.DefaultMountRoot(eg.RuntimeDirectory)),
		"--volume", AgentMountReadWrite(t.ws.WorkingDir, eg.DefaultMountRoot(eg.WorkingDirectory)),
		"--volume", AgentMountReadWrite(t.ws.WorkspaceDir, eg.DefaultMountRoot(eg.WorkspaceDirectory)),
		"--volume", AgentMountReadWrite(t.ws.CacheDir, eg.DefaultMountRoot(eg.CacheDirectory)),
	)

	logger := log.New(io.MultiWriter(os.Stderr, logdst), t.ragent.id, log.Flags())
	prepcmd := func(cmd *exec.Cmd) *exec.Cmd {
		cmd.Dir = t.ws.Root
		cmd.Stdout = logger.Writer()
		cmd.Stderr = logger.Writer()
		return cmd
	}

	ts := time.Now()
	options = append(options,
		"--env", fmt.Sprintf("%s=%s", eg.EnvComputeInitiatedTimestamp, ts.UTC().Format(time.RFC3339Nano)),
		"--env", fmt.Sprintf("%s=%s", eg.EnvComputeWorkload, t.workload.Entry),
		"--env", fmt.Sprintf("%s=%s", eg.EnvComputeWorkloadName, t.workload.Workload),
		// a workload uploaded with its own containerfile (ArchiveContainerfile) is isolated: the module in the runner's
		// root container builds and runs it, so its storage is accounted for by containerdir. blank when it shipped none, a noop.
		"--env", fmt.Sprintf("%s=%s", eg.EnvComputeModuleIsolate, fsx.Rebase(t.ws.RuntimeDir, eg.DefaultMountRoot(eg.RuntimeDirectory), ArchiveContainerfile)),
	)

	// a failure to watch means the workload cannot be cancelled, it should still run.
	dctx, expire := context.WithDeadline(ctx, t.workload.deadline)
	defer expire()
	wctx, stopwatch, err := watchcancel(dctx, t.dir)
	if err != nil {
		log.Println("workload cannot be cancelled", err)
	}
	defer stopwatch()

	// the module in the runner's root container (cmd/eg/runner.go) isolates the workload when EnvComputeModuleIsolate is set.
	err = c8sproxy.PodmanModule(wctx, prepcmd, eg.WorkingDirectory, fmt.Sprintf("eg-%s", t.ragent.id), t.ws.RuntimeDir, nil, options...)
	if cause := context.Cause(wctx); errors.Is(cause, ErrCancelled()) {
		return completed(t.workload, t.metadata, t.bucket, t.ws, time.Since(ts), cause)
	}

	// stopping the workload at its deadline surfaces as an ordinary exit failure. name it.
	if errors.Is(context.Cause(wctx), context.DeadlineExceeded) {
		err = errorsx.Wrapf(err, "workload timed out: exceeded its ttl of %s", time.Duration(t.workload.Ttl))
		logger.Println(err)
	}

	return completed(t.workload, t.metadata, t.bucket, t.ws, time.Since(ts), err)
}

// completiontoken returns the access token the control plane issued when the workload was handed to this runner,
// blank when there is none; the control plane then loads the record itself.
func (t statecompleted) completiontoken() string {
	// the workspace is the work directory of the run directory, see beginwork.
	if t.ws.Root == "" {
		return ""
	}

	return ReadAccessToken(filepath.Dir(t.ws.Root))
}

func completed(workload workloadstate, md metadata, bucket string, ws workspaces.Context, duration time.Duration, cause error) statecompleted {
	return statecompleted{
		workload: workload,
		bucket:   bucket,
		ws:       ws,
		metadata: md,
		cause:    cause,
		duration: duration,
	}
}

type statecompleted struct {
	metadata
	workload workloadstate
	bucket   string
	ws       workspaces.Context
	cause    error
	duration time.Duration
}

func (t statecompleted) Update(ctx context.Context) state {
	var (
		logpath       = filepath.Join(t.ws.RuntimeDir, DaemonLogName)
		analyticspath = filepath.Join(t.ws.RuntimeDir, DaemonAnalyticsName)
	)

	log.Println("completed", t.workload.Id, t.workload.AccountId, t.workload.VcsUri, t.ws.Root, t.duration, t.cause)
	defer log.Println("completion done")

	logs, err := os.Open(logpath)
	if err != nil {
		return discard(t.workload, t.metadata, t.bucket, failure(t.metadata, errorsx.Wrap(err, "unable open logs for upload"), idle(t.metadata)))
	}
	defer logs.Close()

	analytics, err := os.Open(analyticspath)
	if err != nil {
		return discard(t.workload, t.metadata, t.bucket, failure(t.metadata, errorsx.Wrap(err, "unable open analytics for upload"), idle(t.metadata)))
	}
	defer analytics.Close()

	t.record(ctx, logpath)

	// cancelled workloads were already completed by the control plane, there is nothing to upload.
	if errors.Is(t.cause, ErrCancelled()) {
		log.Println("workload cancelled", t.workload.Id)
		return discard(t.workload, t.metadata, t.bucket, idle(t.metadata))
	}

	info, err := logs.Stat()
	if err != nil {
		return discard(t.workload, t.metadata, t.bucket, failure(t.metadata, errorsx.Wrap(err, "unable stat logs for upload"), idle(t.metadata)))
	}

	// the tail is what explains how the workload ended, a log within the maximum is uploaded whole.
	maximum := int64(t.metadata.logMaximum)
	tail := io.NewSectionReader(logs, max(info.Size()-maximum, 0), maximum)

	if err = t.metadata.completion.Upload(computeapi.ContextWithCompletionToken(ctx, t.completiontoken()), t.workload.Id, t.duration, t.cause, tail, analytics); httpx.IsStatusError(err, http.StatusNotFound, http.StatusForbidden) != nil {
		// not found means we already uploaded the results, forbidden means the access token is invalid or expired
		// and will never be accepted, retrying forever would just spin.
		return discard(t.workload, t.metadata, t.bucket, idle(t.metadata))
	} else if err != nil {
		return failure(t.metadata, errorsx.Wrapf(err, "unable to upload completion: %s", t.workload.Id), newdelay(backoff.RandomFromRange(time.Second), t))
	}

	if t.cause != nil {
		return discard(t.workload, t.metadata, t.bucket, failure(t.metadata, errorsx.Wrap(t.cause, "work failed"), idle(t.metadata)))
	}

	return discard(t.workload, t.metadata, t.bucket, idle(t.metadata))
}

// record keeps the outcome locally before it is uploaded, a failure to record must not fail the completion.
func (t statecompleted) record(ctx context.Context, logpath string) {
	if t.metadata.history == nil {
		return
	}

	errorsx.Log(errorsx.Wrap(t.metadata.history.record(ctx, t.workload.Enqueued, t.cause, t.duration, logpath), "unable to record history"))
}

func discard(workload workloadstate, md metadata, bucket string, next state) statediscard {
	return statediscard{
		workload: workload,
		bucket:   bucket,
		metadata: md,
		n:        next,
	}
}

type statediscard struct {
	metadata
	workload workloadstate
	bucket   string
	n        state
}

func (t statediscard) Update(ctx context.Context) state {
	log.Println("discard initiated")
	defer log.Println("discard completed")
	defer func() {
		t.metadata.rm.Release(NewRuntimeResourcesFromDequeued(t.workload.Enqueued))
	}()

	defer func() {
		if err := NewCacheResolution(*t.metadata.dirs, cachedirs).Release(t.bucket); err != nil {
			log.Println("unable to release repo lock", err)
		}
	}()

	if err := t.metadata.dirs.Completed(uuidx.FromStringOrNil(t.workload.Id)); err != nil {
		return failure(t.metadata, errorsx.Wrap(err, "completion failed"), t.n)
	}

	// strictly probably not necessary, but ensure the workloads dont sync up by introducing a small randomized delay between workloads.
	return newdelay(backoff.DynamicHashDuration(100*time.Millisecond, strconv.FormatInt(int64(t.metadata.id), 36)), t.n)
}
