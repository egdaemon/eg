package fsx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/systemx"
	"github.com/egdaemon/eg/internal/tracex"
)

func Wait(ctx context.Context, d time.Duration, path string) error {
	ctx, done := context.WithTimeout(ctx, d)
	defer done()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}

		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			runtime.Gosched()
			continue
		} else if err != nil {
			return err
		} else {
			return nil
		}
	}
}

// Locate - looks for the provided filename up the file tree.
// and returns the path once found, if no path is found then it returns
// the name without a directory, which makes its a relative path.
func Locate(name string) string {
	return LocateWithin(systemx.WorkingDirectoryOrDefault("."), name)
}

// Locate - looks for the provided filename up the file tree.
// and returns the path once found, if no path is found then it returns
// the name without a directory, which makes its a relative path.
func LocateWithin(dir, name string) string {
	// fallback to root so it'll stop immediately.
	for ; dir != "/"; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}

		// a relative dir reaches "." (or "" ) not "/", and filepath.Dir of those is itself, so stop when
		// there is no parent left to prevent looping forever.
		if filepath.Dir(dir) == dir {
			break
		}
	}

	return name
}

// LocateWithinUntil looks for the provided filename in dir and then each of its parents, up to and including
// stop. unlike LocateWithin it never looks above stop and returns an empty string when nothing is found.
// when dir is not within stop only dir itself is checked.
func LocateWithinUntil(dir, stop, name string) string {
	dir, stop = filepath.Clean(dir), filepath.Clean(stop)

	// never walk above a stop that dir is not beneath.
	if rel, err := filepath.Rel(stop, dir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		stop = dir
	}

	for {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}

		parent := filepath.Dir(dir)
		if dir == stop || parent == dir {
			return ""
		}

		dir = parent
	}
}

// LocateFirstInDir locates the first file in the given directory by name.
func LocateFirstInDir(dir string, names ...string) (result string) {
	for _, name := range names {
		result = filepath.Join(dir, name)
		if _, err := os.Stat(result); err == nil {
			break
		}
	}

	return result
}

// LocateFirstlocates the first path that exists, or an empty string if none.
func LocateFirst(paths ...string) (result string) {
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}

	return result
}

func LocatePhysicalPath(paths ...string) string {
	for _, path := range paths {
		// EvalSymlinks calculates the actual path after evaluating all symlinks
		realPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}

		if info, err := os.Stat(realPath); err == nil && info.IsDir() {
			return realPath
		}
	}
	return ""
}

// FileExists returns true IFF a non-directory file exists at the provided path.
func FileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		debugx.Println(errorsx.Wrapf(err, "failed to stat path: %s", path))
		return false
	}

	if info.IsDir() {
		return false
	}

	return true
}

// SymlinkExists returns true IFF a file exists and is a symlink to another file at the provided path.
func SymlinkExists(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return errorsx.Wrapf(err, "unable to stat: %s", path)
	}

	// Check if the file's mode indicates it is a symbolic link.
	// os.ModeSymlink is a bitmask for the file type.
	if info.Mode()&os.ModeSymlink == 0 {
		return errorsx.Errorf("not a symlink %v: %s", info.Mode(), path)
	}

	return nil
}

// FileExists returns true IFF a non-directory file exists at the provided path.
func DirExists(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		debugx.Println(errorsx.Wrapf(err, "failed to stat path: %s", path))
		return err
	}

	if !info.IsDir() {
		return errorsx.Errorf("not a directory %v: %s", info.Mode(), path)
	}

	return nil
}

func PrintEntry(path string, d fs.DirEntry) {
	info := errorsx.Zero(d.Info())
	errorsx.Log(log.Output(7, fmt.Sprintf("%v %4d %s\n", info.Mode(), info.Size(), path)))
}

func PrintFS(d fs.FS) {
	errorsx.Log(log.Output(2, fmt.Sprintln("--------- FS WALK INITIATED ---------")))
	defer func() { errorsx.Log(log.Output(3, fmt.Sprintln("--------- FS WALK COMPLETED ---------"))) }()

	err := fs.WalkDir(d, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		PrintEntry(path, d)

		return nil
	})
	if err != nil {
		errorsx.Log(log.Output(2, fmt.Sprintln("fs walk failed", err)))
	}
}

func PrintDir(d fs.FS) {
	errorsx.Log(log.Output(2, fmt.Sprintln("--------- PRINT DIR INITIATED ---------")))
	defer func() { errorsx.Log(log.Output(3, fmt.Sprintln("--------- PRINT DIR COMPLETED ---------"))) }()

	err := fs.WalkDir(d, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info := errorsx.Zero(d.Info())
		log.Printf("%v %4d %s\n", info.Mode(), info.Size(), info.Name())

		if d.IsDir() && info.Name() != "." {
			return fs.SkipDir
		}

		return nil
	})
	if err != nil {
		errorsx.Log(log.Output(2, fmt.Sprintln("print dir failed", err)))
	}
}

func Clone(ctx context.Context, src string, dst string) (err error) {
	sio, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sio.Close()

	dio, err := os.OpenFile(dst, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer dio.Close()

	if _, err = io.Copy(dio, sio); err != nil {
		return err
	}

	return nil
}

func CloneTree(ctx context.Context, dstdir string, rootdir string, archive fs.FS) (err error) {
	if err = os.MkdirAll(dstdir, 0700); err != nil {
		return err
	}

	return fs.WalkDir(archive, rootdir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// allow clone tree to be cancellable.
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if d.IsDir() && rootdir == path {
			return nil
		}

		// sockets, pipes and devices have no contents to copy.
		if d.Type()&(fs.ModeSocket|fs.ModeNamedPipe|fs.ModeDevice|fs.ModeCharDevice) != 0 {
			return nil
		}

		dst := filepath.Join(dstdir, strings.TrimPrefix(path, rootdir))
		if rootdir == path {
			dst = path
		}

		tracex.Println("cloning", rootdir, path, "->", dst, os.FileMode(0755), os.FileMode(0600))

		if d.IsDir() {
			return os.MkdirAll(dst, 0755)
		}

		c, err := archive.Open(path)
		if err != nil {
			return err
		}
		defer c.Close()

		df, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer df.Close()

		if _, err := io.Copy(df, c); err != nil {
			return err
		}

		return nil
	})
}

// JoinIfPresent joins rel onto root, blank when root is blank. a blank root means the directory is
// disabled and must stay blank, joining would turn it into a relative path.
func JoinIfPresent(root string, rel ...string) string {
	if root == "" {
		return ""
	}

	return filepath.Join(append([]string{root}, rel...)...)
}

// Relative reports path relative to dir. ok is false when path is not within dir, which includes
// paths that leave dir, e.g.) dir/../x, and siblings sharing a prefix with it, e.g.) dir-other/x.
func Relative(dir, path string) (rel string, ok bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}

	return rel, true
}

// Rebase locates name beneath from and returns where it is beneath to, blank when name does not exist beneath from.
// blank means nothing was found, it must stay blank, joining would turn it into to.
func Rebase(from, to, name string) string {
	if LocateFirst(filepath.Join(from, name)) == "" {
		return ""
	}

	return filepath.Join(to, name)
}

func MkDirs(perm fs.FileMode, paths ...string) (err error) {
	for _, p := range paths {
		if err = os.MkdirAll(p, perm); err != nil {
			return errorsx.Wrapf(err, "unable to create directory: %s", p)
		}

		if err = os.Chmod(p, perm); err != nil {
			return errorsx.Wrapf(err, "unable to set directory mod: %s", p)
		}
	}

	return nil
}

// RemoveAll removes path and everything beneath it. when removal is denied the
// directories are made writable and removed again, so read-only trees such as
// the golang module cache can be removed without paying for the walk otherwise.
func RemoveAll(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	} else if errorsx.Ignore(err, fs.ErrPermission) != nil {
		return err
	}

	errorsx.Log(filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}

		return os.Chmod(p, 0700)
	}))

	return os.RemoveAll(path)
}

// String reads the entire contents of the file at path and returns it as a string.
func String(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	raw, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}

	return string(raw), nil
}

func ErrIsNotExist(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}
