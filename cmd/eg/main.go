package main

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/egdaemon/eg/cmd/cmddb"
	"github.com/egdaemon/eg/cmd/cmdsession"
	"log"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/egdaemon/duckproxy/duckkong"
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/cmd/cmdaccounts"
	"github.com/egdaemon/eg/cmd/cmdapt"
	"github.com/egdaemon/eg/cmd/cmdauthz"
	"github.com/egdaemon/eg/cmd/cmderrors"
	"github.com/egdaemon/eg/cmd/cmdgcp"
	"github.com/egdaemon/eg/cmd/cmdgpg"
	"github.com/egdaemon/eg/cmd/cmdidentity"
	"github.com/egdaemon/eg/cmd/cmdmachine"
	"github.com/egdaemon/eg/cmd/cmdme"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/cmd/cmdplete"
	"github.com/egdaemon/eg/cmd/cmdrepo"
	"github.com/egdaemon/eg/cmd/cmdsecret"
	"github.com/egdaemon/eg/cmd/cmdssh"
	"github.com/egdaemon/eg/cmd/eg/compute"
	"github.com/egdaemon/eg/cmd/eg/daemons"
	"github.com/egdaemon/eg/cmd/eg/workloads"
	"github.com/egdaemon/eg/cmd/migrations"
	"github.com/egdaemon/eg/internal/bytesx"
	"github.com/egdaemon/eg/internal/contextx"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/gitx"
	"github.com/egdaemon/eg/internal/gpgx"
	"github.com/egdaemon/eg/internal/libp2px"
	"github.com/egdaemon/eg/internal/osx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/internal/tracex"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/internal/uuidx"
	"github.com/egdaemon/gdx"
	"github.com/egdaemon/gdx/konggdx"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/willabides/kongplete"

	// ensure its a dependency.
	_ "github.com/egdaemon/wasinet/wasinet"
)

func machineID() string {
	var (
		err error
		raw []byte
	)

	midpath := filepath.Join(userx.DefaultCacheDirectory(), "machine-id")

	if err = os.MkdirAll(filepath.Dir(midpath), 0700); err != nil {
		panic(errorsx.Wrapf(err, "unable to ensure cache directory for machine id %s", midpath))
	}

	if raw, err = os.ReadFile(midpath); err == nil {
		return strings.TrimSpace(string(raw))
	}

	// log.Println("failed to read a valid machine id, generating a random uuid", err)
	uid := uuidx.NewV7().String()
	if err = os.WriteFile(midpath, []byte(uid), 0600); err == nil {
		return strings.TrimSpace(uid)
	}

	panic(errorsx.Wrapf(err, "failed to generate a machine id at %s", midpath))
}

func main() {
	var shellcli struct {
		cmdopts.Hotswap
		cmdopts.Global
		cmdopts.TLSConfig
		Version            cmdopts.Version              `cmd:"" help:"display versioning information"`
		Compute            compute.Cmd                  `cmd:"" help:"commands for running compute workloads"`
		Workloads          workloads.Cmd                `cmd:"" help:"inspect the workloads of repositories"`
		Module             module                       `cmd:"" help:"executes a compiled module directly" hidden:"true"`
		Wasi               Wasi                         `cmd:"" help:"wasi related commmands"`
		Egiso              Egiso                        `cmd:"" name:"egiso" help:"build and inspect egiso images" hidden:"true"`
		Daemon             daemon                       `cmd:"" help:"run in daemon mode letting the control plane push jobs to machines" hidden:"true"`
		AgentManagement    actlcmd                      `cmd:"" name:"actl" help:"agent management commands"`
		Register           cmdaccounts.Signup           `cmd:"" name:"register" help:"register with an account with eg"`
		Login              cmdaccounts.Login            `cmd:"" name:"login" help:"login to a profile"`
		Repo               cmdrepo.Cmd                  `cmd:"" name:"repo" help:"repository identity and defaults"`
		DiskUsage          daemons.DiskUsage            `cmd:"" name:"disk-usage" help:"monitors disk usage and executes services when above threshold"`
		Secrets            cmdsecret.SecretCmd          `cmd:"" name:"secrets" help:"ALPHA: builtin simple secret manager"`
		GPG                cmdgpg.Cmd                   `cmd:"" name:"gpg" help:"gpg keyring management"`
		SSH                cmdssh.Cmd                   `cmd:"" name:"ssh" help:"ssh key management"`
		Machine            cmdmachine.Cmd               `cmd:"" name:"machine" help:"interact with machines"`
		DB                 duckkong.Cmd                 `cmd:"" name:"db" help:"sql shell for the cli's local database, -c runs the statements and exits"`
		Me                 cmdme.Cmd                    `cmd:"" name:"me" help:"manage your own profile"`
		GCP                cmdgcp.Cmd                   `cmd:"" name:"gcp" help:"gcp integration management"`
		Authz              cmdauthz.Cmd                 `cmd:"" name:"authz" help:"print authorization tokens for the eg api"`
		Apt                cmdapt.Cmd                   `cmd:"" name:"apt" help:"manage private apt repositories" hidden:"true"`
		GDX                konggdx.Commands             `cmd:"" name:"gdx" help:"pull profiles/traces from a running eg debug socket"`
		InstallCompletions kongplete.InstallCompletions `cmd:"" help:"install shell completions"`
	}

	var (
		err error
		ctx *kong.Context
	)

	shellcli.Cleanup = &sync.WaitGroup{}
	shellcli.Context = contextx.WithWaitGroup(context.Background(), shellcli.Cleanup)
	shellcli.Context, shellcli.Shutdown = context.WithCancelCause(shellcli.Context)
	log.SetFlags(log.Lshortfile | log.LUTC | log.Ltime)
	log.SetPrefix(fmt.Sprintf("[%d]", os.Getpid()))
	// commands may adjust the signals from a kong hook, cleanup starts after parsing.
	cleanupsigs := &cmdopts.CleanupSignals{Sigs: []os.Signal{os.Kill, syscall.SIGTERM, os.Interrupt}}
	user := userx.CurrentUserOrDefault(userx.Root())
	gitdir := envx.String(gitx.DetectRoot(), "EG_GIT_REPOSITORY")
	gdxsocket := filepath.Join(userx.DefaultRuntimeDirectory(), gdx.DefaultSocket)
	gitname, gitemail := gitx.User(gitdir)
	autoentropy := uuidx.NewV4().String()

	go func() {
		if err := (konggdx.Serve{Socket: gdxsocket}).Run(shellcli.Context); err != nil {
			log.Println("gdx debug server failed", err)
		}
	}()

	parser := kong.Must(
		&shellcli,
		kong.Name("eg"),
		kong.Description("cli for eg"),
		kong.Vars{
			"env_eg_account":                eg.EnvAccount,
			"vars_account_id":               envx.String("", eg.EnvAccount),
			"env_eg_profile":                eg.EnvProfile,
			"vars_profile_id":               envx.String("", eg.EnvProfile),
			"vars_timestamp_started":        time.Now().UTC().Format(time.RFC3339),
			"vars_endpoint":                 eg.EnvAPIHostDefault(),
			"vars_console_endpoint":         eg.EnvConsoleHostDefault(),
			"vars_apt_domain":               eg.EnvAptHostDefault(),
			"vars_tls_insecure_default":     eg.EnvTLSInsecure(),
			"vars_cwd":                      osx.Getwd("."),
			"vars_git_directory":            gitdir,
			"vars_cache_directory":          userx.DefaultCacheDirectory(),
			"vars_cli_database":             migrations.CLI,
			"vars_runtime_directory":        userx.DefaultRuntimeDirectory(),
			"vars_gdx_socket":               gdxsocket,
			"vars_gdx_default_output":       "-",
			"vars_eg_root_directory":        stringsx.FirstNonBlank(envx.String("", eg.EnvComputeWorkingDirectory), gitdir, eg.DefaultWorkingDirectory()),
			"vars_eg_runtime_directory":     eg.DefaultMountRoot(eg.RuntimeDirectory),
			"vars_machine_id":               envx.String(machineID(), "EG_MACHINE_ID"),
			"vars_entropy_seed":             envx.String(autoentropy, eg.EnvEGEntropySeed),
			"env_eg_entropy_seed":           eg.EnvEGEntropySeed,
			"vars_ssh_key_path":             cmdopts.DefaultSSHKeyPath(),
			"vars_machine_ssh_user":         eg.DefaultUsername,
			"vars_ssh_known_hosts_path":     filepath.Join(userx.HomeDirectoryOrDefault(user.HomeDir), ".ssh", "known_hosts"),
			"vars_ssh_key_seed":             envx.String(autoentropy, eg.EnvEGSSHSeed, eg.EnvEGEntropySeed),
			"env_eg_gpg_keyring_home":       eg.EnvGPGKeyringHome,
			"env_eg_gpg_keyring_name":       eg.EnvGPGKeyringName,
			"env_eg_gpg_keyring_email":      eg.EnvGPGKeyringEmail,
			"env_eg_gpg_keyring_seed":       eg.EnvGPGKeyringSeed,
			"env_eg_ssh_key_seed":           eg.EnvEGSSHSeed,
			"env_eg_workload_draft":         eg.EnvWorkloadDraft,
			"env_eg_workload_release":       eg.EnvWorkloadRelease,
			"vars_user_name":                stringsx.FirstNonBlank(gitname, user.Name, user.Username),
			"vars_user_email":               stringsx.FirstNonBlank(gitemail, fmt.Sprintf("%s@noreply.egdaemon.com", user.Username)),
			"vars_user_username":            user.Username,
			"vars_user_home":                userx.HomeDirectoryOrDefault(user.HomeDir),
			"vars_gpg_directory":            gpgx.DefaultDirectory(userx.HomeDirectoryOrDefault(user.HomeDir)),
			"vars_os":                       runtime.GOOS,
			"vars_arch":                     runtime.GOARCH,
			"vars_cores_minimum_default":    strconv.FormatUint(envx.Uint64(uint64(float64(runtime.NumCPU())*0.8), eg.EnvComputeResourceCores), 10),
			"vars_memory_minimum_default":   bytesx.Unit(envx.Bytes(0, eg.EnvComputeResourceMemory)).String(),
			"vars_disk_minimum_default":     bytesx.Unit(envx.Bytes(0, eg.EnvComputeResourceDisk)).String(),
			"vars_vram_minimum_default":     bytesx.Unit(envx.Bytes(0*bytesx.GiB, eg.EnvComputeResourceVram)).String(),
			"vars_labels":                   envx.String("", eg.EnvComputeResourceLabels),
			"vars_vcs_uri":                  cmdopts.WorkspaceVCSURI(),
			"vars_git_default_remote_name":  git.DefaultRemoteName,
			"vars_git_default_reference":    envx.String(plumbing.Main.Short(), "GITHUB_REF_NAME", eg.EnvGitHeadRef), // github actions, then the run eg is nested in
			"vars_git_head_reference":       envx.String(plumbing.HEAD.String(), "GITHUB_SHA", eg.EnvGitHeadCommit),  // github actions, then the run eg is nested in
			"vars_workload_directory":       eg.DefaultModuleDirectory(),
			"env_github_autotoken":          eg.EnvComputeAutoGithubToken,
			"env_eg_compute_api_enabled":    eg.EnvComputeAPIEnabled,
			"env_eg_log_upload_maximum":     eg.EnvComputeLogUploadMaximum,
			"env_eg_lan_peer_ttl":           eg.EnvLANPeerTTL,
			"env_eg_lan_mdns_advertise":     eg.EnvLANMDNSAdvertise,
			"env_eg_compute_vcs_cache":      eg.EnvComputeVCSCache,
			"env_eg_compute_module_isolate": eg.EnvComputeModuleIsolate,
			"env_eg_module_isolate_egiso":   eg.EnvComputeModuleIsolateEgiso,
		},
		kong.UsageOnError(),
		kong.Bind(
			&shellcli.Global,
			&shellcli.TLSConfig,
			cleanupsigs,
			new(cmdopts.HotswapPath),
			new(cmdsession.ComputeSession),
			cmdopts.Entropy(cmdopts.GenerateEntropy),
			cmdopts.KeyGenSeeded(cmdopts.DefaultKeyGenSeeded),
			libp2px.MDNSLookup(libp2px.DefaultMDNSLookup),
			cmdopts.Environ(cmdopts.DefaultEnviron),
			// the shell opens the database the way the other commands do, so it works while they have it open.
			duckkong.Opener(func(ctx context.Context, path string) (*sql.DB, error) {
				if path == "" {
					path = migrations.Path(migrations.CLI)
				}

				return migrations.OpenLocked(ctx, path)
			}),
		),
		kong.BindTo(shellcli.Context, (*context.Context)(nil)),
		kong.BindTo(os.Stdin, (*cmdopts.Stdin)(nil)),
		// only opened by the commands that ask for it.
		kong.BindSingletonProvider(cmdopts.NewEnvironSecret),
		kong.BindSingletonProvider(func(g *cmdopts.Global) *cmddb.CLIDB {
			return cmddb.NewCLIDB(g.Context)
		}),
		kong.BindSingletonProvider(func(g *cmdopts.Global) *cmdidentity.T {
			return cmdidentity.New(g.Context, g.AccountID, g.ProfileID, cmdidentity.Login)
		}),
		kong.TypeMapper(reflect.TypeFor[*net.IP](), kong.MapperFunc(cmdopts.ParseIP)),
		kong.TypeMapper(reflect.TypeFor[*net.TCPAddr](), kong.MapperFunc(cmdopts.ParseTCPAddr)),
		kong.TypeMapper(reflect.TypeFor[[]*net.TCPAddr](), kong.MapperFunc(cmdopts.ParseTCPAddrArray)),
		kong.NamedMapper("durationinf", kong.MapperFunc(cmdopts.ParseDurationInf)),
		kong.NamedMapper("sshport", cmdopts.SSHPortMapper{}),
	)

	pw := cmdplete.NewWorkload(filepath.Join(gitdir, eg.DefaultModuleDirectory()))
	pwbuiltin := compute.NewBuiltinPredictor(shellcli.Context)

	// Run kongplete.Complete to handle completion requests
	kongplete.Complete(
		parser,
		kongplete.WithPredictor(
			"eg.workload",
			pw,
		),
		kongplete.WithPredictor(
			"eg.workload.builtin",
			pwbuiltin,
		),
	)

	if ctx, err = parser.Parse(os.Args[1:]); err != nil {
		log.Println(cmderrors.Sprint(err))
		os.Exit(1)
	}

	go cmdopts.Cleanup(shellcli.Context, shellcli.Shutdown, shellcli.Cleanup, func() {
		log.Println("waiting for systems to shutdown")
	}, cleanupsigs.Sigs...)

	if envx.Boolean(false, eg.EnvLogsDebug) {
		log.Println("api host", eg.EnvAPIHostDefault())
		log.Println("console host", eg.EnvConsoleHostDefault())
		log.Println("container api host", eg.EnvContainerAPIHostDefault())
		log.Println("tls insecure", eg.EnvTLSInsecure())
	}

	if err = ctx.Run(); err != nil {
		log.Println(ctx.Command(), cmderrors.Sprint(err))
		shellcli.Shutdown(err)
		shellcli.Cleanup.Wait()
		os.Exit(1)
	}

	tracex.Println("shutting down")
	shellcli.Shutdown(nil)
	shellcli.Cleanup.Wait()
}
