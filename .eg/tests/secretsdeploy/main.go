// Package secretsdeploy is the minimum reproduction of a bw deploy workload that reads secrets.
// it mirrors the esuite deploy command `eg secrets read ${ESUITE_DEPLOY_SECRETS} > "%bw.archive.directory%/esuite.secret.env"`
// with the secret uri hardcoded and the output redirected into the archive directory.
package main

import (
	"context"
	"log"

	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/shell"
)

func main() {
	log.SetFlags(log.Flags() | log.Lshortfile)
	ctx, done := context.WithTimeout(context.Background(), egenv.TTL())
	defer done()

	var (
		archive = egenv.DirectoryTemp("secretsdeploy", "archive")
	)

	err := eg.Perform(
		ctx,
		shell.Op(
			shell.Newf("mkdir -p '%s'", archive),
			shell.Newf("eg secrets read gcpsm://example/broken > '%s/esuite.secret.env'", archive),
		),
	)

	if err != nil {
		log.Fatalln(err)
	}
}
