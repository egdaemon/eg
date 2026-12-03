//go:build !darwin

package compute

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/runners"
	"github.com/egdaemon/eg/workspaces"
)

// builder runs the root container in podman.
func (t local) builder(_ *http.Client) runners.B {
	return runners.BFn(t.podman)
}

// rootegiso builds the egiso of the root container with buildah.
func (t local) rootegiso(ctx context.Context, _ *http.Client, ws workspaces.Context) (uri string, release string, err error) {
	var (
		containerfile string
	)

	if containerfile, err = t.containerfile(); err != nil {
		return "", "", err
	}

	uri, err = runners.RootEgiso(ctx, userx.DefaultCacheDirectory("egiso"), t.Dir, filepath.Join(ws.RuntimeDir, "Containerfile"), containerfile, t.Arch)
	return uri, "", err
}

// machineegbin mounts the eg running the command into the machine, as a container does, since the machine
// runs the host's OS.
func machineegbin() runners.MachineOption {
	return runners.MachineOptionEGBin(errorsx.Must(exec.LookPath(os.Args[0])))
}
