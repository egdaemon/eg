// Package workspace is responsible for interacting with the workspace file system during the build.
package workspaces

import (
	"context"
	"hash"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/davecgh/go-spew/spew"
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/astcodec"
	"github.com/egdaemon/eg/internal/buildinfo"
	"github.com/egdaemon/eg/internal/debugx"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/gitx"
	iterx "github.com/egdaemon/eg/internal/iterx"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/internal/md5x"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/eg/internal/wasix"
	"github.com/egdaemon/eg/runtime/wasi/egunsafe"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"golang.org/x/tools/go/packages"
)

func DefaultStateDirectory() string {
	return envx.String(os.TempDir(), "STATE_DIRECTORY", "XDG_STATE_HOME", "EG_STATE_DIRECTORY")
}

type ignorable interface {
	Ignore(string, fs.DirEntry) error // returns an error describing the reason the provided file should be ignored
}

type ignoredir struct {
	path   string
	reason string
}

func (t ignoredir) Ignore(path string, d fs.DirEntry) error {
	if path == t.path {
		return errorsx.String(t.reason)
	}
	return nil
}

type Context struct {
	Module         string // name of the module
	CachedID       string // unique id generated from the content of the module.
	Root           string // workspace root directory.
	WorkingDir     string // working directory for modules.
	ModuleDir      string // eg module directory; relative to the root
	CacheDir       string // cache directory. relative to the module directory.
	CacheDirWazero string // wazero compilation cache directory.
	RuntimeDir     string // eg internal directory
	WorkspaceDir   string // shared directory between modules within a single workload.
	BuildDir       string // directory for built wasm modules; relative to the cache directory.
	TransDir       string // root directory for the transpiled code; relative to the cache directory.
	GenModDir      string // root directory for generated modules; relative to the cache directory.
	Ignore         ignorable
}

func (t Context) FS() fs.FS {
	return os.DirFS(t.Root)
}

// Desc describes a discovered workload. a struct so future metadata can be
// added without breaking callers.
type Desc struct {
	Path string // relative to dir
	Dir  string // absolute path of the package's directory
	Name string // the package's name, workloads are package main
}

// Workloads scans dir for eg workloads: main-module go packages, the same
// definition the "eg.workload" shell-completion predictor uses
// (cmd/cmdplete.Workload).
func Workloads(ctx context.Context, dir string) iterx.Seq[Desc] {
	return iterx.New(func(ctx context.Context, yield func(Desc) bool) error {
		pkgc := astcodec.DefaultPkgLoad(
			astcodec.LoadDir(dir),
			astcodec.AutoFileSet,
			astcodec.DisableGowork, // dont want to do this but until I figure out the issue.
		)

		pset, err := packages.Load(pkgc, "./...")
		if err != nil {
			return err
		}

		for _, pkg := range pset {
			if !pkg.Module.Main {
				continue
			}

			m, err := filepath.Rel(dir, pkg.Dir)
			if err != nil {
				debugx.Println("unable to determine path", pkg.Name, pkg.Dir, err)
				continue
			}

			if !yield(Desc{Path: m, Dir: pkg.Dir, Name: pkg.Name}) {
				return nil
			}
		}

		return nil
	})
}

func FromEnv(ctx context.Context, root, name string) (zero Context, err error) {
	return Context{
		Module:         name,
		Root:           root,
		ModuleDir:      eg.ModuleDir,
		CacheDir:       eg.DefaultCacheDirectory(),
		CacheDirWazero: wasix.WazCacheDir(eg.DefaultCacheDirectory(), eg.DefaultModuleDirectory()),
		RuntimeDir:     eg.DefaultRuntimeDirectory(),
		WorkingDir:     eg.DefaultWorkingDirectory(),
		WorkspaceDir:   eg.DefaultWorkspaceDirectory(),
	}, nil
}

type Option func(*Context)

func OptionEnabled(o Option, b bool) Option {
	if !b {
		return OptionNoop
	}

	return o
}

func OptionNoop(ctx *Context) {}

func OptionSymlinkCache(cache string) Option {
	return func(ctx *Context) {
		symlinkDir(0770&fs.ModePerm, cache, filepath.Join(ctx.Root, eg.CacheDirectory))
	}
}

func OptionSymlinkWorking(working string) Option {
	return func(ctx *Context) {
		symlinkDir(0770&fs.ModePerm, working, filepath.Join(ctx.Root, eg.WorkingDirectory))
	}
}

// OptionWorktreeWorking checks out a linked git worktree at HEAD of repo into
// the workspace's working directory, in place of the symlink this used to be
// -- see internal/gitx.Worktree for the rationale. falls back to
// OptionSymlinkWorking when repo isn't a git repository.
func OptionWorktreeWorking(ctx context.Context, repo string) Option {
	if !gitx.IsRepository(repo) {
		return OptionSymlinkWorking(repo)
	}

	return func(wctx *Context) {
		started := time.Now()
		defer func() {
			debugx.Println("worktree working directory checkout", repo, "completed in", time.Since(started))
		}()
		errorsx.Never(gitx.Worktree(ctx, repo, filepath.Join(wctx.Root, eg.WorkingDirectory)))
	}
}

// OptionCloneWorking checks out a fully self-contained local clone at HEAD of
// repo into the workspace's working directory, along with the base branch the
// repository says it has, see gitx.DefaultBase. unlike OptionWorktreeWorking,
// the checkout carries its own independent .git directory -- see
// internal/gitx.LocalClone for why that matters when the working directory
// gets relocated into a different mount namespace (e.g. a container). falls
// back to OptionSymlinkWorking when repo isn't a git repository.
func OptionCloneWorking(ctx context.Context, repo string) Option {
	if !gitx.IsRepository(repo) {
		return OptionSymlinkWorking(repo)
	}

	return func(wctx *Context) {
		started := time.Now()
		defer func() {
			debugx.Println("cloned working directory checkout", repo, "completed in", time.Since(started))
		}()
		// the head stays what is checked out, the base is what the repository says it is.
		errorsx.Never(gitx.LocalClone(ctx, repo, filepath.Join(wctx.Root, eg.WorkingDirectory), gitx.SourceBase(repo, git.DefaultRemoteName), plumbing.HEAD.String()))
	}
}

func symlinkDir(perm fs.FileMode, oldname, newname string) {
	errorsx.Never(errorsx.Compact(
		fsx.MkDirs(perm, oldname), // ensure the directory exists before symlinking
		os.Symlink(oldname, newname),
	))
}

func OptionEnsureWorkingDirectory(ctx *Context) {
	errorsx.Never(fsx.MkDirs(0700, ctx.WorkingDir))
}

func OptionInvalidateModuleCache(ctx *Context) {
	log.Println("resetting module cache", filepath.Join(ctx.Root, ctx.BuildDir))
	errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(filepath.Join(ctx.Root, ctx.BuildDir)), "unable to reset module cache: %s", ctx.BuildDir))
	errorsx.Log(errorsx.Wrapf(fsx.RemoveAll(filepath.Join(ctx.Root, ctx.TransDir)), "unable to reset module cache: %s", ctx.TransDir))
}

func OptionCompose(opts ...Option) Option {
	return func(ctx *Context) {
		for _, opt := range opts {
			opt(ctx)
		}
	}
}

// NewLocal creates the workspace for a local run of eg using a unique root directory specific to that run.
// the roots of all runs live together in a .eg.workload directory within the repository. the persistent cache
// lives outside the repository so it does not pollute the workspace of an ide, rooted by the md5 of the absolute
// path of cwd so repositories stay separate:
//
//	{cachedir}/.eg.cache/{md5x.String(abs(cwd))}
//
// cachedir resolves paths within the cache directory, i.e. userx.DefaultCacheDirectory.
//
// a run launched by another, which provides that run's root in the environment, places its root beside it
// instead, so the path does not grow for each nesting.
func NewLocal(ctx context.Context, uid uuidx.UUID, cid hash.Hash, cachedir func(rel ...string) string, cwd string, name string, options ...Option) (zero Context, err error) {
	abscwd, err := filepath.Abs(cwd)
	if err != nil {
		return zero, errorsx.Wrapf(err, "unable to determine the absolute path of: %s", cwd)
	}

	repoid := md5x.String(abscwd)
	root := envx.String(cwd, eg.EnvComputeWorkloadDirectory)
	workloadroot := egunsafe.ModuleRuntimeDirectory(uid)
	// detect nested environments and root the workload appropriately.
	// when we detect a nested environment we use the grandparent as our base.
	if grandparent := filepath.Dir(root); filepath.Base(grandparent) == eg.WorkloadDirectory {
		workloadroot = filepath.Join(grandparent, workloadroot)
	} else { // root environment
		workloadroot = filepath.Join(cwd, eg.WorkloadDirectory, workloadroot)
	}
	cachepath := cachedir(eg.CacheDirectory, repoid)
	debugx.Println("cache directory", cachepath)

	// callers only clean up the root of a workspace they successfully received, so a failure during setup
	// (i.e. a cancelled context from ctrl-c) would leak it. the root is unique
	// to the run, its parent is shared with concurrent workloads and is never removed.
	defer func() {
		if err == nil {
			return
		}
		errorsx.Log(errorsx.Wrapf(os.RemoveAll(workloadroot), "unable to remove incomplete root directory: %s", workloadroot))
	}()

	return New(
		ctx,
		cid,
		cwd,
		workloadroot,
		name,
		OptionSymlinkCache(cachepath),
		OptionCloneWorking(ctx, cwd),
		OptionCompose(options...),
	)
}

func NewBuiltin(ctx context.Context, uid uuidx.UUID, cid hash.Hash, cwd string, name string, options ...Option) (zero Context, err error) {
	root := filepath.Join(cwd, eg.WorkloadDirectory, egunsafe.ModuleRuntimeDirectory(uid))

	// callers only clean up the root of a workspace they successfully received, so a failure during setup
	// (i.e. a cancelled context from ctrl-c) would leak it. the root is unique
	// to the run, its parent is shared with concurrent workloads and is never removed.
	defer func() {
		if err == nil {
			return
		}
		errorsx.Log(errorsx.Wrapf(os.RemoveAll(root), "unable to remove incomplete root directory: %s", root))
	}()

	return New(
		ctx,
		cid,
		root,
		root,
		name,
		options...,
	)
}

func NewQueued(ctx context.Context, cid hash.Hash, cwd string, name string, options ...Option) (zero Context, err error) {
	return New(ctx, cid, cwd, cwd, name, options...)
}

func New(ctx context.Context, cid hash.Hash, cwd string, root string, name string, options ...Option) (zero Context, err error) {
	ignore := ignoredir{path: eg.CacheDirectory, reason: "cache directory"}

	if err := os.MkdirAll(root, 0710); err != nil {
		return zero, errorsx.Wrapf(err, "unable to ensure root directory: %s", root)
	}

	if err = cacheid(ctx, cwd, eg.DefaultModuleDirectory(), cid, ignore); err != nil {
		return zero, errorsx.Wrap(err, "unable to create cache id")
	}

	_cid := uuidx.FromBytesOrNil(cid.Sum(nil)).String()

	return ensuredirs(langx.Clone(Context{
		Module:         name,
		CachedID:       _cid,
		Root:           root,
		ModuleDir:      filepath.Join(root, eg.ModuleDir),
		CacheDir:       filepath.Join(root, eg.CacheDirectory),
		CacheDirWazero: wasix.WazCacheDir(filepath.Join(root, eg.CacheDirectory, eg.DefaultModuleDirectory())),
		RuntimeDir:     filepath.Join(root, eg.RuntimeDirectory),
		WorkingDir:     filepath.Join(root, eg.WorkingDirectory),
		WorkspaceDir:   filepath.Join(root, eg.WorkspaceDirectory),
		BuildDir:       filepath.Join(eg.CacheDirectory, eg.DefaultModuleDirectory(), ".gen", _cid, "build"),
		TransDir:       filepath.Join(eg.CacheDirectory, eg.DefaultModuleDirectory(), ".gen", _cid, "trans"),
		GenModDir:      filepath.Join(eg.CacheDirectory, eg.DefaultModuleDirectory(), ".gen", _cid, "trans", ".genmod"),
		Ignore:         ignore,
	}, options...))
}

func ensuredirs(c Context) (_ Context, err error) {
	rdir, err := os.Stat(c.Root)
	if err != nil {
		return c, err
	}

	perms := rdir.Mode() & (fs.ModePerm)

	debugx.Println("------------ ensuredirs", perms, "initiated ------------")
	defer debugx.Println("------------ ensuredirs", perms, "completed ------------")
	defer func() {
		debugx.Println(spew.Sdump(c))
	}()

	// need to ensure that certain directories and files exists
	// since they're mounted into the virtualized systems.
	return c, errorsx.Wrap(fsx.MkDirs(
		perms,
		filepath.Join(c.Root, c.GenModDir),
		filepath.Join(c.Root, c.BuildDir, c.Module, eg.ModuleDir),
		c.WorkspaceDir,
		c.RuntimeDir,
	), "failed to create workspace directories")
}

func cacheid(ctx context.Context, root string, mdir string, cacheid hash.Hash, ignore ignorable) error {
	if err := os.MkdirAll(filepath.Join(root, mdir), 0700); err != nil {
		return errorsx.Wrapf(err, "unable to ensure module directory: %s", root)
	}

	if _, err := cacheid.Write([]byte(buildinfo.Safe())); err != nil {
		return errorsx.Wrapf(err, "unable include buildinfo: %s", root)
	}

	// fsx.PrintFS(os.DirFS(filepath.Join(root, mdir)))
	debugx.Println("generate cache id", root, mdir)
	return fs.WalkDir(os.DirFS(root), mdir, func(path string, d fs.DirEntry, err error) error {
		var (
			c *os.File
		)

		if err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if cause := ignore.Ignore(path, d); cause != nil {
			log.Println("skipping", path, cause)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			return nil
		}

		if c, err = os.Open(filepath.Join(root, path)); err != nil {
			return errorsx.WithStack(err)
		}
		defer c.Close()

		debugx.Println("generating cache id", filepath.Join(root, path))
		if _, err = io.Copy(cacheid, c); err != nil {
			return errorsx.Wrapf(err, "unable to digest file: %s", path)
		}

		return nil
	})
}

func PathRel(tctx Context, mdir string, current string) (path string, err error) {
	if path, err = filepath.Rel(mdir, current); err != nil {
		return "", err
	}
	return filepath.Join(tctx.TransDir, path), nil
}

func PathTranspiled(tctx Context, mdir string, current string) (path string, err error) {
	if path, err = filepath.Rel(mdir, current); err != nil {
		return "", err
	}
	return filepath.Join(tctx.TransDir, path), nil
}

func PathGenMod(tctx Context, mdir string, current string) (path string, err error) {
	if path, err = filepath.Rel(mdir, current); err != nil {
		return "", err
	}
	return filepath.Join(tctx.GenModDir, path), nil
}

func PathBuild(tctx Context, mdir string, current string) (path string, err error) {
	if path, err = filepath.Rel(mdir, current); err != nil {
		return "", err
	}
	return filepath.Join(tctx.BuildDir, path), nil
}

func ReplaceExt(path string, ext string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ext
}

func TrimRoot(path string, root string) string {
	return strings.TrimPrefix(path, root)
}
