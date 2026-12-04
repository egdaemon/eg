package main

import (
	"context"
	"log"
	"time"

	egrel "eg/compute/release/eg"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/eggit"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/eggithub"
	"github.com/egdaemon/eg/runtime/x/wasi/egpool"
	"github.com/egdaemon/eg/runtime/x/wasi/egtarball"
	"github.com/egdaemon/eg/runtime/x/wasi/egx"
)

func main() {
	log.SetFlags(log.Flags() | log.Lshortfile | log.LUTC)
	ctx, done := context.WithTimeout(context.Background(), egenv.TTL())
	defer done()

	uploads := egpool.New(4, func(cmd string) eg.OpFn {
		return shell.Op(shell.Env().New(cmd).Attempts(3))
	})

	err := eg.Perform(
		ctx,
		eggit.AutoClone,
		shell.Op(shell.Env().New("eg login")),
		eggithub.DraftClean(0),
		// every workload drafts into the same release, create it once up front so they don't race to create it.
		eggithub.Draft(),
		// macosx has no cloud vms, a github runner builds the brew keg of this commit into the release. promote
		// does not wait on it while the runner is new, it uploads to the release once published too.
		shell.Op(shell.Env().EnvironFrom(eggithub.Env()...).Newf("gh workflow run release.macos.yml --ref main -f commit=%s", eggit.EnvCommit().Hash.String()).Attempts(3)),
		uploads.Run(egpool.Slice(
			"eg compute upload --no-follow --ttl=3h --arch=arm64 --cores=3 --memory=3g release/eg/targz",
			"eg compute upload --no-follow --arch=amd64 --cores=8 --memory=18g release/eg/targz",
			"eg compute upload --no-follow --arch=amd64 --cores=8 --memory=18g release/eg/archlinux",
			"eg compute upload --no-follow --arch=amd64 --cores=8 --memory=18g release/eg/debian",
			"eg compute upload --no-follow --arch=amd64 --cores=8 --memory=18g release/egcoreutils",
			"eg compute upload --no-follow --ttl=3h --arch=arm64 --cores=3 --memory=3g release/eg/egiso",
		)),
		egx.Retry(0).Delay(30*time.Second).Run(
			eggithub.Promote(
				egtarball.Name(egrel.TarLinux("amd64")),
				egtarball.Name(egrel.TarLinux("arm64")),
				"egd-*.pkg.tar.*",
				"eg_*_amd64.deb",
				"egcoreutils_*_amd64.deb",
				"eg.darwin.arm64.egiso",
				"eg.darwin.arm64.Image",
				"eg.darwin.arm64.initramfs",
			),
		),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
