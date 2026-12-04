package eggithub

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	_eg "github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/eggit"
	"github.com/egdaemon/eg/runtime/wasi/egunsafe/ffigit"
	"github.com/egdaemon/eg/runtime/wasi/shell"
)

// provides the version pattern based on a github commit.
// provides sequentially incrementing versions based on the commit dates.
// assuming you're generating commits on merge this will always move forward.
func PatternVersion() string {
	c := eggit.EnvCommit()
	return c.StringReplace("r{git.commit.year}.{git.commit.month}.{git.commit.day}{git.commit.unix}")
}

// replaces the substitution values within the pattern, resulting in the final resulting archive file's name.
func archiveName(pattern string) string {
	return eggit.EnvCommit().StringReplace(pattern)
}

// generate the github download url
func DownloadURL(pattern string) string {
	version := PatternVersion()
	archive := archiveName(pattern)
	canon := eggit.EnvCanonicalURI()                                                                      // git@github.com:egdaemon/eg.git
	canon = strings.TrimSuffix(canon, ".git") + fmt.Sprintf("/releases/download/%s/%s", version, archive) // git@github.com:egdaemon/eg/releases/download/%release%/%archive%
	canon = strings.ReplaceAll(canon, ":", "/")                                                           // git@github.com/egdaemon/eg/releases/download/%release%/%archive%
	canon = strings.ReplaceAll(canon, "git@", "https://")                                                 // https://github.com:egdaemon/eg/releases/download/%release%/%archive%

	return canon
}

// Env returns the environment entries (KEY=VALUE) needed for gh to authenticate, currently GH_TOKEN
// sourced from the GitHub token eg provides. pass them to a shell command's EnvironFrom:
//
//	gh := shell.Env().EnvironFrom(eggithub.Env()...)
//	shell.Run(ctx, gh.New("gh workflow run release.yml --ref main").Attempts(3))
//
// for local environments `eg compute local` auto-detects a GitHub token via `gh auth token` when the
// repository's remote is github.com and the gh cli is installed. override it explicitly with
// e.g.) eg compute local -e GH_TOKEN=<token>, needed for environments without gh.
func Env() []string {
	return errorsx.Must(envx.Build().Var(_eg.EnvGithubToken, ffigit.Bearer()).Environ())
}

// Draft creates (or reuses) a draft release for PatternVersion and uploads
// the given patterns to it. Does not verify or publish the release — pair
// with Promote to publish once all expected assets have been uploaded.
// for local environments `eg compute local` auto-detects a GitHub token via `gh auth token` when the
// repository's remote is github.com and the gh cli is installed. override it explicitly with
// e.g.) eg compute local -e GH_TOKEN=<token>, needed for environments without gh.
func Draft(patterns ...string) eg.OpFn {
	return New().Draft(patterns...)
}

type release struct {
	title    string
	notes    string
	attempts int16
}

type option = func(*release)
type options []option

func New() options {
	return options(nil)
}

// override the release title, defaults to PatternVersion().
func (t options) Title(s string) options {
	return append(t, func(o *release) {
		o.title = s
	})
}

// override the release notes, defaults to github's generated notes.
func (t options) Notes(s string) options {
	return append(t, func(o *release) {
		o.notes = s
	})
}

// override the number of attempts for creating the release and uploading assets, defaults to 3.
func (t options) Attempts(n int16) options {
	return append(t, func(o *release) {
		o.attempts = n
	})
}

// create returns the base command with the environment the gh commands require, including the
// title and notes so gh never prompts when a tty is available.
func (t options) create(v string) shell.Command {
	c := langx.Clone(release{
		title:    v,
		attempts: 3,
	}, t...)

	return shell.Runtime().
		Attempts(c.attempts).
		Environ(_eg.EnvGithubToken, ffigit.Bearer()).
		Environ("EGGITHUB_RELEASE_NOTES", c.notes).
		Environ("EGGITHUB_RELEASE_TITLE", c.title).
		Timeout(egenv.TTL())
}

// Draft creates (or reuses) the draft release and uploads the patterns to it.
// without patterns it only ensures the draft release exists.
func (t options) Draft(patterns ...string) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		version := PatternVersion()
		runtime := t.create(version)

		// a missing release (404) is the expected case here, so don't retry the lookup.
		if shell.Run(ctx, runtime.Attempts(1).Newf("gh release view %s", version)) != nil {
			return shell.Run(
				ctx,
				runtime.Newf(
					`gh release create --draft --target %s --title "$EGGITHUB_RELEASE_TITLE" ${EGGITHUB_RELEASE_NOTES:+--notes "$EGGITHUB_RELEASE_NOTES"} $([ -z "$EGGITHUB_RELEASE_NOTES" ] && echo --generate-notes) %s %s`,
					eggit.EnvCommit().Hash.String(), version, strings.Join(patterns, " "),
				),
			)
		}

		if len(patterns) == 0 {
			return nil
		}

		return UploadRuntime(runtime, version, patterns...)(ctx, o)
	}
}

// Commit drafts the release with the configured title and notes, then promotes it.
func (t options) Commit(patterns ...string) eg.OpFn {
	return eg.Sequential(
		t.Draft(patterns...),
		Promote(),
	)
}

// assetMatch reports whether pattern (a glob against an asset's basename, e.g.
// "eg_*_amd64.deb") matches any non-blank line within assets, a
// newline-separated listing of a release's asset names.
func assetMatch(assets, pattern string) bool {
	for line := range strings.SplitSeq(assets, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if ok, _ := filepath.Match(pattern, line); ok {
			return true
		}
	}

	return false
}

// verifyAssets checks that every pattern has a corresponding entry in assets,
// a newline-separated listing of a release's asset names. When a pattern
// includes a directory component it is first resolved against the local
// filesystem so the error can name the specific missing file; a directory-less
// pattern (e.g. "eg_*_amd64.deb") is matched directly against the asset names.
// Returns an error naming the version and the first pattern or file found
// missing.
func verifyAssets(version, assets string, patterns ...string) error {
	for _, p := range patterns {
		if filepath.Dir(p) == "." {
			if !assetMatch(assets, p) {
				return fmt.Errorf("release %s missing asset matching pattern: %s\n%s", version, p, assets)
			}

			continue
		}

		matches, err := filepath.Glob(p)
		if err != nil {
			return err
		}

		if len(matches) == 0 {
			return fmt.Errorf("release %s missing asset matching pattern: %s", version, p)
		}

		for _, m := range matches {
			if !assetMatch(assets, filepath.Base(m)) {
				return fmt.Errorf("release %s missing asset: %s\n%s", version, filepath.Base(m), assets)
			}
		}
	}

	return nil
}

// Promote a draft release to a full release, this is very experimental.
// uses PatternVersion to determine which draft release to promote, and verifies
// that every pattern is already present in the release's asset listing before
// publishing it.
// for local environments `eg compute local` auto-detects a GitHub token via `gh auth token` when the
// repository's remote is github.com and the gh cli is installed. override it explicitly with
// e.g.) eg compute local -e GH_TOKEN=<token>, needed for environments without gh.
func Promote(patterns ...string) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		var (
			path    = egenv.DirectoryTemp("eg.github.release.assets")
			version = PatternVersion()
		)

		runtime := shell.Runtime().Environ(
			_eg.EnvGithubToken, ffigit.Bearer(),
		)

		if len(patterns) > 0 {
			err := shell.Run(
				ctx,
				runtime.Newf(`gh release view %s --json assets --jq ".assets[].name" > %s`, version, path),
			)
			if err != nil {
				return err
			}

			lines, err := fsx.String(path)
			if err != nil {
				return err
			}

			if err := verifyAssets(version, lines, patterns...); err != nil {
				debugx.Fn(func() {
					log.Println(err)
				})
				return err
			}
		}

		return shell.Run(
			ctx,
			runtime.Newf("gh release edit %s --draft=false", version),
		)
	}
}

// Commit a release to github (draft then promote), this is very experimental.
// for local environments `eg compute local` auto-detects a GitHub token via `gh auth token` when the
// repository's remote is github.com and the gh cli is installed. override it explicitly with
// e.g.) eg compute local -e GH_TOKEN=<token>, needed for environments without gh.
func Commit(patterns ...string) eg.OpFn {
	return New().Commit(patterns...)
}

// Upload an asset to a github release, this is very experimental. uploads into
// whatever release currently exists for the given version (typically a draft
// created by Draft), and does not publish it.
// for local environments `eg compute local` auto-detects a GitHub token via `gh auth token` when the
// repository's remote is github.com and the gh cli is installed. override it explicitly with
// e.g.) eg compute local -e GH_TOKEN=<token>, needed for environments without gh.
// Usage:
//
//	eggithub.Upload(eggithub.PatternVersion(), "foo.txt", "bar.txt")
func Upload(release string, patterns ...string) eg.OpFn {
	return UploadRuntime(shell.Runtime().Attempts(3).Timeout(time.Duration(len(patterns))*shell.DefaultTimeout), release, patterns...)
}

func UploadRuntime(rt shell.Command, release string, patterns ...string) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		runtime := rt.Environ(
			_eg.EnvGithubToken, ffigit.Bearer(),
		)

		return shell.Run(
			ctx,
			runtime.Newf("gh release upload --clobber %s %s", release, strings.Join(patterns, " ")),
		)
	}
}
