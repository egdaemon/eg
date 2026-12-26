package runners

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/egvm"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/iox"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/internal/md5x"
	"github.com/egdaemon/eg/internal/slicesx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/interp/execproxy"
	"github.com/egdaemon/eg/interp/machines"
	"github.com/egdaemon/eg/transpile"
	"github.com/egdaemon/eg/workspaces"
	"github.com/moby/sys/user"
	"github.com/opencontainers/go-digest"
)

// Machine runs a workload's modules in a machine booted from an egiso, with the workspace's
// directories mounted where a container mounts them as volumes. Its modules run modules of their own
// in machines it boots within it, as NewMachines boots them.
type Machine struct {
	ws        workspaces.Context
	archive   *egiso.Archive
	upper     *os.Root
	vm        *egvm.VM
	environ   []string
	moduleenv []string
	args      []string
	dir       string
}

// MachineOption changes the machine NewMachine boots, as an AgentOption changes a container.
type MachineOption func(*machineconfig)

type machineconfig struct {
	vm       []egvm.Option
	overlays []attachment
	sockets  []attachment
	environ  []string
	args     []string
}

// attachment is a host directory or socket, host, the machine sees at path.
type attachment struct {
	host string
	path string
}

// MachineOptionVM boots the machine with the options.
func MachineOptionVM(options ...egvm.Option) MachineOption {
	return func(c *machineconfig) {
		c.vm = append(c.vm, options...)
	}
}

// MachineOptionOverlay mounts the host directory dir at path in the machine, with the changes the
// machine makes within it discarded, as AgentMountOverlay does.
func MachineOptionOverlay(dir string, path string) MachineOption {
	return func(c *machineconfig) {
		c.overlays = append(c.overlays, attachment{host: dir, path: path})
	}
}

// MachineOptionSocket makes the host's unix socket host reachable in the machine at path, which must be
// within an overlay: the root can not hold a socket.
func MachineOptionSocket(host string, path string) MachineOption {
	return func(c *machineconfig) {
		c.sockets = append(c.sockets, attachment{host: host, path: path})
	}
}

// MachineOptionEnviron adds environ to the environment the machine runs its module with.
func MachineOptionEnviron(environ ...string) MachineOption {
	return func(c *machineconfig) {
		c.environ = append(c.environ, environ...)
	}
}

// MachineOptionArgs gives the machine's module args, its os.Args[1:].
func MachineOptionArgs(args ...string) MachineOption {
	return func(c *machineconfig) {
		c.args = append(c.args, args...)
	}
}

// MachineOptionEGBin mounts the host's eg at egbin in the machine, as AgentOptionEGBin mounts it in a
// container. Only a machine of the host's own OS can run it.
func MachineOptionEGBin(egbin string) MachineOption {
	return MachineOptionVM(egvm.OptionMountReadOnly(egbin, eg.DefaultMountRoot(eg.RuntimeDirectory, eg.BinaryBin)))
}

// MachineOptionNoop changes nothing.
func MachineOptionNoop(*machineconfig) {}

// NewMachine boots a machine from the egiso uri names, as egiso.OpenURI opens it, under a writable
// upper kept in the user's cache until it closes, and returns once its systemd finished booting.
func NewMachine(ctx context.Context, c *http.Client, ws workspaces.Context, uri string, console io.Writer, options ...MachineOption) (_ *Machine, err error) {
	var (
		t        = &Machine{ws: ws}
		config   = langx.Clone(machineconfig{}, append([]MachineOption{MachineOptionPodmanWorkload()}, options...)...)
		cache    = userx.DefaultCacheDirectory("egvm")
		upperdir string
		copied   string
		root     *egiso.SysFS
		users    []egiso.Account
		groups   []egiso.Account
	)
	defer func() {
		if err != nil {
			errorsx.Log(t.Close())
		}
	}()

	if t.archive, err = egiso.OpenURI(ctx, c, uri); err != nil {
		return nil, err
	}

	// the workspace's root in a machine is the repository, so the machine's files go in the cache of
	// whoever boots it, as compute local keeps a machine's container storage.
	if err = os.MkdirAll(cache, 0700); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machines' cache")
	}
	if t.dir, err = os.MkdirTemp(cache, "machine.*"); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's directory")
	}
	upperdir = filepath.Join(t.dir, "upper")
	if err = os.Mkdir(upperdir, 0700); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's upper")
	}

	if t.upper, err = os.OpenRoot(upperdir); err != nil {
		return nil, errorsx.Wrap(err, "unable to open the machine's upper")
	}

	// the machine has the image's own accounts, so the image's files keep their owners. The host user
	// owns what it writes in the workspace's directories, except the runtime directory, whose sockets
	// the machine binds for the host to dial.
	if root, users, groups, err = egiso.NewRoot(t.archive, t.upper); err != nil {
		return nil, err
	}

	if t.environ, err = environ(t.archive); err != nil {
		return nil, err
	}

	// the machine's tmpfiles empty /eg.mnt of all but its mounts, so an overlay is a copy mounted in
	// its place.
	for _, o := range config.overlays {
		if copied, err = os.MkdirTemp(t.dir, "overlay.*"); err != nil {
			return nil, errorsx.Wrapf(err, "unable to create the overlay of %s", o.host)
		}
		if err = fsx.CloneTree(ctx, copied, filepath.Base(o.host), os.DirFS(filepath.Dir(o.host))); err != nil {
			return nil, errorsx.Wrapf(err, "unable to copy %s", o.host)
		}
		config.vm = append(config.vm, egvm.OptionMountReadWrite(copied, o.path))
	}

	// the machine boots machines of its own from its egiso, a path it finds where the host does.
	if location, _, _ := strings.Cut(uri, "#"); !strings.HasPrefix(location, "https://") {
		config.vm = append(config.vm, egvm.OptionMountReadOnly(filepath.Dir(location), filepath.Dir(location)))
	}
	t.moduleenv = append(config.environ, envx.Format(eg.EnvComputeEgiso, uri))
	t.args = config.args

	if t.vm, err = egvm.Boot(egvm.New(root, append([]egvm.Option{
		egvm.OptionEgiso(uri),
		egvm.OptionClient(c),
		egvm.OptionAccounts(users, groups),
		egvm.OptionMountOwned(ws.CacheDir, eg.DefaultMountRoot(eg.CacheDirectory)),
		egvm.OptionMountReadWrite(ws.RuntimeDir, eg.DefaultMountRoot(eg.RuntimeDirectory)),
		egvm.OptionMountOwned(ws.WorkingDir, eg.DefaultMountRoot(eg.WorkingDirectory)),
		egvm.OptionMountOwned(ws.WorkspaceDir, eg.DefaultMountRoot(eg.WorkspaceDirectory)),
	}, config.vm...)...), console); err != nil {
		return nil, err
	}

	if err = t.vm.Exec(ctx, &execproxy.ExecRequest{Cmd: "systemctl", Arguments: []string{"is-system-running", "--wait"}, Dir: "/"}); err != nil {
		return nil, errorsx.Wrap(err, "the machine did not finish booting")
	}

	for _, s := range config.sockets {
		if err = t.vm.Forward(ctx, s.host, s.path); err != nil {
			return nil, errorsx.Wrapf(err, "unable to forward %s", s.host)
		}
	}

	return t, nil
}

// environ is the environment a container of root starts its processes with: the image's, which
// root keeps as its /etc/environment, and root's home.
func environ(root fs.FS) (_ []string, err error) {
	var (
		image  []byte
		passwd []byte
		users  []user.User
		b      = envx.Build()
	)

	if image, err = fs.ReadFile(root, "etc/environment"); err != nil && fsx.ErrIsNotExist(err) == nil {
		return nil, errorsx.Wrap(err, "unable to read the root's environment")
	}

	if passwd, err = fs.ReadFile(root, "etc/passwd"); err != nil {
		return nil, errorsx.Wrap(err, "unable to read the root's accounts")
	}

	if users, err = user.ParsePasswdFilter(bytes.NewReader(passwd), func(u user.User) bool { return u.Uid == 0 }); err != nil {
		return nil, errorsx.Wrap(err, "unable to parse the root's accounts")
	}

	b = b.FromReader(bytes.NewReader(image)).Var("container", "egiso") // podman's containers set it to podman, the egiso sets its own.
	for _, u := range users {
		b = b.Var("HOME", u.Home)
	}

	return b.Environ()
}

// modulearguments are the arguments of the eg that runs the module, the arguments of the module follow a --, which ends the flags of the command.
func modulearguments(verbosity, moduledir, path string, args []string) []string {
	cmd := slicesx.Filter(stringsx.Present, verbosity, "module", "--directory", eg.DefaultWorkingDirectory(), "--moduledir", moduledir, path)
	if len(args) == 0 {
		return cmd
	}

	return append(append(cmd, "--"), args...)
}

// Do runs the module in the machine, as c8sproxy.PodmanModule runs it in a container.
func (t *Machine) Do(ctx context.Context, m transpile.Compiled) (err error) {
	if err = iox.Copy(m.Path, filepath.Join(t.ws.RuntimeDir, eg.ModuleBin)); err != nil {
		return errorsx.Wrap(err, "unable to place the module")
	}
	return t.module(ctx, eg.ModuleMount())
}

// module runs the module at path within the machine with the environment of a container of the
// root, the workspace's environment file, the machine's own and the stdio of eg.
func (t *Machine) module(ctx context.Context, path string) (err error) {
	var (
		env       []string
		verbosity string
	)

	if x := envx.Int(0, eg.EnvComputeLoggingVerbosity); x > 0 {
		verbosity = fmt.Sprintf("-%s", strings.Repeat("v", x))
	}

	if env, err = envx.Build().FromEnviron(t.environ...).FromPath(filepath.Join(t.ws.RuntimeDir, eg.EnvironFile)).FromEnviron(t.moduleenv...).Environ(); err != nil {
		return errorsx.Wrap(err, "unable to generate environment")
	}

	// TODO REVISIT using t.ws.RuntimeDir as moduledir, as containers do.
	return t.vm.Exec(ctx, &execproxy.ExecRequest{
		Cmd:         envx.String("eg", eg.EnvComputeBin),
		Arguments:   modulearguments(verbosity, t.ws.RuntimeDir, path, t.args),
		Dir:         "/",
		Environment: env,
	}, egvm.ExecOptionStdin(os.Stdin), egvm.ExecOptionStdout(log.Writer()), egvm.ExecOptionStderr(log.Writer()))
}

// MachineRootEgiso builds the egiso of the root container src, in the context dir, as RootEgiso does, within a
// machine booted from the egiso at uri, for a host that can not run buildah. The machine keeps its container
// storage in a volume in the host directory storage, and with it the egiso of the latest image, which RootEgiso
// reuses while the image is unchanged and removes from the storage once it is not. The egiso is written to the
// workspace's runtime directory, which the machine shares.
func MachineRootEgiso(ctx context.Context, c *http.Client, ws workspaces.Context, uri string, storage string, dir string, src string, options ...MachineOption) (_ string, err error) {
	var (
		m        *Machine
		built    *os.File
		st       os.FileInfo
		toc      digest.Digest
		mounted  = eg.DefaultMountRoot("egiso.context")
		location = filepath.Join(ws.RuntimeDir, "root.egiso")
	)

	if err = eg.PrepareRootContainer(filepath.Join(ws.RuntimeDir, "Containerfile"), src); err != nil {
		return "", errorsx.Wrapf(err, "preparing root container failed: %s", src)
	}

	if m, err = NewMachine(ctx, c, ws, uri, log.Writer(), append(slices.Clone(options), MachineOptionVM(
		egvm.OptionMountReadOnly(dir, mounted),
		egvm.OptionMountVolume(storage, "/var/lib/containers"),
	))...); err != nil {
		return "", err
	}
	defer func() { err = errorsx.Compact(err, m.Close()) }()

	if err = m.vm.Exec(ctx, &execproxy.ExecRequest{
		Cmd:         "eg",
		Arguments:   []string{"egiso", "build", "--containerfile", eg.DefaultRuntimeDirectory("Containerfile"), "--directory", mounted, eg.DefaultRuntimeDirectory("root.egiso")},
		Dir:         "/",
		Environment: slices.Concat(m.environ, m.moduleenv, []string{envx.Format(userx.EnvCacheDirectory, "/var/lib/containers/eg")}),
	}, egvm.ExecOptionStdout(log.Writer()), egvm.ExecOptionStderr(log.Writer())); err != nil {
		return "", errorsx.Wrapf(err, "unable to build the egiso of %s", src)
	}

	if built, err = os.Open(location); err != nil {
		return "", errorsx.Wrap(err, "unable to open the built egiso")
	}
	defer built.Close()

	if st, err = built.Stat(); err != nil {
		return "", errorsx.Wrap(err, "unable to stat the built egiso")
	}

	if toc, err = egiso.Digest(io.NewSectionReader(built, 0, st.Size())); err != nil {
		return "", errorsx.Wrap(err, "unable to digest the built egiso")
	}

	return location + "#" + toc.String(), nil
}

// NewMachines builds images and boots a machine for each module asked to run in one, as egvm.New asks: from
// an egiso of the image the request names, built with Build, else the egiso the request names, a uri carrying
// its pin as its fragment, else the egiso of the machine running the module, eg.EnvComputeEgiso. Its module is
// the module's path in the runtime directory, and its options the environment the module runs with. Each
// machine shares the workspace's directories.
func NewMachines(c *http.Client, ws workspaces.Context, console io.Writer, options ...MachineOption) machines.MachinesServer {
	return machineserver{c: c, ws: ws, console: console, options: options}
}

type machineserver struct {
	machines.UnimplementedMachinesServer
	c       *http.Client
	ws      workspaces.Context
	console io.Writer
	options []MachineOption
}

// Build implements machines.MachinesServer. It builds the image name from the Containerfile definition with
// buildah, as the container proxy builds a container: definition is relative to the working directory, and is
// built in directory, else its own, within a workload's network, see PodmanWorkloadBuildOptions.
func (t machineserver) Build(ctx context.Context, req *machines.BuildRequest) (_ *machines.BuildResponse, err error) {
	var (
		definition = req.Definition
	)

	if !filepath.IsAbs(definition) {
		definition = filepath.Join(t.ws.WorkingDir, definition)
	}

	if _, err = BuildImage(ctx, stringsx.First(req.Directory, filepath.Dir(definition)), definition, slices.Concat([]string{"-t", req.Name}, req.Options, PodmanWorkloadBuildOptions())...); err != nil {
		return nil, err
	}
	return &machines.BuildResponse{}, nil
}

// Module implements machines.MachinesServer.
func (t machineserver) Module(ctx context.Context, req *machines.ModuleRequest) (_ *machines.ModuleResponse, err error) {
	var (
		m   *Machine
		uri = stringsx.First(req.Egiso, envx.String("", eg.EnvComputeEgiso))
	)

	if stringsx.Present(req.Image) {
		// ImageEgiso keeps only the latest egiso in its cache, so each image has its own.
		if uri, err = ImageEgiso(ctx, filepath.Join(t.ws.CacheDir, ".eg", "egiso", md5x.String(req.Image)), req.Image); err != nil {
			return nil, err
		}
	}

	if stringsx.Blank(uri) {
		return nil, errorsx.String("only a module running in a machine can boot one from its egiso")
	}

	if m, err = NewMachine(ctx, t.c, t.ws, uri, t.console, append(slices.Clone(t.options), MachineOptionEnviron(req.Options...))...); err != nil {
		return nil, err
	}
	defer func() { err = errorsx.Compact(err, m.Close()) }()

	if err = m.module(ctx, eg.DefaultMountRoot(eg.RuntimeDirectory, req.Module)); err != nil {
		return nil, err
	}
	return &machines.ModuleResponse{}, nil
}

// Close shuts the machine down, removes its upper and releases its egiso.
func (t *Machine) Close() error {
	var errs []error
	if t.vm != nil {
		errs = append(errs, t.vm.Close())
	}
	if t.upper != nil {
		errs = append(errs, t.upper.Close())
	}
	if t.dir != "" {
		errs = append(errs, fsx.RemoveAll(t.dir))
	}
	if t.archive != nil {
		errs = append(errs, t.archive.Close())
	}
	return errorsx.Compact(errs...)
}
