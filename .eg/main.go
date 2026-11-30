package main

import (
	"context"
	"log"
	"time"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/eggit"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/egbug"
	"github.com/egdaemon/eg/runtime/x/wasi/egcoverage"
	"github.com/egdaemon/eg/runtime/x/wasi/egdb"
	"github.com/egdaemon/eg/runtime/x/wasi/eggolang"
)

// build tags that avoid cgo dependencies (gpgme, btrfs headers) pulled in by go.podman.io.
var cgotags = []string{"containers_image_openpgp", "exclude_graphdriver_btrfs"}

func main() {
	log.SetFlags(log.Lshortfile | log.LUTC | log.Ltime)
	ctx, done := context.WithTimeout(context.Background(), egenv.TTL())
	defer done()

	err := eg.Perform(
		ctx,
		eggit.AutoClone,
		eg.Parallel(
			eg.Build(eg.DefaultModule()),
		),
		egbug.Log("test suite initiated"),
		eggolang.New().Tags(cgotags...).Timeout(10*time.Minute).AutoInstall(),
		eggolang.New().Tags(cgotags...).Timeout(egenv.TTL()).Parallelism(4).Environ("EG_TEST_WASIP1").AutoTest(),
		egbug.Log("recording coverage initiated"),
		egcoverage.Report(eggolang.Coverage().MarkGeneratedExt(".gen.go", ".pb.go", ".autogen_test.go")...),
		// copies the binary built by AutoInstall into the workspace directory
		// so the default module's integration tests exercise the new binary.
		shell.Op(shell.Newf("install -m 0755 /home/egd/go/bin/eg %s", sharedbin())),
		egbug.Log("test suite completed"),
		eg.Module(
			ctx,
			eg.DefaultModule(),
			egbug.Log("integration tests initiated"),
			egbug.Debug(
				IntegrationTests,
				egbug.Cgroups,
				egbug.SystemdServices,
				egbug.SystemdFailures,
			),
			egbug.Log("integration tests completed"),
		),
		// keep the analytics database of a successful run in the cache for the next run, see egdb.Latest.
		egdb.Cache,
	)

	if err != nil {
		log.Fatalln(err)
	}
}

// path of the freshly installed eg binary within the workspace directory.
// the workspace is shared with nested modules, the ephemeral directory is not.
func sharedbin() string {
	return egenv.WorkspaceDirectory("eg")
}

func IntegrationTests(ctx context.Context, op eg.Op) error {
	// privileged is required to access the podman socket.
	// which works fine for the standard container runner
	// because the process is initiated as root.
	// but inside of a workload we need to reup privileges.
	runtime := shell.Runtime().
		Privileged().
		Timeout(egenv.TTL())
	// run through the freshly installed binary, it is also what gets mounted into nested modules.
	egbin := sharedbin()
	return eg.Perform(
		ctx,
		shell.Op(
			// important: envvars is the most likely to break, and ensures stability for runtimes.
			runtime.Newf("%s --hotswap compute local --default-module tests/envvars", egbin),
			// important: exercises the runner path (spool, queue, archive unpack) which compute local bypasses. limiting the scope for upload path failures.
			runtime.Newf("%s --hotswap compute archive --invalidate-cache tests/stress | %s --hotswap compute spooled", egbin, egbin),
			runtime.Newf("%s --hotswap compute local --default-module tests/concurrent", egbin),
			runtime.Newf("%s --hotswap compute local --default-module tests/metrics", egbin),
			runtime.Newf("%s --hotswap compute local --default-module tests/stress", egbin),
			runtime.Newf("%s --hotswap compute local --default-module tests/localref", egbin),
			runtime.Newf("%s --hotswap compute local --default-module tests/egdb", egbin),
			// baremetal inherits the environment of this workload, which carries the container directory layout.
			// regression: chdir /workload/.eg.cache: no such file or directory
			runtime.Newf("%s --hotswap compute baremetal --no-podman tests/baremetal", egbin).Lenient(true),
			runtime.Newf("%s --hotswap compute baremetal tests/baremetal-virtualization", egbin).Lenient(true),
			// runtime.Newf("%s --hotswap compute baremetal -vvvv tests/tty", egbin),
			// runtime.Newf("%s --hotswap compute baremetal tests/containers", egbin),
			// runtime.Newf("%s --hotswap compute baremetal -vv tests/gpgagent", egbin),
		),
	)
}
