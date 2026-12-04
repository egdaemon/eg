package egiso_test

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/containerd/stargz-snapshotter/estargz"
	"github.com/containerd/stargz-snapshotter/estargz/zstdchunked"
	"github.com/egdaemon/eg/internal/egiso"
	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// gzipchunks compresses an egiso's chunks as gzip members, as egisos built before zstd are.
type gzipchunks struct {
	*estargz.GzipCompressor
	*estargz.GzipDecompressor
}

// image builds an egiso of a small root filesystem and the extra entries, with 1 KiB chunks so the
// large file spans many.
func image(t *testing.T, extra ...*tar.Header) (blob []byte, toc digest.Digest, large []byte) {
	var (
		out bytes.Buffer
	)

	tarball, large := rootfs(t, extra...)
	toc, err := egiso.Build(section(tarball), &out, estargz.WithChunkSize(1024))
	require.NoError(t, err)
	return out.Bytes(), toc, large
}

// rootfs writes a small root filesystem and the extra entries as a tar archive, with a large file of
// random bytes.
func rootfs(t *testing.T, extra ...*tar.Header) (tarball []byte, large []byte) {
	var (
		buf bytes.Buffer
	)

	large = make([]byte, 10*1024+7)
	_, err := rand.Read(large)
	require.NoError(t, err)

	tw := tar.NewWriter(&buf)
	write := func(h *tar.Header, body []byte) {
		h.ModTime = time.Unix(1700000000, 0)
		h.Size = int64(len(body))
		require.NoError(t, tw.WriteHeader(h))
		_, err := tw.Write(body)
		require.NoError(t, err)
	}
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0755}, nil)
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/hostname", Mode: 0644, Uid: 0, Gid: 0, Uname: "root", Gname: "root"}, []byte("egd\n"))
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/passwd", Mode: 0644}, []byte("root:x:0:0:root:/root:/bin/sh\negd:x:1000:1000::/home/egd:/bin/sh\nbob:x:1001:1001::/home/bob:/bin/sh\n"))
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/group", Mode: 0644}, []byte("root:x:0:\negd:x:1000:\nbob:x:1001:\ndocker:x:999:egd\n"))
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/orphan", Mode: 0644, Uid: 2000, Gid: 2000}, nil)
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "usr/", Mode: 0755}, nil)
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "usr/bin/", Mode: 0755}, nil)
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "usr/bin/tool", Mode: 0755}, []byte("#!/bin/sh\n"))
	write(&tar.Header{Typeflag: tar.TypeSymlink, Name: "bin", Linkname: "usr/bin"}, nil)
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "home/", Mode: 0755}, nil)
	write(&tar.Header{Typeflag: tar.TypeDir, Name: "home/egd/", Mode: 0700, Uid: 1000, Gid: 1000, Uname: "egd", Gname: "egd"}, nil)
	write(&tar.Header{Typeflag: tar.TypeReg, Name: "home/egd/large", Mode: 0600, Uid: 1000, Gid: 1000, Uname: "egd", Gname: "egd"}, large)
	write(&tar.Header{Typeflag: tar.TypeLink, Name: "home/egd/hard", Linkname: "home/egd/large"}, nil)
	write(&tar.Header{Typeflag: tar.TypeSymlink, Name: "home/egd/hosts", Linkname: "/etc/hostname"}, nil)
	write(&tar.Header{Typeflag: tar.TypeSymlink, Name: "home/egd/up", Linkname: "../../../../etc"}, nil)
	for _, h := range extra {
		write(h, nil)
	}
	require.NoError(t, tw.Close())

	return buf.Bytes(), large
}

func section(b []byte) *io.SectionReader {
	return io.NewSectionReader(bytes.NewReader(b), 0, int64(len(b)))
}

func TestArchive(t *testing.T) {
	blob, toc, large := image(t)
	archive, err := egiso.New(section(blob), toc)
	require.NoError(t, err)

	t.Run("is a valid fs.FS", func(t *testing.T) {
		require.NoError(t, fstest.TestFS(archive, "etc/hostname", "usr/bin/tool", "home/egd/large", "home/egd/hard", "home/egd/hosts", "bin"))
	})

	t.Run("reads a file", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("reads a file that spans many chunks", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "home/egd/large")
		require.NoError(t, err)
		require.Equal(t, large, b)
	})

	t.Run("reads a file's chunks in any order", func(t *testing.T) {
		var (
			f fs.File
		)

		f, err = archive.Open("home/egd/large")
		require.NoError(t, err)
		defer f.Close()

		for _, span := range []struct{ off, n int }{{9000, 100}, {10, 100}, {1000, 2100}, {10*1024 + 6, 1}, {0, 1}} {
			_, err = f.(io.Seeker).Seek(int64(span.off), io.SeekStart)
			require.NoError(t, err)
			b := make([]byte, span.n)
			_, err = io.ReadFull(f, b)
			require.NoError(t, err)
			require.Equal(t, large[span.off:span.off+span.n], b)
		}
	})

	t.Run("reads an archive whose chunks are gzip members", func(t *testing.T) {
		var (
			out     bytes.Buffer
			pinned  digest.Digest
			gzipped *egiso.Archive
			f       fs.File
			b       []byte
		)

		tarball, want := rootfs(t)
		pinned, err = egiso.Build(section(tarball), &out, estargz.WithChunkSize(1024), estargz.WithCompression(gzipchunks{estargz.NewGzipCompressor(), new(estargz.GzipDecompressor)}))
		require.NoError(t, err)
		gzipped, err = egiso.New(section(out.Bytes()), pinned)
		require.NoError(t, err)

		b, err = fs.ReadFile(gzipped, "home/egd/large")
		require.NoError(t, err)
		require.Equal(t, want, b)

		f, err = gzipped.Open("home/egd/large")
		require.NoError(t, err)
		defer f.Close()
		_, err = f.(io.Seeker).Seek(5000, io.SeekStart)
		require.NoError(t, err)
		b = make([]byte, 3000)
		_, err = io.ReadFull(f, b)
		require.NoError(t, err)
		require.Equal(t, want[5000:8000], b)

		b, err = fs.ReadFile(gzipped, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("reads a hardlink as the file it links to", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "home/egd/hard")
		require.NoError(t, err)
		require.Equal(t, large, b)
	})

	t.Run("follows a relative symlink in a directory", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "bin/tool")
		require.NoError(t, err)
		require.Equal(t, "#!/bin/sh\n", string(b))
	})

	t.Run("follows an absolute symlink from the archive's root", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "home/egd/hosts")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("stops a symlink's parent directories at the root", func(t *testing.T) {
		b, err := fs.ReadFile(archive, "home/egd/up/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("names a symlink by its own name", func(t *testing.T) {
		info, err := fs.Stat(archive, "bin")
		require.NoError(t, err)
		require.Equal(t, "bin", info.Name())
		require.True(t, info.IsDir())
	})

	t.Run("describes a symlink without following it", func(t *testing.T) {
		info, err := fs.Lstat(archive, "bin")
		require.NoError(t, err)
		require.Equal(t, fs.ModeSymlink, info.Mode().Type())

		target, err := fs.ReadLink(archive, "bin")
		require.NoError(t, err)
		require.Equal(t, "usr/bin", target)
	})

	t.Run("reports the owner the image records", func(t *testing.T) {
		info, err := fs.Stat(archive, "home/egd/large")
		require.NoError(t, err)
		e := info.Sys().(*estargz.TOCEntry)
		require.Equal(t, 1000, e.UID)
		require.Equal(t, 1000, e.GID)
		require.Equal(t, "egd", e.Uname)
		require.Equal(t, "egd", e.Gname)
		require.Equal(t, fs.FileMode(0600), info.Mode().Perm())
	})

	t.Run("reports the time the image records", func(t *testing.T) {
		var (
			info fs.FileInfo
		)

		info, err = fs.Stat(archive, "etc/hostname")
		require.NoError(t, err)
		require.True(t, time.Unix(1700000000, 0).Equal(info.ModTime()))
	})

	t.Run("reports an entry of the unix epoch at the epoch", func(t *testing.T) {
		var (
			buf   bytes.Buffer
			out   bytes.Buffer
			toc   digest.Digest
			epoch *egiso.Archive
			info  fs.FileInfo
			found []fs.DirEntry
		)

		tw := tar.NewWriter(&buf)
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0755, ModTime: time.Unix(0, 0)}))
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/hostname", Mode: 0644, ModTime: time.Unix(0, 0)}))
		require.NoError(t, tw.Close())

		toc, err = egiso.Build(section(buf.Bytes()), &out)
		require.NoError(t, err)
		epoch, err = egiso.New(section(out.Bytes()), toc)
		require.NoError(t, err)

		for _, name := range []string{".", "etc", "etc/hostname"} {
			info, err = fs.Stat(epoch, name)
			require.NoError(t, err)
			require.True(t, time.Unix(0, 0).Equal(info.ModTime()), name)
		}

		found, err = fs.ReadDir(epoch, "etc")
		require.NoError(t, err)
		info, err = found[0].Info()
		require.NoError(t, err)
		require.True(t, time.Unix(0, 0).Equal(info.ModTime()))
	})

	t.Run("lists the root without estargz's prefetch landmark", func(t *testing.T) {
		entries, err := fs.ReadDir(archive, ".")
		require.NoError(t, err)
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		require.Equal(t, []string{"bin", "etc", "home", "usr"}, names)

		_, err = archive.Open(estargz.NoPrefetchLandmark)
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("lists a directory in name order", func(t *testing.T) {
		entries, err := fs.ReadDir(archive, "home/egd")
		require.NoError(t, err)
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		require.Equal(t, []string{"hard", "hosts", "large", "up"}, names)
	})

	t.Run("reports a missing file", func(t *testing.T) {
		_, err := archive.Open("etc/missing")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("reports a file used as a directory", func(t *testing.T) {
		_, err := archive.Open("etc/hostname/x")
		require.ErrorIs(t, err, syscall.ENOTDIR)
	})

	t.Run("refuses a symlink loop", func(t *testing.T) {
		blob, toc, _ := image(t, &tar.Header{Typeflag: tar.TypeSymlink, Name: "loop", Linkname: "loop"})
		archive, err := egiso.New(section(blob), toc)
		require.NoError(t, err)

		_, err = archive.Open("loop")
		require.ErrorIs(t, err, syscall.ELOOP)
	})

	t.Run("refuses an invalid path", func(t *testing.T) {
		_, err := archive.Open("/etc/hostname")
		require.ErrorIs(t, err, fs.ErrInvalid)
	})
}

func TestBuild(t *testing.T) {
	// built writes a tar archive of one file of size random bytes and builds its egiso with options.
	built := func(t *testing.T, size int, options ...estargz.Option) (blob []byte, toc digest.Digest, body []byte) {
		var (
			tarball bytes.Buffer
			out     bytes.Buffer
		)

		body = make([]byte, size)
		_, err := rand.Read(body)
		require.NoError(t, err)
		tw := tar.NewWriter(&tarball)
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "file", Mode: 0644, Size: int64(size), ModTime: time.Unix(1700000000, 0)}))
		_, err = tw.Write(body)
		require.NoError(t, err)
		require.NoError(t, tw.Close())

		toc, err = egiso.Build(section(tarball.Bytes()), &out, options...)
		require.NoError(t, err)
		return out.Bytes(), toc, body
	}

	// chunks lists the size of each of the file's chunks and the archive from where each chunk's member starts.
	chunks := func(t *testing.T, blob []byte) (sizes []int64, members [][]byte) {
		r, err := estargz.Open(section(blob), estargz.WithDecompressors(new(zstdchunked.Decompressor)))
		require.NoError(t, err)
		e, ok := r.Lookup("file")
		require.True(t, ok)
		for off := int64(0); off < e.Size; {
			ce, ok := r.ChunkEntryForOffset("file", off)
			require.True(t, ok)
			sizes = append(sizes, ce.ChunkSize)
			members = append(members, blob[ce.Offset:])
			off = ce.ChunkOffset + ce.ChunkSize
		}
		return sizes, members
	}

	t.Run("writes chunks of at most 512 KiB as zstd frames", func(t *testing.T) {
		blob, _, _ := built(t, 1<<20+1)
		sizes, members := chunks(t, blob)
		require.Equal(t, []int64{512 << 10, 512 << 10, 1}, sizes)
		for _, member := range members {
			require.Equal(t, []byte{0x28, 0xb5, 0x2f, 0xfd}, member[:4])
		}
	})

	t.Run("declares a window of at most one chunk in each frame", func(t *testing.T) {
		var (
			h zstd.Header
		)

		blob, _, _ := built(t, 1<<20+1)
		_, members := chunks(t, blob)
		for _, member := range members {
			require.NoError(t, h.Decode(member))
			require.LessOrEqual(t, h.WindowSize, uint64(512<<10))
		}
	})

	t.Run("writes the chunk size options ask for", func(t *testing.T) {
		blob, _, _ := built(t, 3000, estargz.WithChunkSize(1024))
		sizes, _ := chunks(t, blob)
		require.Equal(t, []int64{1024, 1024, 952}, sizes)
	})

	t.Run("writes an archive New reads back", func(t *testing.T) {
		var (
			a *egiso.Archive
			b []byte
		)

		blob, toc, body := built(t, 1<<20+1)
		a, err := egiso.New(section(blob), toc)
		require.NoError(t, err)
		b, err = fs.ReadFile(a, "file")
		require.NoError(t, err)
		require.Equal(t, body, b)
	})
}

func TestAccounts(t *testing.T) {
	blob, toc, _ := image(t)
	archive, err := egiso.New(section(blob), toc)
	require.NoError(t, err)
	users, groups, err := archive.Accounts()
	require.NoError(t, err)

	t.Run("lists every uid that owns files or that /etc/passwd defines", func(t *testing.T) {
		require.Equal(t, []egiso.Account{
			{ID: 0, Name: "root", Files: 12},
			{ID: 1000, Name: "egd", Files: 3},
			{ID: 1001, Name: "bob", Files: 0},
			{ID: 2000, Name: "", Files: 1},
		}, users)
	})

	t.Run("lists every gid that owns files or that /etc/group defines", func(t *testing.T) {
		require.Equal(t, []egiso.Account{
			{ID: 0, Name: "root", Files: 12},
			{ID: 999, Name: "docker", Files: 0},
			{ID: 1000, Name: "egd", Files: 3},
			{ID: 1001, Name: "bob", Files: 0},
			{ID: 2000, Name: "", Files: 1},
		}, groups)
	})

	t.Run("names an id the image does not define from its table of contents", func(t *testing.T) {
		blob, toc, _ := image(t, &tar.Header{Typeflag: tar.TypeReg, Name: "etc/svc", Mode: 0644, Uid: 3000, Gid: 3000, Uname: "svc", Gname: "svc"})
		archive, err := egiso.New(section(blob), toc)
		require.NoError(t, err)
		users, groups, err := archive.Accounts()
		require.NoError(t, err)
		require.Contains(t, users, egiso.Account{ID: 3000, Name: "svc", Files: 1})
		require.Contains(t, groups, egiso.Account{ID: 3000, Name: "svc", Files: 1})
	})
}

func TestNew(t *testing.T) {
	blob, toc, _ := image(t)

	t.Run("refuses an archive whose table of contents does not match", func(t *testing.T) {
		_, err := egiso.New(section(blob), digest.FromString("other"))
		require.ErrorContains(t, err, "unable to verify the egiso")
	})

	t.Run("refuses a tampered chunk", func(t *testing.T) {
		archive, err := egiso.New(section(blob), toc)
		require.NoError(t, err)
		info, err := fs.Stat(archive, "home/egd/large")
		require.NoError(t, err)

		// flip a byte in the middle of the large file's compressed chunks: the table of contents
		// still matches, but the chunk holding it doesn't.
		tampered := bytes.Clone(blob)
		e := info.Sys().(*estargz.TOCEntry)
		tampered[e.Offset+40] ^= 0xff
		archive, err = egiso.New(section(tampered), toc)
		require.NoError(t, err)

		_, err = fs.ReadFile(archive, "home/egd/large")
		require.Error(t, err)
	})
}

func TestDigest(t *testing.T) {
	blob, toc, _ := image(t)

	t.Run("is the digest the archive was built with", func(t *testing.T) {
		d, err := egiso.Digest(section(blob))
		require.NoError(t, err)
		require.Equal(t, toc, d)
	})

	t.Run("refuses what is not an egiso", func(t *testing.T) {
		_, err := egiso.Digest(section(make([]byte, 1024)))
		require.ErrorContains(t, err, "unable to open the egiso")
	})
}

func TestOpen(t *testing.T) {
	blob, toc, _ := image(t)
	path := filepath.Join(t.TempDir(), "root.egiso")
	require.NoError(t, os.WriteFile(path, blob, 0600))

	t.Run("opens a local archive", func(t *testing.T) {
		archive, err := egiso.Open(t.Context(), http.DefaultClient, path, toc)
		require.NoError(t, err)
		defer archive.Close()

		b, err := fs.ReadFile(archive, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("refuses a location that is not a path or an https URL", func(t *testing.T) {
		_, err := egiso.Open(t.Context(), http.DefaultClient, "http://example.com/root.egiso", toc)
		require.ErrorContains(t, err, "unsupported egiso location")
	})
}

func TestOpenURI(t *testing.T) {
	blob, toc, _ := image(t)
	path := filepath.Join(t.TempDir(), "root.egiso")
	require.NoError(t, os.WriteFile(path, blob, 0600))

	t.Run("opens the archive the uri names, pinned to its fragment", func(t *testing.T) {
		archive, err := egiso.OpenURI(t.Context(), http.DefaultClient, path+"#"+toc.String())
		require.NoError(t, err)
		defer archive.Close()

		b, err := fs.ReadFile(archive, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
	})

	t.Run("refuses a uri without a digest", func(t *testing.T) {
		_, err := egiso.OpenURI(t.Context(), http.DefaultClient, path)
		require.Error(t, err)
	})

	t.Run("refuses a fragment that is not a digest", func(t *testing.T) {
		_, err := egiso.OpenURI(t.Context(), http.DefaultClient, path+"#e3b0c442")
		require.Error(t, err)
	})

	t.Run("refuses a digest the archive's table of contents does not match", func(t *testing.T) {
		_, err := egiso.OpenURI(t.Context(), http.DefaultClient, path+"#sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
		require.Error(t, err)
	})
}

func TestRemote(t *testing.T) {
	blob, toc, large := image(t)

	t.Run("reads only the ranges it needs", func(t *testing.T) {
		var (
			served int64
		)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cw := &counter{ResponseWriter: w}
			http.ServeContent(cw, r, "root.egiso", time.Time{}, bytes.NewReader(blob))
			served += cw.n
		}))
		defer srv.Close()

		sr, err := egiso.Remote(t.Context(), srv.Client(), srv.URL+"/root.egiso")
		require.NoError(t, err)
		archive, err := egiso.New(sr, toc)
		require.NoError(t, err)

		b, err := fs.ReadFile(archive, "etc/hostname")
		require.NoError(t, err)
		require.Equal(t, "egd\n", string(b))
		require.Less(t, served, int64(len(blob)), "the large file was not fetched")

		b, err = fs.ReadFile(archive, "home/egd/large")
		require.NoError(t, err)
		require.Equal(t, large, b)
	})

	t.Run("refuses a server that ignores ranges", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1024")
			if r.Method == http.MethodGet {
				w.Write(make([]byte, 1024))
			}
		}))
		defer srv.Close()

		sr, err := egiso.Remote(t.Context(), srv.Client(), srv.URL)
		require.NoError(t, err)
		_, err = egiso.New(sr, toc)
		require.ErrorContains(t, err, "does not serve ranges")
	})
}

// counter counts the body bytes a handler writes.
type counter struct {
	http.ResponseWriter
	n int64
}

func (t *counter) Write(p []byte) (int, error) {
	n, err := t.ResponseWriter.Write(p)
	t.n += int64(n)
	return n, err
}
