package testx

import (
	"bytes"
	"context"
	"crypto/md5"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/stretchr/testify/require"
)

func Fixture(path ...string) string {
	return filepath.Join(".fixtures", filepath.Join(path...))
}

// XFixture is Fixture for the .xfixtures directory of the package, static examples and the programs that tests build.
func XFixture(path ...string) string {
	return filepath.Join(".xfixtures", filepath.Join(path...))
}

// Read a file at the given path.
func Read(path ...string) io.Reader {
	return bytes.NewReader(errorsx.Must(os.ReadFile(filepath.Join(path...))))
}

// ReadString from the given file.
func ReadString(path ...string) string {
	return string(errorsx.Must(os.ReadFile(filepath.Join(path...))))
}

func ReadMD5(path ...string) string {
	d := md5.New()
	_ = errorsx.Must(d.Write(errorsx.Must(os.ReadFile(filepath.Join(path...)))))
	return uuidx.FromBytesOrNil(d.Sum(nil)).String()
}

// MustT is a small language extension for the common value, error return pattern.
func MustT[T any](v T, err error) func(t testing.TB) T {
	return func(t testing.TB) T {
		require.NoError(t, err)
		return v
	}
}

// Tempenvvar temporarily set the environment variable.
func Tempenvvar(k, v string, do func()) {
	o := os.Getenv(k)
	defer os.Setenv(k, o)
	if err := os.Setenv(k, v); err != nil {
		panic(err)
	}
	do()
}

func IOMD5(in io.Reader) string {
	digester := md5.New()
	errorsx.Must(io.Copy(digester, in))
	return uuidx.FromBytesOrNil(digester.Sum(nil)).String()
}

func IOString(in io.Reader) string {
	return string(errorsx.Must(io.ReadAll(in)))
}

func IOBytes(in io.Reader) []byte {
	return errorsx.Must(io.ReadAll(in))
}

func Context(t *testing.T) (context.Context, context.CancelFunc) {
	if deadline, ok := t.Deadline(); ok {
		return context.WithDeadline(context.Background(), deadline)
	}

	return context.WithCancel(context.Background())
}

func SkipInCICD(t *testing.T, msg string) {
	envx.Debug(os.Environ()...)
	if !envx.Boolean(false, "CI") {
		return
	}

	t.Skip(msg)
}

// CacheDir returns a cache directory function, shaped like userx.DefaultCacheDirectory, rooted in a
// temporary directory of the test.
func CacheDir(t testing.TB) func(rel ...string) string {
	root := t.TempDir()
	return func(rel ...string) string {
		return filepath.Join(root, filepath.Join(rel...))
	}
}
