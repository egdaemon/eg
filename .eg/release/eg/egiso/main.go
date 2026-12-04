// Command egiso releases the machine macOS boots by default for this host's architecture: an egiso of the
// default root container, and the kernel of the ubuntu release it is built from, with an initramfs of vminit
// and the kernel's modules.
package main

import (
	"context"
	"log"
	"path/filepath"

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
		kernel  = filepath.Join(dir, "kernel")
		machine = filepath.Join(dir, "eg.darwin."+egarch.Host())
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
		// the eg of this commit, the packaged one predates the commands below.
		eggolang.New().Bin(dir).Timeout(egenv.TTL()).AutoInstall(),
		shell.Op(
			// vminit is the initramfs's init, which has no libc; AutoInstall's vminit links against it.
			runtime.Environ("CGO_ENABLED", "0").Newf("go build -o %s ./internal/egvm/vminit", filepath.Join(dir, "vminit")),
			// linux-image-virtual depends on the release's current kernel; its unsigned image is the EFI zboot
			// image the signed one wraps.
			runtime.Newf(`release=$(apt-cache depends linux-image-virtual | sed -n 's/.*Depends: linux-image-//p') && cd %[1]s && apt-get download linux-image-unsigned-$release linux-modules-$release && for deb in *.deb; do dpkg-deb -x $deb %[2]s; done`, dir, kernel),
			// a zboot image is a zstd of the Image the machine boots, at the offset and of the size its header records.
			runtime.Newf(`vmlinuz=$(ls %[1]s/boot/vmlinuz-*) && off=$(od -An -tu4 -j8 -N4 $vmlinuz) && size=$(od -An -tu4 -j12 -N4 $vmlinuz) && tail -c +$((off + 1)) $vmlinuz | head -c $size | zstd -dc > %[2]s.Image`, kernel, machine),
			runtime.Newf("%[1]s egiso initramfs --vminit %[2]s/vminit %[3]s/usr/lib/modules/*/kernel %[4]s.initramfs", egbin, dir, kernel, machine),
			// buildah keeps its layers in the workload's container storage and the egiso in the workload's cache,
			// so a release builds again only the layers that changed.
			runtime.Newf("%s egiso build %s.egiso", egbin, machine).
				Privileged().
				Environ("CACHE_DIRECTORY", egenv.DirectoryCache()).
				Timeout(egenv.TTL()),
		),
		eggithub.Draft(machine+".egiso", machine+".Image", machine+".initramfs"),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
