package main

import (
	"context"
	egrel "eg/compute/release/eg"
	_ "embed"
	"log"
	"path/filepath"
	"text/template"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/egfs"
	"github.com/egdaemon/eg/runtime/x/wasi/eggithub"
	"github.com/egdaemon/eg/runtime/x/wasi/eggolang"
	"github.com/egdaemon/eg/runtime/x/wasi/egtarball"
	"github.com/egdaemon/eg/runtime/x/wasi/egtemplate"
)

//go:embed eg.rb.tmpl
var formulasrc string

var formula = template.Must(template.New("eg.rb").Parse(formulasrc))

// formulapath is where the rendered formula is written.
func formulapath() string {
	return egenv.WorkspaceDirectory("eg.rb")
}

// brew renders the homebrew formula for the archive pattern into formulapath.
// the template values are computed when the operation runs, so it must run after the archive has been packed.
func brew(pattern string) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		return egfs.Install(formulapath(), egtemplate.Reader(formula, struct {
			URL     string
			SHA256  string
			Version string
		}{
			URL:     eggithub.DownloadURL(pattern),
			SHA256:  egtarball.SHA256(pattern),
			Version: eggithub.PatternVersion(),
		}))(ctx, o)
	}
}

// Baremetal command for darwin due to macosx nonsense for no cloud vms.
func main() {
	log.SetFlags(log.Flags() | log.Lshortfile)
	ctx, done := context.WithTimeout(context.Background(), egenv.TTL())
	defer done()

	pattern := egrel.TarDarwin()
	runtime := shell.Runtime().
		EnvironFrom(eggolang.Env()...).
		Environ("CGO_ENABLED", "1").
		Environ("CGO_LDFLAGS", "-L/opt/homebrew/lib").
		Environ("GOBIN", filepath.Join(egtarball.Path(pattern), "bin"))

	log.Println("directory", egtarball.Path(pattern))
	log.Println("archive", egtarball.Archive(pattern))
	log.Println("release", eggithub.PatternVersion())

	err := eg.Perform(
		ctx,
		eg.Sequential(
			shell.Op(
				runtime.Newf("go install --tags duckdb_use_lib ./cmd/..."),
				// Virtualization.framework boots a machine only for a binary signed with its entitlement.
				runtime.Newf("codesign -f -s - --entitlements internal/egvm/vz.entitlements %s", filepath.Join(egtarball.Path(pattern), "bin", "eg")),
				runtime.Newf("tree -L 3 %s", egtarball.Path(pattern)),
			),
			egtarball.Pack(pattern),
			egtarball.SHA256Op(pattern),
			brew(pattern),
			eggithub.Draft(egtarball.Archive(pattern), formulapath()),
		),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
