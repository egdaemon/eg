// Package egdebuild for building debian packages. allowing developers to create debian packages
// and upload them using common debian tools. currently only supported for local runs due to gpg requirements.
// useful links:
// - https://www.debian.org/doc/debian-policy/ch-controlfields.html
package egdebuild

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egdaemon/eg/backoff"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/fsx"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egenv"
	"github.com/egdaemon/eg/runtime/wasi/egunsafe"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/egdaemon/eg/runtime/x/wasi/egfs"
)

const (
	ContainerName        = "egdebuild"
	UbuntuLatestCodename = "resolute"
)

//go:embed .debian
var debskel embed.FS

type Maintainer struct {
	Name  string
	Email string
}

type ChangeLog struct {
	When time.Time
}

type Dependency struct {
	Build      []string
	Runtime    []string
	Recommends []string
	Suggests   []string
}

type Config struct {
	Maintainer
	ChangeLog
	Dependency
	Description    string                            // package description
	Architecture   string                            // architecture for the debian package, defaults to any.
	SignatureKeyID string                            // GPG key ID to use for signing the package.
	Name           string                            // name of the package to build. correlates to the DEB_PACKAGE_NAME environment variable.
	Version        string                            // version of the package to build. correlates to DEB_VERSION environment variable.
	Distro         string                            // distribution to build the package for. correlates to DEB_DISTRO environment variable.
	SourceDir      string                            // absolute path to the source files to use for building the package.
	Debian         fs.FS                             // debian package files to use for building the package. generally only the rules file needs to be provided. the 'debian' directory is cloned from the fs.FS
	Environ        []string                          // additional environment variables to pass to the build process.
	lintian        string                            // lintian flag
	timeout        time.Duration                     // command timeout
	runtimeadj     func(shell.Command) shell.Command // internal allows adjusting the runtime dynamicly
	buildCommand   func(*Config, shell.Command) shell.Command
}

type option func(*Config)

func (option) Timeout(d time.Duration) option {
	return func(c *Config) {
		c.timeout = d
	}
}

// set the version for the package. if the version string contains :autopatch: then an automatic patch version will be substituted.
// which is useful for uploading to launchpad and other services.
func (option) Version(version string) option {
	return func(c *Config) {
		c.Version = version
	}
}

func (option) Debian(debian fs.FS) option {
	return func(c *Config) {
		c.Debian = debian
	}
}

func (option) ChangeLogDate(ts time.Time) option {
	return func(c *Config) {
		c.ChangeLog.When = ts
	}
}

func (option) Maintainer(name, email string) option {
	return func(c *Config) {
		c.Maintainer.Name = name
		c.Maintainer.Email = email
	}
}

func (option) SigningKeyID(s string) option {
	return func(c *Config) {
		c.SignatureKeyID = s
	}
}

func (option) Distro(s string) option {
	return func(c *Config) {
		c.Distro = s
	}
}

// architecture of the debian package, all for packages whose files are the same on every architecture.
func (option) Architecture(arch string) option {
	return func(c *Config) {
		c.Architecture = arch
	}
}

func (option) DependsBuild(deps ...string) option {
	return func(c *Config) {
		c.Dependency.Build = deps
	}
}

func (option) Depends(deps ...string) option {
	return func(c *Config) {
		c.Dependency.Runtime = deps
	}
}

// packages that are installed by default but are not required for the package to function.
func (option) Recommends(deps ...string) option {
	return func(c *Config) {
		c.Dependency.Recommends = deps
	}
}

// packages that enhance the package but are never installed automatically, apt only lists them.
func (option) Suggests(deps ...string) option {
	return func(c *Config) {
		c.Dependency.Suggests = deps
	}
}

func (option) Description(short, long string) option {
	return func(c *Config) {
		c.Description = fmt.Sprintf("%s\n %s", short, long)
	}
}

func (option) BuildCommand(d func(c1 *Config, c2 shell.Command) shell.Command) option {
	return func(c *Config) {
		c.buildCommand = d
	}
}

func (option) BuildBinary(d time.Duration) option {
	return func(c *Config) {
		c.buildCommand = func(cfg *Config, runtime shell.Command) shell.Command {
			return runtime.Newf("debuild %s-b -k%s", cfg.lintian, cfg.SignatureKeyID).Timeout(d)
		}
	}
}

func (option) Envvar(k, v string) option {
	return func(c *Config) {
		c.Environ = append(c.Environ, fmt.Sprintf("%s=%s", k, v))
	}
}

func (option) Environ(envvars ...string) option {
	return func(c *Config) {
		c.Environ = append(c.Environ, envvars...)
	}
}

func (option) NoLint() option {
	return func(c *Config) {
		c.lintian = "--no-lintian "
	}
}

func (option) Runtime(opt func(shell.Command) shell.Command) option {
	return func(c *Config) {
		c.runtimeadj = opt
	}
}

var Option = option(nil)

func From(c Config, opts ...option) Config {
	return langx.Clone(c, opts...)
}

func New(pkg string, distro string, src string, opts ...option) (c Config) {
	return From(Config{
		Name:         pkg,
		Distro:       distro,
		SourceDir:    src,
		Architecture: "any",
		Description:  "package built by egdebuild\n A package should provide its own description",
		buildCommand: func(cfg *Config, runtime shell.Command) shell.Command {
			return runtime.Newf("debuild %s-S -k%s", cfg.lintian, cfg.SignatureKeyID)
		},
		timeout:    5 * time.Minute,
		runtimeadj: func(c shell.Command) shell.Command { return c },
	},
		// temporary until gpg fixes upstream bugs.
		// this allows the runner to access the .gnupg directory we mount via compute local
		Option.Runtime(func(c shell.Command) shell.Command {
			return c.MaybePrivileged(true)
		}),
		langx.Compose(opts...),
	)
}

// Basic container for building debian packages. the archive must provide the container file
// to use. if you provide nil archive a default container will be provided but likely wont have dependencies needed.
func Prepare(c eg.C8S, archive fs.FS) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		const relpath = "Containerfile"
		if archive == nil {
			var (
				err error
			)

			if archive, err = fs.Sub(debskel, ".debian"); err != nil {
				return err
			}
		}

		// the container proxy builds the file from its own container, which does not share the module's temp directory,
		// the workload directory is what both see. the directory is the build context,
		// isolated so every instance gets its own clean one.
		dir := egenv.DirectoryWorkload(egunsafe.PatternIsolate(4, ".eg.egdebuild.%x"))
		if err := egfs.CloneFS(ctx, dir, relpath, archive); err != nil {
			return err
		}

		return eg.Build(c.BuildFromFile(filepath.Join(dir, relpath)))(ctx, o)
	}
}

// container for this package.
func Runner() eg.C8S {
	return eg.Container(ContainerName)
}

// Shell environment runtime from a config.
func Runtime(cfg Config, opts ...option) shell.Command {
	cfg = From(cfg, opts...)
	return cfg.runtimeadj(
		shell.Runtime().
			Timeout(cfg.timeout).
			Environ("DEB_PACKAGE_NAME", cfg.Name).
			Environ("DEB_VERSION", applyversionsubstitutions(cfg)).
			Environ("DEB_DISTRO", cfg.Distro).
			Environ("DEB_ARCHITECTURE", cfg.Architecture).
			Environ("DEB_DESCRIPTION", cfg.Description).
			Environ("DEB_CHANGELOG_DATE", cfg.ChangeLog.When.Format(time.RFC1123Z)).
			Environ("DEB_MAINTAINER_EMAIL", cfg.Maintainer.Email).
			Environ("DEB_MAINTAINER_FULLNAME", cfg.Maintainer.Name).
			Environ("DEB_DEPENDS_BUILD", strings.Join(append(cfg.Dependency.Build, "dh-make", "debhelper (>= 10)", "software-properties-common"), ", ")).
			Environ("DEB_DEPENDS_RUNTIME", strings.Join(append(cfg.Dependency.Runtime, "${misc:Depends}", "${shlibs:Depends}"), ", ")).
			Environ("DEB_RECOMMENDS", strings.Join(cfg.Dependency.Recommends, ", ")).
			Environ("DEB_SUGGESTS", strings.Join(cfg.Dependency.Suggests, ", ")).
			EnvironFrom(cfg.Environ...),
	)
}

// builddir is the directory build artifacts are written to. it lives in the workload directory instead of the
// temporary directory because the source tree is copied for every build and the temporary directory is too small for large projects.
func builddir(name string) string {
	return egenv.DirectoryWorkload(fmt.Sprintf("deb.%s", name))
}

// Build creates a debian package from debian skeleton folder containing.
// requires a working
func Build(cfg Config, opts ...option) eg.OpFn {
	cfg = From(cfg, opts...)
	return func(ctx context.Context, _ eg.Op) error {
		root := builddir(cfg.Name)
		if err := fsx.MkDirs(0755, root); err != nil {
			return err
		}

		// isolate each build, they run in parallel and share the root.
		bdir := egenv.DirectoryWorkload(fmt.Sprintf("deb.%s", cfg.Name), egunsafe.PatternIsolate(4, "%x"))

		if err := fsx.MkDirs(0755, filepath.Join(bdir, "bin"), filepath.Join(bdir, "src"), filepath.Join(bdir, "debian"), filepath.Join(bdir, "linux")); err != nil {
			return err
		}

		if err := egfs.CloneFS(ctx, filepath.Join(bdir, "debian"), filepath.Join(".debian", "debian"), debskel); err != nil {
			return errorsx.Wrap(err, "unable to read default debian templates from package, this is an upstream bug. file an issue")
		}

		if cfg.Debian != nil {
			if err := egfs.CloneFS(ctx, filepath.Join(bdir, "debian"), "debian", cfg.Debian); err != nil {
				return err
			}
		}

		runtime := Runtime(cfg).Directory(bdir)

		return shell.Run(
			ctx,
			// need to run permission adjustments as privileged since the files were created as the root user.
			runtime.Newf("chown -R egd:egd %s", root).Privileged(),
			runtime.Newf("rsync --recursive --perms --links %s/ src/", cfg.SourceDir),
			runtime.New("cat debian/control | envsubst | tee debian/control.new && mv debian/control.new debian/control"),
			runtime.New("cat debian/changelog | envsubst | tee debian/changelog.new && mv debian/changelog.new debian/changelog"),
			runtime.New("cat debian/rules | envsubst | tee debian/rules.new && mv debian/rules.new debian/rules"),
			cfg.buildCommand(&cfg, runtime),
		)
	}
}

// uploads the generated deb packages using a dput configuration.
func UploadDPut(gcfg Config, dput fs.FS, opts ...option) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		if err := egfs.CloneFS(ctx, egenv.DirectoryTemp(), "dput.config", dput); err != nil {
			return err
		}
		bdir := builddir(gcfg.Name)
		cfg := From(gcfg, opts...)
		runtime := Runtime(cfg)
		return shell.Run(
			ctx,
			// need to run permission adjustments as privileged since the files were created as the root user.
			runtime.Newf("chown -R egd:egd %s", egenv.DirectoryTemp("dput.config")).Privileged(),
			runtime.Newf(
				"ls %s/*_source.changes | xargs -I {} dput -f -c %s %s {}",
				bdir,
				egenv.DirectoryTemp("dput.config"),
				cfg.Name,
			),
		)
	}
}

// Copy the binary packages (<name>_*.deb) produced by Build into the directory dst, creating it if necessary.
// useful for handing the packages to later steps outside of the build container, e.g.) uploading to a github release.
func Copy(gcfg Config, dst string, opts ...option) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		cfg := From(gcfg, opts...)
		src := builddir(gcfg.Name)
		runtime := shell.Runtime()
		return shell.Run(
			ctx,
			runtime.Newf("rsync -av --include '%s_*.deb' --exclude '*' --mkpath %s/ %s/", cfg.Name, src, dst),
		)
	}
}

func applyversionsubstitutions(cfg Config) string {
	return strings.ReplaceAll(cfg.Version, ":autopatch:", strconv.FormatInt(cfg.ChangeLog.When.Add(dynamicduration(10*time.Second, cfg.Distro)).UnixMilli(), 10))
}

// generate a *consistent* duration based on the input i within the
// provided window. this isn't the best location for these functions.
// but the lack of a better location.
func dynamicduration(window time.Duration, i string) time.Duration {
	if window == 0 {
		return 0
	}

	return time.Duration(backoff.DynamicHashWindow(i, uint64(window)))
}
