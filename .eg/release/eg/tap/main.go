// Package main publishes the homebrew formula of the latest eg release to the egdaemon/homebrew-tap-bin tap.
//
// release/eg/brew renders the formula and attaches it to the release, this only commits it to the tap.
// users consume it with:
//
//	brew install egdaemon/tap-bin/eg
package main

import (
	"context"
	"eg/compute/maintainer"
	"log"
	"path/filepath"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/eggit"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/eggithub"
)

const remote = "https://github.com/egdaemon/homebrew-tap-bin.git"

func main() {
	var (
		ctx, done = context.WithTimeout(context.Background(), egenv.TTL())
		tap       = egenv.DirectoryWorkload("tap")
		rt        = shell.Env().
				EnvironFrom(eggithub.Env()...).
				Environ("GIT_AUTHOR_NAME", maintainer.Name).
				Environ("GIT_AUTHOR_EMAIL", maintainer.Email).
				Environ("GIT_COMMITTER_NAME", maintainer.Name).
				Environ("GIT_COMMITTER_EMAIL", maintainer.Email).
				Directory(tap)
		// gh resolves {owner}/{repo} from the git remote of the cloned repository, and tap does not exist yet.
		repo = rt.Directory(egenv.DirectoryWorking())
	)
	defer done()

	log.SetFlags(log.Flags() | log.Lshortfile | log.LUTC)

	err := eg.Perform(
		ctx,
		eggit.AutoClone,
		shell.Op(
			repo.New("gh auth setup-git"),
			repo.Newf("if [ -d %s/.git ]; then git -C %s pull -q --ff-only origin main; else git clone -q %s %s; fi", tap, tap, remote, tap),
			repo.Newf("mkdir -p %s", filepath.Join(tap, "Formula")),
			// the latest release, its formula points at the keg attached to it.
			repo.Newf("gh release download --pattern eg.rb --clobber --output %s", filepath.Join(tap, "Formula", "eg.rb")),
			rt.New("git add Formula/eg.rb"),
			rt.New("git diff --cached --quiet || (git commit -q -m 'update eg' && git push -q origin main)"),
		),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
