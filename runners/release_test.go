package runners

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egdaemon/eg/internal/egiso"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestReleased(t *testing.T) {
	// release builds an egiso holding hostname, and serves it with its kernel and initramfs, but for the
	// files omitted, counting the requests for whole files.
	release := func(t *testing.T, hostname string, omitted ...string) (srv *httptest.Server, toc digest.Digest, downloads *atomic.Int64) {
		var (
			out bytes.Buffer
		)

		layer := tarlayer(t, tarentry{name: "etc/hostname", data: hostname})
		toc, err := egiso.Build(io.NewSectionReader(bytes.NewReader(layer), 0, int64(len(layer))), &out)
		require.NoError(t, err)

		downloads = new(atomic.Int64)
		files := map[string][]byte{
			"/eg.darwin.arm64.egiso":     out.Bytes(),
			"/eg.darwin.arm64.Image":     []byte("kernel " + hostname),
			"/eg.darwin.arm64.initramfs": []byte("initramfs " + hostname),
		}
		for _, name := range omitted {
			delete(files, name)
		}
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, ok := files[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
				downloads.Add(1)
			}
			http.ServeContent(w, r, r.URL.Path, time.Time{}, bytes.NewReader(b))
		}))
		t.Cleanup(srv.Close)
		return srv, toc, downloads
	}

	t.Run("downloads the egiso, its kernel and initramfs pinned to its table of contents", func(t *testing.T) {
		srv, toc, _ := release(t, "egd\n")

		uri, dir, err := Released(t.Context(), srv.Client(), t.TempDir(), srv.URL+"/eg.darwin.arm64.egiso")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(dir, "root.egiso")+"#"+toc.String(), uri)

		archive, err := egiso.OpenURI(t.Context(), srv.Client(), uri)
		require.NoError(t, err)
		defer archive.Close()
		b, err := fs.ReadFile(archive, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))

		b, err = os.ReadFile(filepath.Join(dir, "Image"))
		require.NoError(t, err)
		require.Equal(t, "kernel egd\n", string(b))
		b, err = os.ReadFile(filepath.Join(dir, "initramfs"))
		require.NoError(t, err)
		require.Equal(t, "initramfs egd\n", string(b))
	})

	t.Run("downloads a release once", func(t *testing.T) {
		srv, _, downloads := release(t, "egd\n")
		cache := t.TempDir()

		first, _, err := Released(t.Context(), srv.Client(), cache, srv.URL+"/eg.darwin.arm64.egiso")
		require.NoError(t, err)
		second, _, err := Released(t.Context(), srv.Client(), cache, srv.URL+"/eg.darwin.arm64.egiso")
		require.NoError(t, err)

		require.Equal(t, first, second)
		require.EqualValues(t, 3, downloads.Load())
	})

	t.Run("keeps only the latest release", func(t *testing.T) {
		cache := t.TempDir()
		older, _, _ := release(t, "older\n")
		newer, toc, _ := release(t, "newer\n")

		_, _, err := Released(t.Context(), older.Client(), cache, older.URL+"/eg.darwin.arm64.egiso")
		require.NoError(t, err)
		_, _, err = Released(t.Context(), newer.Client(), cache, newer.URL+"/eg.darwin.arm64.egiso")
		require.NoError(t, err)

		entries, err := os.ReadDir(cache)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Equal(t, toc.Encoded(), entries[0].Name())
	})

	t.Run("refuses a release missing its kernel, leaving it unrecorded", func(t *testing.T) {
		srv, toc, _ := release(t, "egd\n", "/eg.darwin.arm64.Image")
		cache := t.TempDir()

		_, _, err := Released(t.Context(), srv.Client(), cache, srv.URL+"/eg.darwin.arm64.egiso")
		require.ErrorContains(t, err, "eg.darwin.arm64.Image")
		require.NoFileExists(t, filepath.Join(cache, toc.Encoded(), "toc"))
	})
}
