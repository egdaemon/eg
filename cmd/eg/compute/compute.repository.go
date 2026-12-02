package compute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/egdaemon/eg/authn"
	"github.com/egdaemon/eg/cmd/cmdidentity"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/compute"
	"github.com/egdaemon/eg/identity"
	"github.com/egdaemon/eg/internal/sshx"
	"github.com/egdaemon/eg/repositories"
)

// repositoryCmd shows how the control plane places the workloads of a repository, which account they run as
// and whether they may use runners shared by other accounts. a repository that does not allow shared compute
// only ever runs on its own account's runners, see 'eg compute pub ls'.
type repositoryCmd struct {
	cmdopts.VCS `embed:""`
	SSHKeyPath  string `name:"sshkeypath" help:"path to ssh key to use" default:"${vars_ssh_key_path}"`
}

func (t repositoryCmd) Run(gctx *cmdopts.Global, tlsc *cmdopts.TLSConfig, ident *cmdidentity.T) (err error) {
	signer, err := sshx.AutoCached(sshx.NewKeyGen(), t.SSHKeyPath)
	if err != nil {
		return err
	}

	aid, err := cmdidentity.AccountID(ident.With(identity.QueryVCSAuto(gctx.AccountID, gctx.ProfileID, t.VcsURI)).Resolve(tlsc.DefaultClient(), signer))
	if err != nil {
		return err
	}

	return t.show(gctx.Context, os.Stdout, authn.New(gctx.Context, tlsc.DefaultClient(), signer, aid, gctx.ProfileID, compute.NewAuthzTokenSource))
}

// show prints the repository's compute settings using the authorized client.
func (t repositoryCmd) show(ctx context.Context, w io.Writer, c *http.Client) (err error) {
	if t.VcsURI == "" {
		return errors.New("a repository is required, run within one or provide --vcs-uri")
	}

	page, err := repositories.Search(ctx, c, &repositories.SearchRequest{VcsUri: t.VcsURI, Limit: 100})
	if err != nil {
		return err
	}

	if len(page.GetItems()) == 0 {
		return fmt.Errorf("repository is not registered with the account: %s", t.VcsURI)
	}

	for _, r := range page.GetItems() {
		fmt.Fprintf(w, "repository:   %s\n", r.GetVcsUri())
		fmt.Fprintf(w, "account:      %s\n", r.GetAccountId())
		fmt.Fprintf(w, "allow shared: %t\n", r.GetAllowShared())
		fmt.Fprintf(w, "os/arch:      %s/%s\n", r.GetOs(), r.GetArch())
		fmt.Fprintf(w, "cores:        %d\n", r.GetCores())
		fmt.Fprintf(w, "memory:       %v\n", TypographyBytes(r.GetMemory()))
		fmt.Fprintf(w, "vram:         %v\n", TypographyBytes(r.GetVram()))
	}

	return nil
}
