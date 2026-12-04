// Package egiso reads egiso images: eStargz archives, their chunks compressed with gzip or zstd, read
// lazily through their table of contents.
// An archive is pinned to the digest of its table of contents, and every chunk of a file is
// checked against the digest the table records for it before any of it is returned. The archive
// is a read-only fs.FS whose symlinks resolve within the archive; a file's FileInfo.Sys is its
// *estargz.TOCEntry, which holds the owner (UID, GID, Uname, Gname) the image records.
//
// A Tree mounts archives and host directories at paths, and exposes the owners of each mount's files
// as the environment's virtual users through that mount's own Owners.
package egiso

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/containerd/stargz-snapshotter/estargz"
	"github.com/containerd/stargz-snapshotter/estargz/zstdchunked"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
)

// symlinks followed while resolving one name before giving up, like linux's MAXSYMLINKS.
const maxsymlinks = 40

// Archive is an egiso opened for reading.
type Archive struct {
	sr            *io.SectionReader
	r             *estargz.Reader
	v             estargz.TOCEntryVerifier
	closer        io.Closer
	named         func() (names, error)
	decompressors sync.Pool
}

// decompressor decompresses one chunk's member, a gzip member or a zstd frame, reused from chunk to chunk.
type decompressor struct {
	br *bufio.Reader
	gz *gzip.Reader
	zs *zstd.Decoder
}

// newdecompressor's zstd decoder decodes in the calling goroutine, and skips the frame's checksum, as the
// chunk's digest checks what it decodes.
func newdecompressor() any {
	var (
		zs, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.IgnoreChecksum(true))
	)

	return &decompressor{br: bufio.NewReaderSize(nil, 64<<10), gz: new(gzip.Reader), zs: zs}
}

// reader decompresses the member r holds, a zstd frame or a gzip member by its magic number.
func (t *decompressor) reader(r io.Reader) (_ io.Reader, err error) {
	var (
		zstdmagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
		magic     []byte
	)

	t.br.Reset(r)
	if magic, err = t.br.Peek(len(zstdmagic)); err != nil {
		return nil, err
	}
	if bytes.Equal(magic, zstdmagic) {
		return t.zs, t.zs.Reset(t.br)
	}
	return t.gz, t.gz.Reset(t.br)
}

// OpenURI opens the egiso uri names, as Open does: a local path or an https URL whose fragment is
// the digest of its table of contents.
func OpenURI(ctx context.Context, c *http.Client, uri string) (_ *Archive, err error) {
	var (
		toc digest.Digest
	)

	location, fragment, _ := strings.Cut(uri, "#")
	if toc, err = digest.Parse(fragment); err != nil {
		return nil, errorsx.Wrapf(err, "%s needs the digest of its table of contents as its fragment", location)
	}
	return Open(ctx, c, location, toc)
}

// Open opens the egiso at location, a local path or an https URL read with range requests through
// c, pinned to the digest of its table of contents.
func Open(ctx context.Context, c *http.Client, location string, toc digest.Digest) (_ *Archive, err error) {
	var (
		u  *url.URL
		f  *os.File
		sr *io.SectionReader
	)

	if u, err = url.Parse(location); err != nil {
		return nil, err
	}

	switch u.Scheme {
	case "https":
		if sr, err = Remote(ctx, c, location); err != nil {
			return nil, err
		}
		return New(sr, toc)
	case "":
	default:
		return nil, errorsx.Errorf("unsupported egiso location %q, use a path or an https URL", location)
	}

	if f, err = os.Open(location); err != nil {
		return nil, err
	}
	return OpenFile(f, toc)
}

// OpenFile opens the egiso in f, which the archive closes, pinned to the digest of its table of
// contents. f is closed when it does not hold the egiso.
func OpenFile(f *os.File, toc digest.Digest) (_ *Archive, err error) {
	var (
		st os.FileInfo
		a  *Archive
	)

	if st, err = f.Stat(); err != nil {
		return nil, errorsx.Compact(err, f.Close())
	}

	if a, err = New(io.NewSectionReader(f, 0, st.Size()), toc); err != nil {
		return nil, errorsx.Compact(err, f.Close())
	}
	a.closer = f
	return a, nil
}

// New opens the egiso in sr, pinned to the digest of its table of contents.
func New(sr *io.SectionReader, toc digest.Digest) (_ *Archive, err error) {
	var (
		r *estargz.Reader
		v estargz.TOCEntryVerifier
	)

	if r, err = estargz.Open(sr, estargz.WithDecompressors(new(zstdchunked.Decompressor))); err != nil {
		return nil, errorsx.Wrap(err, "unable to open the egiso")
	}

	if v, err = r.VerifyTOC(toc); err != nil {
		return nil, errorsx.Wrap(err, "unable to verify the egiso")
	}

	a := &Archive{sr: sr, r: r, v: v, decompressors: sync.Pool{New: newdecompressor}}
	a.named = sync.OnceValues(func() (names, error) { return directory(a) })
	return a, nil
}

// Digest returns the digest of the table of contents of the egiso in sr, which New pins it to. Nothing
// vouches for it but where sr came from.
func Digest(sr *io.SectionReader) (_ digest.Digest, err error) {
	var (
		r *estargz.Reader
	)

	if r, err = estargz.Open(sr, estargz.WithDecompressors(new(zstdchunked.Decompressor))); err != nil {
		return "", errorsx.Wrap(err, "unable to open the egiso")
	}
	return r.TOCDigest(), nil
}

// zstdchunks compresses an egiso's chunks as zstd frames, each declaring a window of one chunk, as no
// frame holds more: a decoder buffers twice the window its frame declares, where zstdchunked's own
// frames declare 8 MiB.
type zstdchunks struct {
	*zstdchunked.Compressor
	*zstdchunked.Decompressor
	encoders sync.Pool
}

func newzstdchunks(chunksize int) *zstdchunks {
	return &zstdchunks{
		Compressor:   &zstdchunked.Compressor{CompressionLevel: zstd.SpeedDefault},
		Decompressor: new(zstdchunked.Decompressor),
		encoders: sync.Pool{New: func() any {
			var (
				zs, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithLowerEncoderMem(true), zstd.WithWindowSize(chunksize))
			)

			return zs
		}},
	}
}

// Writer compresses the frame estargz writes next to w.
func (t *zstdchunks) Writer(w io.Writer) (estargz.WriteFlushCloser, error) {
	var (
		zs = t.encoders.Get().(*zstd.Encoder)
	)

	zs.Reset(w)
	return zstdframe{Encoder: zs, encoders: &t.encoders}, nil
}

// zstdframe returns its encoder to the pool once it closes its frame.
type zstdframe struct {
	*zstd.Encoder
	encoders *sync.Pool
}

func (t zstdframe) Close() error {
	if err := t.Encoder.Close(); err != nil {
		return err
	}
	t.encoders.Put(t.Encoder)
	return nil
}

// Build converts the tar archive to an egiso written to w, returning the digest of its table of
// contents, which Open and New pin it to. Unless options say otherwise, its chunks are zstd frames of
// at most 512 KiB: the host decompresses each chunk a machine reads, machine after machine, and zstd
// decompresses several times faster than gzip at about the same size. An open file holds the chunk it
// last read, and a read decompresses its chunk from the start, so a small chunk keeps both small.
func Build(tar *io.SectionReader, w io.Writer, options ...estargz.Option) (_ digest.Digest, err error) {
	var (
		blob      *estargz.Blob
		chunksize = 512 << 10
		defaults  = []estargz.Option{
			estargz.WithCompression(newzstdchunks(chunksize)),
			estargz.WithChunkSize(chunksize),
		}
	)

	if blob, err = estargz.Build(tar, append(defaults, options...)...); err != nil {
		return "", err
	}
	defer blob.Close()

	if _, err = io.Copy(w, blob); err != nil {
		return "", err
	}

	return blob.TOCDigest(), nil
}

// Close releases the file a local archive was opened from.
func (t *Archive) Close() error {
	if t.closer == nil {
		return nil
	}
	return t.closer.Close()
}

// Open opens the named file, following symlinks.
func (t *Archive) Open(name string) (fs.File, error) {
	var (
		e   *estargz.TOCEntry
		err error
	)

	if e, err = t.resolve("open", name, true); err != nil {
		return nil, err
	}

	return &file{archive: t, name: name, e: e}, nil
}

// Stat describes the named file, following symlinks.
func (t *Archive) Stat(name string) (fs.FileInfo, error) {
	return t.stat("stat", name, true)
}

// Lstat describes the named file without following a final symlink.
func (t *Archive) Lstat(name string) (fs.FileInfo, error) {
	return t.stat("lstat", name, false)
}

// ReadLink returns the target of the named symlink.
func (t *Archive) ReadLink(name string) (string, error) {
	e, err := t.resolve("readlink", name, false)
	if err != nil {
		return "", err
	}
	if e.Type != "symlink" {
		return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrInvalid}
	}
	return e.LinkName, nil
}

// ReadDir lists the named directory, sorted by name.
func (t *Archive) ReadDir(name string) ([]fs.DirEntry, error) {
	e, err := t.resolve("readdir", name, true)
	if err != nil {
		return nil, err
	}
	if e.Type != "dir" {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: syscall.ENOTDIR}
	}
	return t.entries(e), nil
}

func (t *Archive) stat(op string, name string, follow bool) (fs.FileInfo, error) {
	e, err := t.resolve(op, name, follow)
	if err != nil {
		return nil, err
	}
	return describe(e, path.Base(name)), nil
}

// entries lists a directory's children. A hardlink is described by the file it links to, under its
// own name.
func (t *Archive) entries(dir *estargz.TOCEntry) (entries []fs.DirEntry) {
	dir.ForeachChild(func(base string, child *estargz.TOCEntry) bool {
		if landmark(child.Name) {
			return true
		}
		if resolved, ok := t.r.Lookup(child.Name); ok {
			child = resolved
		}
		entries = append(entries, fs.FileInfoToDirEntry(describe(child, base)))
		return true
	})

	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries
}

// resolve finds the entry for name, a slash separated path within the archive. Symlinks in the
// directories leading to it are followed, and so is a final symlink when follow is set. An
// absolute target resolves from the archive's root, and `..` stops at the root.
func (t *Archive) resolve(op string, name string, follow bool) (*estargz.TOCEntry, error) {
	var (
		// the directories resolved so far, "" at the archive's root.
		dir   string
		next  string
		todo  []string
		hops  int
		e     *estargz.TOCEntry
		found bool
	)

	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	if name != "." {
		todo = strings.Split(name, "/")
	}

	for len(todo) > 0 {
		component := todo[0]
		todo = todo[1:]

		switch component {
		case "", ".":
			continue
		case "..":
			if dir = path.Dir(dir); dir == "." {
				dir = ""
			}
			continue
		}

		if next = component; dir != "" {
			next = dir + "/" + component
		}
		if e, found = t.r.Lookup(next); !found || landmark(e.Name) {
			return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
		}

		if e.Type == "symlink" && (len(todo) > 0 || follow) {
			if hops++; hops > maxsymlinks {
				return nil, &fs.PathError{Op: op, Path: name, Err: syscall.ELOOP}
			}
			if path.IsAbs(e.LinkName) {
				dir = ""
			}
			todo = append(strings.Split(e.LinkName, "/"), todo...)
			continue
		}

		if e.Type != "dir" && len(todo) > 0 {
			return nil, &fs.PathError{Op: op, Path: name, Err: syscall.ENOTDIR}
		}

		dir = next
	}

	e, _ = t.r.Lookup(dir)
	return e, nil
}

// landmark reports whether the entry is one of the markers estargz adds at the archive's root for
// prefetching, which are not files of the image.
func landmark(name string) bool {
	return name == estargz.PrefetchLandmark || name == estargz.NoPrefetchLandmark
}

// info names an entry by the path it was opened with: a symlink or hardlink describes its target
// under its own name.
type info struct {
	fs.FileInfo
	name string
}

func (t info) Name() string {
	return t.name
}

// entryinfo describes an entry of the archive under the name it was opened with.
type entryinfo struct {
	info
}

func describe(e *estargz.TOCEntry, name string) entryinfo {
	return entryinfo{info: info{FileInfo: e.Stat(), name: name}}
}

// ModTime is the Unix epoch for an entry estargz records no time for: it omits the epoch, and
// reports the omission as the zero time, which NFS and FUSE can not represent.
func (t entryinfo) ModTime() time.Time {
	if mtime := t.FileInfo.ModTime(); !mtime.IsZero() {
		return mtime
	}
	return time.Unix(0, 0)
}

type file struct {
	archive *Archive
	name    string
	e       *estargz.TOCEntry
	offset  int64
	// the verified chunk holding offset, and where in the file it starts.
	chunk   []byte
	chunkat int64
	// a directory's entries not yet returned by ReadDir.
	pending []fs.DirEntry
	listed  bool
}

func (t *file) Stat() (fs.FileInfo, error) {
	return describe(t.e, path.Base(t.name)), nil
}

func (t *file) Close() error {
	return nil
}

// Read reads the file a verified chunk at a time.
func (t *file) Read(p []byte) (n int, err error) {
	if t.e.Type == "dir" {
		return 0, &fs.PathError{Op: "read", Path: t.name, Err: syscall.EISDIR}
	}
	if t.offset >= t.e.Size {
		return 0, io.EOF
	}

	if t.offset < t.chunkat || t.offset >= t.chunkat+int64(len(t.chunk)) {
		if err = t.load(t.offset); err != nil {
			return 0, &fs.PathError{Op: "read", Path: t.name, Err: err}
		}
	}

	n = copy(p, t.chunk[t.offset-t.chunkat:])
	t.offset += int64(n)
	return n, nil
}

// Seek sets the offset of the next Read.
func (t *file) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += t.offset
	case io.SeekEnd:
		offset += t.e.Size
	default:
		return t.offset, &fs.PathError{Op: "seek", Path: t.name, Err: fs.ErrInvalid}
	}
	if offset < 0 {
		return t.offset, &fs.PathError{Op: "seek", Path: t.name, Err: fs.ErrInvalid}
	}

	t.offset = offset
	return offset, nil
}

// load reads the chunk holding off into the file's buffer, decompressing only the member that holds it,
// and checks it against the digest the table of contents records.
func (t *file) load(off int64) (err error) {
	var (
		v     digest.Verifier
		chunk []byte
		zr    io.Reader
		d     *decompressor
	)

	ce, ok := t.archive.r.ChunkEntryForOffset(t.e.Name, off)
	if !ok {
		return io.ErrUnexpectedEOF
	}

	if v, err = t.archive.v.Verifier(ce); err != nil {
		return err
	}

	// the buffer holds no verified chunk until this one checks out.
	chunk, t.chunk = t.chunk[:0], nil
	if int64(cap(chunk)) < ce.ChunkSize {
		chunk = make([]byte, ce.ChunkSize)
	}
	chunk = chunk[:ce.ChunkSize]

	d = t.archive.decompressors.Get().(*decompressor)
	defer t.archive.decompressors.Put(d)
	if zr, err = d.reader(io.NewSectionReader(t.archive.sr, ce.Offset, ce.NextOffset()-ce.Offset)); err != nil {
		return err
	}
	if _, err = io.CopyN(io.Discard, zr, ce.InnerOffset); err != nil {
		return err
	}
	if _, err = io.ReadFull(zr, chunk); err != nil {
		return err
	}

	if _, err = v.Write(chunk); err != nil {
		return err
	}
	if !v.Verified() {
		return errorsx.Errorf("chunk at %d does not match its digest", ce.ChunkOffset)
	}

	t.chunk, t.chunkat = chunk, ce.ChunkOffset
	return nil
}

// ReadDir lists a directory n entries at a time, or all of the rest when n is not positive.
func (t *file) ReadDir(n int) ([]fs.DirEntry, error) {
	if t.e.Type != "dir" {
		return nil, &fs.PathError{Op: "readdir", Path: t.name, Err: syscall.ENOTDIR}
	}

	if !t.listed {
		t.pending, t.listed = t.archive.entries(t.e), true
	}

	if n <= 0 {
		entries := t.pending
		t.pending = nil
		return entries, nil
	}

	if len(t.pending) == 0 {
		return nil, io.EOF
	}

	entries := t.pending[:min(n, len(t.pending))]
	t.pending = t.pending[len(entries):]
	return entries, nil
}
