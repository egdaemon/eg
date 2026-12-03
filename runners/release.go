package runners

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/opencontainers/go-digest"
)

// ReleaseEgiso is where eg's latest release publishes the egiso of the default root container for this
// host, beside the kernel (.Image) and initramfs (.initramfs) a machine boots it with, see
// .eg/release/eg/egiso.
var ReleaseEgiso = "https://github.com/egdaemon/eg/releases/latest/download/eg." + runtime.GOOS + "." + runtime.GOARCH + ".egiso"

// Released returns the egiso published at location, pinned to the digest of its table of contents, and
// the directory holding the kernel and initramfs published beside it, see egvm.OptionDirectory. Each is
// downloaded once into cache, which keeps only the latest. Nothing vouches for the digest but where
// location is.
func Released(ctx context.Context, c *http.Client, cache, location string) (uri string, dir string, err error) {
	var (
		sr  *io.SectionReader
		toc digest.Digest
		at  = strings.TrimSuffix(location, ".egiso")
	)

	if sr, err = egiso.Remote(ctx, c, location); err != nil {
		return "", "", err
	}

	if toc, err = egiso.Digest(sr); err != nil {
		return "", "", errorsx.Wrapf(err, "unable to read the table of contents of %s", location)
	}

	dir = filepath.Join(cache, toc.Encoded())
	uri = filepath.Join(dir, "root.egiso") + "#" + toc.String()

	// the table of contents is written once every file is downloaded.
	if fsx.FileExists(filepath.Join(dir, "toc")) {
		return uri, dir, nil
	}

	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", "", errorsx.Wrap(err, "unable to create the release cache")
	}

	for _, f := range []struct{ from, name string }{{location, "root.egiso"}, {at + ".Image", "Image"}, {at + ".initramfs", "initramfs"}} {
		if err = download(ctx, c, f.from, filepath.Join(dir, f.name)); err != nil {
			return "", "", err
		}
	}

	if err = os.WriteFile(filepath.Join(dir, "toc"), []byte(toc), 0600); err != nil {
		return "", "", errorsx.Wrap(err, "unable to record the egiso's table of contents")
	}

	for stale := range fsx.KeepNewestN(1, fsx.Find(cache, fsx.Levels(1))).Each(ctx) {
		errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(stale), "release cache cleanup: %s", stale))
	}

	return uri, dir, nil
}

// download writes what url serves to path, through a temporary file, so an interrupted download is
// never taken for it.
func download(ctx context.Context, c *http.Client, url, path string) (err error) {
	var (
		req  *http.Request
		resp *http.Response
		tmp  *os.File
	)

	if req, err = httpx.Get(ctx, url); err != nil {
		return err
	}

	if resp, err = httpx.AsError(c.Do(req)); err != nil {
		return errorsx.Wrapf(err, "unable to download %s", url)
	}
	defer httpx.AutoClose(resp)

	if tmp, err = os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*"); err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if _, err = io.Copy(tmp, resp.Body); err != nil {
		return errorsx.Compact(errorsx.Wrapf(err, "unable to download %s", url), tmp.Close())
	}

	if err = tmp.Close(); err != nil {
		return err
	}

	return os.Rename(tmp.Name(), path)
}
