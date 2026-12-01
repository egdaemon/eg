package egllm_test

import (
	"path/filepath"
	"testing"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/egtest"
	"github.com/egdaemon/eg/internal/testx"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/x/wasi/egllm"
	"github.com/stretchr/testify/require"
)

func TestPrepare(t *testing.T) {
	ctx, done := testx.Context(t)
	defer done()

	t.Setenv(eg.EnvComputeWorkspaceDirectory, t.TempDir())

	// the build outcome depends on the environment, on a host it is not implemented, within a workload the
	// control socket performs it. what matters is what is written for the container proxy, which builds from its own container.
	_ = egllm.Prepare(egllm.Runner())(ctx, egtest.Op())

	// every Prepare writes to an isolated directory of the workload directory, the one the container proxy sees,
	// the unit alongside the Containerfile as the directory is the build context.
	written, err := filepath.Glob(egenv.DirectoryWorkload(".eg.egllm.*", "Containerfile"))
	require.NoError(t, err)
	require.Len(t, written, 1)
	dir := filepath.Dir(written[0])
	require.Equal(t, testx.ReadMD5(".", "Containerfile"), testx.ReadMD5(dir, "Containerfile"))
	require.Equal(t, testx.ReadMD5(".", "llama-server.service"), testx.ReadMD5(dir, "llama-server.service"))
}
