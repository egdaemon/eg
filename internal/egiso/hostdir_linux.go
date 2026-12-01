package egiso

import (
	"io/fs"
	"os"
	"path"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Lstat describes name without following a final symlink. openat2 resolves it beneath the directory,
// as os.Root does, in one call; kernels before openat2 fall back to os.Root. The descriptor is
// described and closed directly, not wrapped in an os.File, which would register it with the runtime
// only to close it.
func (t hostdir) Lstat(name string) (_ fs.FileInfo, err error) {
	var (
		dir *os.File
		fd  int
		st  = &hoststat{name: path.Base(name)}
	)

	if dir, err = t.self(); err != nil {
		return nil, err
	}

	how := unix.OpenHow{Flags: unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS}
	if fd, err = unix.Openat2(int(dir.Fd()), name, &how); err == unix.ENOSYS {
		return t.Root.Lstat(name)
	} else if err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}
	defer unix.Close(fd)

	if err = syscall.Fstat(fd, &st.sys); err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}
	return st, nil
}

// hoststat describes a host file as os.Lstat does, its Sys the *syscall.Stat_t.
type hoststat struct {
	name string
	sys  syscall.Stat_t
}

func (t *hoststat) Name() string {
	return t.name
}

func (t *hoststat) Size() int64 {
	return t.sys.Size
}

func (t *hoststat) Mode() fs.FileMode {
	var (
		mode = fs.FileMode(t.sys.Mode & 0777)
	)

	switch t.sys.Mode & syscall.S_IFMT {
	case syscall.S_IFBLK:
		mode |= fs.ModeDevice
	case syscall.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case syscall.S_IFDIR:
		mode |= fs.ModeDir
	case syscall.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case syscall.S_IFLNK:
		mode |= fs.ModeSymlink
	case syscall.S_IFSOCK:
		mode |= fs.ModeSocket
	}
	if t.sys.Mode&syscall.S_ISGID != 0 {
		mode |= fs.ModeSetgid
	}
	if t.sys.Mode&syscall.S_ISUID != 0 {
		mode |= fs.ModeSetuid
	}
	if t.sys.Mode&syscall.S_ISVTX != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}

func (t *hoststat) ModTime() time.Time {
	return time.Unix(t.sys.Mtim.Unix())
}

func (t *hoststat) IsDir() bool {
	return t.Mode().IsDir()
}

func (t *hoststat) Sys() any {
	return &t.sys
}
