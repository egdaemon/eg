package egiso

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostdir(t *testing.T) {
	// describes requires the hostdir's Lstat of name to describe the file as os.Lstat does.
	describes := func(t *testing.T, dir hostdir, base string, name string) {
		want, err := os.Lstat(filepath.Join(base, name))
		require.NoError(t, err)
		got, err := dir.Lstat(name)
		require.NoError(t, err)

		require.Equal(t, want.Name(), got.Name())
		require.Equal(t, want.Mode(), got.Mode())
		require.Equal(t, want.Size(), got.Size())
		require.Equal(t, want.IsDir(), got.IsDir())
		require.True(t, want.ModTime().Equal(got.ModTime()))
		require.Equal(t, *want.Sys().(*syscall.Stat_t), *got.Sys().(*syscall.Stat_t))
	}

	setup := func(t *testing.T) (string, hostdir) {
		base := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(base, "a", "b"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(base, "a", "b", "file"), []byte("contents"), 0640))
		require.NoError(t, os.Chtimes(filepath.Join(base, "a", "b", "file"), time.Unix(1, 2), time.Unix(3, 4)))
		require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(base, "a", "escape")))
		require.NoError(t, syscall.Mkfifo(filepath.Join(base, "a", "fifo"), 0600))
		require.NoError(t, os.Chmod(filepath.Join(base, "a", "b"), 0750|fs.ModeSticky))
		root, err := os.OpenRoot(base)
		require.NoError(t, err)
		t.Cleanup(func() { root.Close() })
		return base, newhostdir(root)
	}

	t.Run("describes a file", func(t *testing.T) {
		base, dir := setup(t)
		describes(t, dir, base, "a/b/file")
	})

	t.Run("describes a directory", func(t *testing.T) {
		base, dir := setup(t)
		describes(t, dir, base, "a")
	})

	t.Run("describes a sticky directory", func(t *testing.T) {
		base, dir := setup(t)
		describes(t, dir, base, "a/b")
	})

	t.Run("describes a symlink without following it", func(t *testing.T) {
		base, dir := setup(t)
		describes(t, dir, base, "a/escape")
	})

	t.Run("describes a fifo", func(t *testing.T) {
		base, dir := setup(t)
		describes(t, dir, base, "a/fifo")
	})

	t.Run("a missing name does not exist", func(t *testing.T) {
		_, dir := setup(t)
		_, err := dir.Lstat("a/missing")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("refuses a name through a symlink leaving the directory", func(t *testing.T) {
		_, dir := setup(t)
		_, err := dir.Lstat("a/escape/x")
		require.Error(t, err)
	})

	t.Run("refuses a name above the directory", func(t *testing.T) {
		_, dir := setup(t)
		_, err := dir.Lstat("../x")
		require.Error(t, err)
	})
}
