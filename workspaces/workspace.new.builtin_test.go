package workspaces_test

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/workspaces"
	"github.com/stretchr/testify/require"
)

func TestNewBuiltinRoot(t *testing.T) {
	t.Run("roots in the workload directory of the directory", func(t *testing.T) {
		cwd := t.TempDir()
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		ws, err := workspaces.NewBuiltin(t.Context(), uuidx.Max(), sha256.New(), cwd, "")
		require.NoError(t, err)

		root := filepath.Join(cwd, eg.WorkloadDirectory, "m.ffffffff.d")
		require.Equal(t, root, ws.Root)
		require.Equal(t, filepath.Join(root, eg.RuntimeDirectory), ws.RuntimeDir)
		require.Equal(t, filepath.Join(root, eg.WorkingDirectory), ws.WorkingDir)
		require.DirExists(t, ws.RuntimeDir)
		require.DirExists(t, ws.WorkspaceDir)
	})

	t.Run("does not leave the root of the run behind when setup fails", func(t *testing.T) {
		cwd := t.TempDir()
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		// a cancelled context fails the cache id after the root has been created.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := workspaces.NewBuiltin(ctx, uuidx.Max(), sha256.New(), cwd, "")
		require.Error(t, err)

		_, err = os.Stat(filepath.Join(cwd, eg.WorkloadDirectory, "m.ffffffff.d"))
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("does not root beside the workload that launched it", func(t *testing.T) {
		shared := filepath.Join(t.TempDir(), eg.WorkloadDirectory)
		cwd := filepath.Join(shared, "m.aaaaaaaa.d", eg.WorkingDirectory)
		require.NoError(t, os.MkdirAll(cwd, 0755))
		t.Setenv(eg.EnvComputeWorkloadDirectory, filepath.Join(shared, "m.aaaaaaaa.d"))

		ws, err := workspaces.NewBuiltin(t.Context(), uuidx.Max(), sha256.New(), cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, eg.WorkloadDirectory, "m.ffffffff.d"), ws.Root)
	})
}
