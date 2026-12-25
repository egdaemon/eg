//go:build darwin

package compute

import (
	"context"
	"net/http"

	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/egvm"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/runners"
	"github.com/egdaemon/eg/workspaces"
)

// releaseegiso is where eg's latest release publishes the egiso of the default root container, beside the
// kernel (.Image) and initramfs (.initramfs) a machine boots it with, see .eg/release/eg/egiso.
const releaseegiso = "https://github.com/egdaemon/eg/releases/latest/download/eg.darwin.arm64.egiso"

// builder runs the root container in a machine.
func (t local) builder(c *http.Client) runners.B {
	return runners.BFn(t.machine(c, ""))
}

// rootegiso returns the egiso of the root container, and the directory of the kernel and initramfs it boots
// with. The default root container's is the egiso eg's latest release publishes, which boots the machine that
// builds the egiso of a root container of the workload's own, since buildah runs on linux.
func (t local) rootegiso(ctx context.Context, c *http.Client, ws workspaces.Context) (uri string, release string, err error) {
	var (
		containerfile string
	)

	if containerfile, err = t.containerfile(); err != nil {
		return "", "", err
	}

	if uri, release, err = egiso.Released(ctx, c, userx.DefaultCacheDirectory("egiso.release"), releaseegiso); err != nil {
		return "", "", err
	}

	if stringsx.Blank(containerfile) {
		return uri, release, nil
	}

	uri, err = runners.MachineRootEgiso(ctx, c, ws, uri, t.Dir, containerfile, runners.MachineOptionVM(append(
		t.boot(release),
		egvm.OptionMountVolume(userx.DefaultCacheDirectory("egvm", "egiso.containers"), "/var/lib/containers"),
	)...))
	return uri, release, err
}

// machineegbin is a no-op: a machine runs linux, so it runs its image's eg, not the one running the command.
func machineegbin() runners.MachineOption {
	return runners.MachineOptionNoop
}
