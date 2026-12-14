package workspaces_test

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/gitx"
	"github.com/egdaemon/eg/internal/md5x"
	"github.com/egdaemon/eg/internal/testx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/runtime/wasi/egunsafe"
	"github.com/egdaemon/eg/workspaces"
	"github.com/go-git/go-git/v6"
	"github.com/stretchr/testify/require"
)

func TestNewLocal(t *testing.T) {
	t.Run("does not leave the root of the run behind when setup fails", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		// a cancelled context fails the cache id after the root has been created.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		cachedir := testx.CacheDir(t)
		_, err := workspaces.NewLocal(ctx, uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.Error(t, err)

		_, err = os.Stat(filepath.Join(cwd, eg.WorkloadDirectory, egunsafe.ModuleRuntimeDirectory(uuidx.Max())))
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("roots in the workload directory of the repository when not launched by another workload", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, eg.WorkloadDirectory, egunsafe.ModuleRuntimeDirectory(uuidx.Max())), ws.Root)
	})

	t.Run("roots beside the root of the workload that launched it", func(t *testing.T) {
		shared := filepath.Join(t.TempDir(), eg.WorkloadDirectory)
		cwd := filepath.Join(shared, "m.aaaaaaaa.d", eg.WorkingDirectory)
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, filepath.Join(shared, "m.aaaaaaaa.d"))

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(shared, egunsafe.ModuleRuntimeDirectory(uuidx.Max())), ws.Root)
		require.Equal(t, filepath.Join(ws.Root, eg.RuntimeDirectory), ws.RuntimeDir)
	})

	t.Run("nested workloads share the directory of their roots at any depth", func(t *testing.T) {
		shared := filepath.Join(t.TempDir(), eg.WorkloadDirectory)
		cwd := filepath.Join(shared, "m.aaaaaaaa.d", eg.WorkingDirectory)
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, filepath.Join(shared, "m.aaaaaaaa.d"))

		cachedir := testx.CacheDir(t)
		first, err := workspaces.NewLocal(t.Context(), uuidx.MustParse("01890a5d-ac96-774b-bcce-b302099a1111"), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)

		// the first is the parent of the second, as baremetal provides its root to the workloads it runs.
		t.Setenv(eg.EnvComputeWorkloadDirectory, first.Root)

		second, err := workspaces.NewLocal(t.Context(), uuidx.MustParse("01890a5d-ac96-774b-bcce-b302099a2222"), sha256.New(), cachedir, first.WorkingDir, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Dir(first.Root), filepath.Dir(second.Root))
		require.Equal(t, len(first.RuntimeDir), len(second.RuntimeDir))
	})

	t.Run("roots in the workload directory of the repository when the launching workload is not in a workload directory", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		// containers provide the default root directory, whose parent is the filesystem root.
		t.Setenv(eg.EnvComputeWorkloadDirectory, eg.DefaultRootDirectory())

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(cwd, eg.WorkloadDirectory, egunsafe.ModuleRuntimeDirectory(uuidx.Max())), ws.Root)
	})

	t.Run("the repository is the working directory, not the root of the launching workload", func(t *testing.T) {
		shared := filepath.Join(t.TempDir(), eg.WorkloadDirectory)
		cwd := filepath.Join(shared, "m.aaaaaaaa.d", eg.WorkingDirectory)
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, filepath.Join(shared, "m.aaaaaaaa.d"))

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)

		target, err := os.Readlink(ws.WorkingDir)
		require.NoError(t, err)
		require.Equal(t, cwd, target)
	})

	t.Run("the cache is the repository's directory within the user cache, not within the repository", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)

		target, err := os.Readlink(filepath.Join(ws.Root, eg.CacheDirectory))
		require.NoError(t, err)
		require.Equal(t, cachedir(eg.CacheDirectory, md5x.String(cwd)), target)
		require.NoDirExists(t, filepath.Join(cwd, eg.CacheDirectory))
	})

	t.Run("different repositories get different cache directories", func(t *testing.T) {
		first := t.TempDir()
		second := t.TempDir()
		for _, cwd := range []string{first, second} {
			require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
			require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		}
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		cachedir := testx.CacheDir(t)
		a, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, first, "")
		require.NoError(t, err)
		b, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, second, "")
		require.NoError(t, err)

		atarget, err := os.Readlink(filepath.Join(a.Root, eg.CacheDirectory))
		require.NoError(t, err)
		btarget, err := os.Readlink(filepath.Join(b.Root, eg.CacheDirectory))
		require.NoError(t, err)
		require.NotEqual(t, atarget, btarget)
	})

	t.Run("the same repository gets the same cache directory on every run", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")

		cachedir := testx.CacheDir(t)
		first, err := workspaces.NewLocal(t.Context(), uuidx.MustParse("01890a5d-ac96-774b-bcce-b302099a1111"), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)
		second, err := workspaces.NewLocal(t.Context(), uuidx.MustParse("01890a5d-ac96-774b-bcce-b302099a2222"), sha256.New(), cachedir, cwd, "")
		require.NoError(t, err)
		require.NotEqual(t, first.Root, second.Root)

		ftarget, err := os.Readlink(filepath.Join(first.Root, eg.CacheDirectory))
		require.NoError(t, err)
		starget, err := os.Readlink(filepath.Join(second.Root, eg.CacheDirectory))
		require.NoError(t, err)
		require.Equal(t, ftarget, starget)
	})

	t.Run("a relative repository path gets the cache directory of its absolute path", func(t *testing.T) {
		parent := t.TempDir()
		cwd := filepath.Join(parent, "repo")
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, ".eg"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(cwd, ".eg", "main.go"), []byte("package main"), 0644))
		t.Setenv(eg.EnvComputeWorkloadDirectory, "")
		t.Chdir(parent)

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, "repo", "")
		require.NoError(t, err)

		target, err := os.Readlink(filepath.Join(ws.Root, eg.CacheDirectory))
		require.NoError(t, err)
		abs, err := filepath.Abs(cwd)
		require.NoError(t, err)
		require.Equal(t, cachedir(eg.CacheDirectory, md5x.String(abs)), target)
	})

	t.Run("test compute local config - default workload", func(t *testing.T) {
		root := t.TempDir()
		moduleDir := ".eg"
		moduleName := ""
		require.NoError(t, os.Mkdir(filepath.Join(root, moduleDir), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, moduleDir, "main.go"), []byte("package main"), 0644))

		hasher := sha256.New()
		fileBytes, err := os.ReadFile(filepath.Join(root, moduleDir, "main.go"))
		require.NoError(t, err)
		_, err = hasher.Write(fileBytes)
		require.NoError(t, err)
		expectedCID := uuidx.FromBytesOrNil(hasher.Sum(nil)).String()

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, root, moduleName)
		require.NoError(t, err)
		require.NotNil(t, ws)

		expectedRoot := filepath.Join(root, eg.WorkloadDirectory, "m.ffffffff.d")
		require.Equal(t, expectedCID, ws.CachedID)
		require.Equal(t, moduleName, ws.Module)
		require.Equal(t, expectedRoot, ws.Root)
		require.Equal(t, filepath.Join(expectedRoot, eg.ModuleDir), ws.ModuleDir)
		require.Equal(t, filepath.Join(expectedRoot, eg.RuntimeDirectory), ws.RuntimeDir)
		require.Equal(t, filepath.Join(expectedRoot, eg.WorkingDirectory), ws.WorkingDir)

		_, err = os.Stat(filepath.Join(expectedRoot, eg.CacheDirectory))
		require.NoError(t, err, "CacheDir should be created")
		_, err = os.Stat(filepath.Join(expectedRoot, ws.GenModDir))
		require.NoError(t, err, "GenModDir should be created")
		_, err = os.Stat(filepath.Join(expectedRoot, ws.BuildDir, ws.Module, eg.ModuleDir))
		require.NoError(t, err, "BuildDir should be created")
		_, err = os.Stat(ws.RuntimeDir)
		require.NoError(t, err, "RuntimeDir should be created")
		_, err = os.Stat(ws.WorkspaceDir)
		require.NoError(t, err, "WorkspaceDir should be created")
		require.Equal(t, filepath.Join(expectedRoot, eg.CacheDirectory, eg.DefaultModuleDirectory(), "wazcache"), ws.CacheDirWazero)
	})

	t.Run("test compute local config - specified workload", func(t *testing.T) {
		root := t.TempDir()
		moduleDir := ".eg"
		moduleName := "test-module"
		require.NoError(t, os.Mkdir(filepath.Join(root, moduleDir), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, moduleDir, "main.go"), []byte("package main"), 0644))

		hasher := sha256.New()
		fileBytes, err := os.ReadFile(filepath.Join(root, moduleDir, "main.go"))
		require.NoError(t, err)
		_, err = hasher.Write(fileBytes)
		require.NoError(t, err)
		expectedCID := uuidx.FromBytesOrNil(hasher.Sum(nil)).String()

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, root, moduleName)
		require.NoError(t, err)
		require.NotNil(t, ws)

		expectedRoot := filepath.Join(root, eg.WorkloadDirectory, "m.ffffffff.d")
		require.Equal(t, expectedCID, ws.CachedID)
		require.Equal(t, moduleName, ws.Module)
		require.Equal(t, expectedRoot, ws.Root)
		require.Equal(t, filepath.Join(expectedRoot, eg.ModuleDir), ws.ModuleDir)
		require.Equal(t, filepath.Join(expectedRoot, eg.RuntimeDirectory), ws.RuntimeDir)
		require.Equal(t, filepath.Join(expectedRoot, eg.WorkingDirectory), ws.WorkingDir)

		_, err = os.Stat(filepath.Join(expectedRoot, eg.CacheDirectory))
		require.NoError(t, err, "CacheDir should be created")
		_, err = os.Stat(filepath.Join(expectedRoot, ws.GenModDir))
		require.NoError(t, err, "GenModDir should be created")
		_, err = os.Stat(filepath.Join(expectedRoot, ws.BuildDir, ws.Module, eg.ModuleDir))
		require.NoError(t, err, "BuildDir should be created")
		_, err = os.Stat(ws.RuntimeDir)
		require.NoError(t, err, "RuntimeDir should be created")
		_, err = os.Stat(ws.WorkspaceDir)
		require.NoError(t, err, "WorkspaceDir should be created")
		require.Equal(t, filepath.Join(expectedRoot, eg.CacheDirectory, eg.DefaultModuleDirectory(), "wazcache"), ws.CacheDirWazero)
	})

	t.Run("working dir is a checked-out worktree, not a symlink, when root is a git repository", func(t *testing.T) {
		root := t.TempDir()
		moduleDir := ".eg"
		initRepo(t, root, moduleDir)

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, root, "")
		require.NoError(t, err)

		fi, err := os.Lstat(ws.WorkingDir)
		require.NoError(t, err)
		require.Zero(t, fi.Mode()&os.ModeSymlink, "WorkingDir should be a real directory, not a symlink")

		_, err = os.Stat(filepath.Join(ws.WorkingDir, moduleDir, "main.go"))
		require.NoError(t, err, "committed file should be checked out")

		_, err = os.Stat(filepath.Join(ws.WorkingDir, "untracked.txt"))
		require.ErrorIs(t, err, os.ErrNotExist, "uncommitted/untracked files should not carry over")

		// regression check: go-git v6's PlainOpen sandboxes path resolution
		// and used to reject the old symlink-based WorkingDir with
		// "path escapes from parent" -- a real worktree must open cleanly.
		_, err = git.PlainOpen(ws.WorkingDir)
		require.NoError(t, err, "git.PlainOpen should succeed against the linked worktree")
	})

	t.Run("the working dir knows the base of a repository that only has it as a remote-tracking branch", func(t *testing.T) {
		root := t.TempDir()
		moduleDir := ".eg"
		initRepo(t, root, moduleDir)

		// what a ci checkout looks like: a feature branch checked out and the default branch, which isn't
		// main or master, only as origin/develop.
		for _, args := range [][]string{
			{"branch", "-M", "develop"},
			{"update-ref", "refs/remotes/origin/develop", "develop"},
			{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop"},
			{"checkout", "-q", "-b", "feature"},
			{"commit", "-q", "--allow-empty", "-m", "feature"},
			{"branch", "-q", "-D", "develop"},
		} {
			out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
			require.NoErrorf(t, err, "git %v: %s", args, out)
		}

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, root, "")
		require.NoError(t, err)

		repo, err := git.PlainOpen(ws.WorkingDir)
		require.NoError(t, err)

		name, commit := gitx.DefaultBase(repo, git.DefaultRemoteName)
		require.Equal(t, "develop", name)

		source, err := git.PlainOpen(root)
		require.NoError(t, err)
		want, err := source.ResolveRevision("origin/develop")
		require.NoError(t, err)
		require.Equal(t, want.String(), commit)
	})

	t.Run("falls back to a symlink when root is not a git repository", func(t *testing.T) {
		root := t.TempDir()
		moduleDir := ".eg"
		require.NoError(t, os.Mkdir(filepath.Join(root, moduleDir), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, moduleDir, "main.go"), []byte("package main"), 0644))

		cachedir := testx.CacheDir(t)
		ws, err := workspaces.NewLocal(t.Context(), uuidx.Max(), sha256.New(), cachedir, root, "")
		require.NoError(t, err)

		fi, err := os.Lstat(ws.WorkingDir)
		require.NoError(t, err)
		require.NotZero(t, fi.Mode()&os.ModeSymlink, "WorkingDir should fall back to a symlink for a non-git root")
	})
}
