package cmdrepo

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/egdaemon/eg/authn"
	"github.com/egdaemon/eg/cmd/cmdidentity"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/compute"
	"github.com/egdaemon/eg/identity"
	"github.com/egdaemon/eg/internal/bytesx"
	"github.com/egdaemon/eg/internal/slicesx"
	"github.com/egdaemon/eg/internal/sshx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/repositories"
	"golang.org/x/crypto/ssh"
)

type Whoami struct {
	cmdopts.VCS `embed:""`
	SSHKeyPath  string `name:"sshkeypath" help:"path to ssh key to use" default:"${vars_ssh_key_path}"`
}

// Run reports the account the repository's workloads run as, the identity of the ssh key, the repository and
// whether its workloads may use shared compute, and the resources they default to:
//
//	account <id> - <description>
//	identity <id> - <name> - <fingerprint>
//	<repository> - compute shared|private
//	default workload cores <n> memory <n> vram <n>
func (t Whoami) Run(gctx *cmdopts.Global, tlscfg *cmdopts.TLSConfig, ident *cmdidentity.T) (err error) {
	signer, err := sshx.AutoCached(sshx.NewKeyGen(), t.SSHKeyPath)
	if err != nil {
		return err
	}

	c := tlscfg.DefaultClient()

	db, err := ident.Store()
	if err != nil {
		t.unresolved(signer)
		return err
	}
	defer db.Close()

	// prompts when ambiguous and interactive, the selection is remembered. otherwise the candidates are listed.
	r, err := identity.QueryVCSAuto(gctx.AccountID, gctx.ProfileID, t.VcsURI).Resolve(gctx.Context, db, c, signer, ident.Choose)
	if errors.Is(err, identity.ErrAmbiguous) {
		t.unresolved(signer)
		log.Println("account ambiguous, candidates:")
		for _, p := range r.Candidates {
			log.Println("profile", cmdidentity.TypographyAuthn(p))
		}
		log.Println("select one with `eg repo default account <id>`")
		return nil
	} else if err != nil {
		t.unresolved(signer)
		return err
	}

	account := r.Current.Account.Id

	// resolve only reports the candidates when the account is ambiguous, list everything the key is associated with.
	authed, err := identity.Profiles(gctx.Context, c, signer, gctx.AccountID, gctx.ProfileID)
	if err != nil {
		t.unresolved(signer)
		return err
	}

	current, _ := slicesx.Find(func(v *authn.Authn) bool { return v.Profile.GetAccountId() == account }, authed.Profiles...)
	repo, rerr := t.repository(gctx.Context, c, signer, account, gctx.ProfileID)

	log.Println("account", joined(account, current.GetAccount().GetDescription()))
	log.Println("identity", joined(fmt.Sprint(identity.ID(signer.PublicKey())), fmt.Sprint(cmdidentity.TypographyProfileCompact(current.GetProfile())), ssh.FingerprintSHA256(signer.PublicKey())))

	switch {
	case t.VcsURI == "":
		log.Println("repository none detected")
	case rerr != nil:
		log.Println(t.VcsURI)
		log.Println("unable to read the repository settings", rerr)
	case repo == nil:
		log.Println(t.VcsURI, "- not registered with the account")
	case repo.GetAllowShared():
		log.Println(t.VcsURI, "- compute shared")
	default:
		log.Println(t.VcsURI, "- compute private")
	}

	if repo != nil {
		log.Println("default workload cores", repo.GetCores(), "memory", bytesx.Unit(repo.GetMemory()), "vram", bytesx.Unit(repo.GetVram()))
	}

	return nil
}

// unresolved reports what is known without the account, used when it could not be determined.
func (t Whoami) unresolved(signer ssh.Signer) {
	log.Println("identity", cmdidentity.TypographySSHPublicKey(signer.PublicKey()))
	log.Println("repository", stringsx.DefaultIfBlank(t.VcsURI, "none detected"))
}

// repository the control plane's record of the repository, nil when there is no repository or it is not registered
// with the account. a repository that does not allow shared compute only ever runs on its own account's runners,
// see 'eg compute pub ls'.
func (t Whoami) repository(ctx context.Context, c *http.Client, signer ssh.Signer, aid string, pid string) (_ *repositories.Repository, err error) {
	if t.VcsURI == "" {
		return nil, nil
	}

	page, err := repositories.Search(ctx, authn.New(ctx, c, signer, aid, pid, compute.NewAuthzTokenSource), &repositories.SearchRequest{VcsUri: t.VcsURI, Limit: 100})
	if err != nil {
		return nil, err
	}

	if len(page.GetItems()) == 0 {
		return nil, nil
	}

	return page.GetItems()[0], nil
}

// joined the parts separated by ' - ', blank parts are skipped.
func joined(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " - ")
}
