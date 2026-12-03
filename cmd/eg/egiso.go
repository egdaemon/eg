package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/egvm"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/iox"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/runners"
	"github.com/opencontainers/go-digest"
)

type Egiso struct {
	Users     egisoCmdUsers     `cmd:"" name:"users" help:"list the users and groups of an egiso, for mapping its owners to virtual users"`
	Build     egisoCmdBuild     `cmd:"" name:"build" help:"build an egiso of the root container with buildah"`
	Initramfs egisoCmdInitramfs `cmd:"" name:"initramfs" help:"write the initramfs a macOS machine boots: vminit, and the modules it loads from a kernel's modules"`
}

// egisoCmdUsers lists every id an egiso defines or that owns its files, and the virtual user the
// default owner map exposes it as.
type egisoCmdUsers struct {
	Location string `arg:"" help:"path or https URL of the egiso"`
	TOC      string `name:"toc" help:"digest of the egiso's table of contents" required:""`
}

func (t egisoCmdUsers) Run(gctx *cmdopts.Global, tlsc *cmdopts.TLSConfig) (err error) {
	var (
		toc     digest.Digest
		archive *egiso.Archive
		users   []egiso.Account
		groups  []egiso.Account
	)

	if toc, err = digest.Parse(t.TOC); err != nil {
		return errorsx.Wrap(err, "invalid --toc")
	}

	if archive, err = egiso.Open(gctx.Context, tlsc.DefaultClient(), t.Location, toc); err != nil {
		return err
	}
	defer archive.Close()

	if users, groups, err = archive.Accounts(); err != nil {
		return err
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	accounts(w, "UID", users)
	fmt.Fprintln(w)
	accounts(w, "GID", groups)
	return w.Flush()
}

// accounts prints one row per id, with the virtual user the default owner map exposes it as.
func accounts(w io.Writer, column string, ids []egiso.Account) {
	owners := egiso.NewOwners()
	fmt.Fprintf(w, "%s\tNAME\tFILES\tEXPOSED AS\n", column)
	for _, a := range ids {
		fmt.Fprintf(w, "%d\t%s\t%d\t%s\n", a.ID, a.Name, a.Files, owners.Lookup(a.ID, a.Name))
	}
}

// egisoCmdBuild builds an egiso of the root container, as compute local --egiso does, into the user's cache,
// which keeps it until the next build, and copies it to output.
type egisoCmdBuild struct {
	Output        string `arg:"" help:"path the egiso is copied to"`
	Containerfile string `name:"containerfile" help:"Containerfile of the root container, the default root container when blank"`
	Dir           string `name:"directory" help:"context directory of the build" default:"${vars_cwd}"`
	Arch          string `name:"arch" help:"architecture of the egiso, the host's by default"`
}

func (t egisoCmdBuild) Run(gctx *cmdopts.Global) (err error) {
	var (
		uri      string
		tmp      string
		location string
		toc      string
	)

	if tmp, err = os.MkdirTemp("", "eg.egiso.*"); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	if uri, err = runners.RootEgiso(gctx.Context, userx.DefaultCacheDirectory("egiso"), t.Dir, filepath.Join(tmp, "Containerfile"), t.Containerfile, t.Arch); err != nil {
		return err
	}

	location, toc, _ = strings.Cut(uri, "#")
	if err = iox.Copy(location, t.Output); err != nil {
		return errorsx.Wrapf(err, "unable to copy the egiso to %s", t.Output)
	}

	log.Println("egiso", t.Output+"#"+toc)
	return nil
}

// egisoCmdInitramfs writes the initramfs of the machine image macOS machines boot, see egvm.Directory.
type egisoCmdInitramfs struct {
	VMInit string `name:"vminit" help:"vminit built for the kernel's architecture, see internal/egvm/vminit" required:""`
	Kernel string `arg:"" help:"directory of the kernel's modules, lib/modules/<release>/kernel"`
	Output string `arg:"" help:"path the initramfs is written to"`
}

func (t egisoCmdInitramfs) Run() (err error) {
	var (
		vminit []byte
		out    *os.File
	)

	if vminit, err = os.ReadFile(t.VMInit); err != nil {
		return err
	}

	if out, err = os.Create(t.Output); err != nil {
		return err
	}

	return errorsx.Compact(egvm.MachineInitramfs(out, vminit, t.Kernel), out.Close())
}
