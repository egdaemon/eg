package cmdrepo

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/egdaemon/eg/authn"
	"github.com/egdaemon/eg/cmd/cmdidentity"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/cmd/cmdtypography"
	"github.com/egdaemon/eg/compute"
	"github.com/egdaemon/eg/identity"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/internal/sshx"
	"github.com/egdaemon/eg/schedules"
	"golang.org/x/term"
)

type Schedule struct {
	Ls ScheduleLs `cmd:"" name:"ls" help:"list the schedules of the account, state is ⏸ paused or ⏱ active"`
	Rm ScheduleRm `cmd:"" name:"rm" help:"remove schedules by id"`
}

type ScheduleLs struct {
	cmdopts.VCS `embed:""`
	SSHKeyPath  string `name:"sshkeypath" help:"path to ssh key to use" default:"${vars_ssh_key_path}"`
	Query       string `name:"query" help:"only schedules whose description matches"`
	Limit       uint64 `name:"limit" help:"page size used when retrieving schedules" default:"100" hidden:"true"`
}

func (t ScheduleLs) Run(gctx *cmdopts.Global, tlsc *cmdopts.TLSConfig, ident *cmdidentity.T) (err error) {
	// '-' is the escape hatch for removing the default detected repository from the filter.
	if t.VcsURI == "-" {
		t.VcsURI = ""
	}

	signer, err := sshx.AutoCached(sshx.NewKeyGen(), t.SSHKeyPath)
	if err != nil {
		return err
	}

	aid, err := cmdidentity.AccountID(ident.With(identity.QueryVCSAuto(gctx.AccountID, gctx.ProfileID, t.VcsURI)).Resolve(tlsc.DefaultClient(), signer))
	if err != nil {
		return err
	}

	items, err := t.list(gctx.Context, authn.New(gctx.Context, tlsc.DefaultClient(), signer, aid, gctx.ProfileID, compute.NewAuthzTokenSource))
	if err != nil {
		return err
	}

	_, _ = lipgloss.Println(renderSchedules(items...))

	return nil
}

// list retrieves every schedule of the account matching the filters, following the pages.
func (t ScheduleLs) list(ctx context.Context, c *http.Client) (items []*schedules.Schedule, err error) {
	req := &schedules.ScheduleSearchRequest{Query: t.Query, VcsUri: t.VcsURI, Limit: t.Limit}

	for {
		resp, err := schedules.Search(ctx, c, req)
		if err != nil {
			return nil, err
		}

		items = append(items, resp.GetItems()...)

		if resp.GetNext().GetOffset() == 0 {
			return items, nil
		}

		req.Offset = resp.GetNext().GetOffset()
	}
}

// renderSchedules renders the schedules as a table, shrunk to the terminal when there is one.
func renderSchedules(items ...*schedules.Schedule) string {
	var (
		bold = lipgloss.NewStyle().Bold(true)
		rows = make([][]string, 0, len(items))
	)

	for _, s := range items {
		rows = append(rows, []string{
			fmt.Sprintf("%v", TypographyScheduleState(s)),
			s.GetId(),
			fmt.Sprintf("%.64v", s.GetDescription()),
			s.GetEntry(),
			s.GetCron(),
			fmt.Sprintf("%v", TypographySchedulePlatform(s)),
			fmt.Sprintf("%v", cmdtypography.TimestampRFC3339(s.GetLastrunAt()).Layout(time.DateTime).Zero("").Infinity("", "")),
			fmt.Sprintf("%v", cmdtypography.TimestampRFC3339(s.GetNextrunAt()).Layout(time.DateTime).Zero("").Infinity("", "")),
		})
	}

	tbl := table.New().
		Border(lipgloss.NormalBorder()).
		Headers("STATE", "ID", "DESCRIPTION", "ENTRY", "CRON", "OS/ARCH", "LAST RUN", "NEXT RUN").
		Rows(rows...).
		Wrap(true).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return bold.Padding(0, 1)
			}
			return lipgloss.NewStyle().Padding(0, 1)
		})

	// fit the terminal when there is one. GetSize errors for pipes/redirects, in which case the natural width is kept.
	// Width also expands tables, so only ever shrink.
	if width, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
		tbl = tbl.Width(min(width, lipgloss.Width(tbl.String())))
	}

	return fmt.Sprintf("schedules: %d\n\n%s", len(items), tbl.String())
}

type ScheduleRm struct {
	cmdopts.VCS `embed:""`
	SSHKeyPath  string   `name:"sshkeypath" help:"path to ssh key to use" default:"${vars_ssh_key_path}"`
	IDs         []string `arg:"" name:"id" help:"ids of the schedules to remove, see 'eg repo schedule ls'"`
}

func (t ScheduleRm) Run(gctx *cmdopts.Global, tlsc *cmdopts.TLSConfig, ident *cmdidentity.T) (err error) {
	signer, err := sshx.AutoCached(sshx.NewKeyGen(), t.SSHKeyPath)
	if err != nil {
		return err
	}

	aid, err := cmdidentity.AccountID(ident.With(identity.QueryVCSAuto(gctx.AccountID, gctx.ProfileID, t.VcsURI)).Resolve(tlsc.DefaultClient(), signer))
	if err != nil {
		return err
	}

	return t.remove(gctx.Context, authn.New(gctx.Context, tlsc.DefaultClient(), signer, aid, gctx.ProfileID, compute.NewAuthzTokenSource))
}

// remove removes every requested schedule, reporting those that do not exist. failures are collected so a single
// bad id does not stop the others.
func (t ScheduleRm) remove(ctx context.Context, c *http.Client) (err error) {
	for _, id := range t.IDs {
		if rerr := schedules.Remove(ctx, c, id); httpx.IsStatusError(rerr, http.StatusNotFound) != nil {
			log.Println("schedule not found", id)
			continue
		} else if rerr != nil {
			err = errorsx.Compact(err, errorsx.Wrapf(rerr, "unable to remove schedule: %s", id))
			continue
		}

		log.Println("removed", id)
	}

	return err
}
