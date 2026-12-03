//go:build darwin

package compute

import (
	"context"
	"net/http"
	"runtime"

	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/runners"
	"github.com/egdaemon/eg/workspaces"
)

// releaseegiso is where eg's latest release publishes the egiso of the default root container, beside the
// kernel (.Image) and initramfs (.initramfs) a machine boots it with, see .eg/release/eg/egiso.
var releaseegiso = "https://github.com/egdaemon/eg/releases/latest/download/eg.darwin." + runtime.GOARCH + ".egiso"

// builder runs the default root container in a machine, and a root container of the workload's own in
// podman, since nothing on macOS can build an egiso of it.
func (t local) builder(c *http.Client) runners.B {
	return runners.BFn(func(ctx context.Context, ws workspaces.Context, uid uuidx.UUID, canonicaluri string, envb *envx.Builder) (_ runners.T, err error) {
		var (
			containerfile string
		)

		if containerfile, err = t.containerfile(); err != nil {
			return nil, err
		}

		if stringsx.Blank(containerfile) {
			return t.machine(c, "")(ctx, ws, uid, canonicaluri, envb)
		}

		return t.podman(ctx, ws, uid, canonicaluri, envb)
	})
}

// rootegiso returns the egiso of the default root container eg's latest release publishes, and the directory
// of the kernel and initramfs it boots with.
func (t local) rootegiso(ctx context.Context, c *http.Client, _ workspaces.Context) (uri string, release string, err error) {
	var (
		containerfile string
	)

	if containerfile, err = t.containerfile(); err != nil {
		return "", "", err
	}

	if stringsx.Present(containerfile) {
		return "", "", errorsx.Errorf("building the egiso of %s needs buildah, which runs on linux; pass the egiso to boot with --egiso", containerfile)
	}

	return egiso.Released(ctx, c, userx.DefaultCacheDirectory("egiso.release"), releaseegiso)
}

// machineegbin is a no-op: a machine runs linux, so it runs its image's eg, not the one running the command.
func machineegbin() runners.MachineOption {
	return runners.MachineOptionNoop
}
