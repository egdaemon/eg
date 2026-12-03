// Command egiso releases the machine macOS boots by default for this host's architecture: an egiso of the
// default root container, and Alpine's kernel with an initramfs of vminit and the kernel's modules, see
// egrel.Machine.
package main

import (
	"context"
	"log"
	"path/filepath"

	egrel "eg/compute/release/eg"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/eggit"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/egarch"
	"github.com/egdaemon/eg/runtime/x/wasi/eggithub"
	"github.com/egdaemon/eg/runtime/x/wasi/eggolang"
)

func main() {
	var (
		dir     = egenv.DirectoryWorkload("egiso")
		machine = filepath.Join(dir, egrel.Machine(egarch.Host()))
		alpine  = "https://dl-cdn.alpinelinux.org/alpine/latest-stable/releases/" + egarch.POSIX() + "/netboot"
		egbin   = filepath.Join(dir, "eg")
	)

	log.SetFlags(log.Flags() | log.Lshortfile | log.LUTC)
	ctx, done := context.WithTimeout(context.Background(), egenv.TTL())
	defer done()

	runtime := shell.Runtime().
		EnvironFrom(eggolang.Env()...).
		Directory(egenv.DirectoryWorking())

	err := eg.Perform(
		ctx,
		eggit.AutoClone,
		shell.Op(
			runtime.Newf("mkdir -p %s", dir),
			runtime.New("apt-get install -y squashfs-tools").Privileged(),
			// the eg of this commit, the packaged one predates the commands below.
			runtime.Newf("go build -tags containers_image_openpgp,exclude_graphdriver_btrfs -o %s ./cmd/eg", egbin),
			runtime.Newf("GOOS=linux GOARCH=%s CGO_ENABLED=0 go build -o %s/vminit ./internal/egvm/vminit", egarch.Host(), dir),
			runtime.Newf("curl -fsSLo %s/vmlinuz %s/vmlinuz-virt", dir, alpine),
			// alpine's kernel is an EFI zboot image: a gzip of the Image the machine boots, at the offset and of the
			// size its header records.
			runtime.Newf(`off=$(od -An -tu4 -j8 -N4 %[1]s/vmlinuz) && size=$(od -An -tu4 -j12 -N4 %[1]s/vmlinuz) && tail -c +$((off + 1)) %[1]s/vmlinuz | head -c $size | gunzip > %[2]s.Image`, dir, machine),
			runtime.Newf("curl -fsSLo %s/modloop-virt %s/modloop-virt", dir, alpine),
			runtime.Newf("unsquashfs -d %[1]s/modloop %[1]s/modloop-virt", dir),
			runtime.Newf("%[1]s egiso initramfs --vminit %[2]s/vminit %[2]s/modloop/modules/*/kernel %[3]s.initramfs", egbin, dir, machine),
			// buildah keeps its layers in the workload's container storage and the egiso in the workload's cache,
			// so a release builds again only the layers that changed.
			runtime.Newf("%s egiso build %s.egiso", egbin, machine).
				Privileged().
				Environ("CACHE_DIRECTORY", egenv.DirectoryCache()),
		),
		eggithub.Draft(machine+".egiso", machine+".Image", machine+".initramfs"),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
