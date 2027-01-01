package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/egdaemon/eg/cmd/migrations"

	"github.com/davecgh/go-spew/spew"
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/authn"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/cmd/eg/daemons"
	"github.com/egdaemon/eg/compute"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/internal/libp2px"
	"github.com/egdaemon/eg/internal/podmanx"
	"github.com/egdaemon/eg/internal/runtimex"
	"github.com/egdaemon/eg/internal/sshx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/runners"
	"golang.org/x/crypto/ssh"

	"github.com/egdaemon/eg/internal/bytesx"
	"github.com/libp2p/go-libp2p/core/host"
)

type daemon struct {
	cmdopts.RuntimeResources
	AccountID     string        `name:"account" help:"account to register runner with" default:"${vars_account_id}" required:"true"`
	MachineID     string        `name:"machine" help:"unique id for this particular machine" default:"${vars_machine_id}" required:"true"`
	Seed          string        `name:"seed" help:"seed for generating ssh credentials in a consistent manner" default:"${vars_ssh_key_seed}"`
	SSHKeyPath    string        `name:"sshkeypath" help:"path to ssh key to use" default:"${vars_ssh_key_path}"`
	SSHAgentPath  string        `name:"sshagentpath" help:"ssh agent socket path" default:"${vars_runtime_directory}/ssh.agent.socket"`
	SSHKnownHosts string        `name:"sshknownhostspath" help:"ssh known hosts path" default:"${vars_ssh_known_hosts_path}"`
	Autodownload  bool          `name:"autodownload" help:"enable/disable the basic download scheduler" default:"true"`
	CacheDir      string        `name:"directory" help:"local cache directory" default:"${vars_cache_directory}"`
	MountDirs     []string      `name:"mounts" short:"m" help:"folders to mount using podman mount specs" default:""`
	EnvVars       []string      `name:"env" short:"e" help:"environment variables to import"`
	MDNSAdvertise bool          `name:"mdns-advertise" help:"advertise this daemon on the local network (multicast dns) so clients on the same network can upload to it directly, requires --uploadable" default:"false" negatable:"" env:"${env_eg_lan_mdns_advertise}"`
	LANPeerTTL    time.Duration `name:"lan-peer-ttl" type:"durationinf" help:"how long peers that reached this daemon are remembered after they were last seen" default:"720h" env:"${env_eg_lan_peer_ttl}"`
	LogMaximum    bytesx.Unit   `name:"log-upload-maximum" help:"largest log uploaded for a completed workload, the start of a larger log is dropped" default:"1GiB" env:"${env_eg_log_upload_maximum}"`
	VCSCache      bool          `name:"vcs-cache" help:"mirror cloned repositories in the workload cache so repeat clones are incremental" hidden:"" default:"false" env:"${env_eg_compute_vcs_cache}"`
	NetworkHost   bool          `name:"network-host" help:"build the root container and run workloads on the network of the daemon's container instead of a private one, required when the daemon runs inside a container that masks /proc/sys" default:"false" negatable:""`
	PIDHost       bool          `name:"pid-host" help:"build the root container and run workloads in the pid namespace of the container the daemon runs in instead of a private one, required when the daemon runs inside a container that masks /proc" default:"false" negatable:""`
	Egiso         bool          `name:"egiso" help:"EXPERIMENTAL: run a workload uploaded with its own Containerfile in a machine booted from an egiso of it, instead of a container" hidden:"" default:"false"`
	Uploadable    bool          `name:"uploadable" help:"accept workloads pushed directly to this runner (POST /c/upload, POST /c/enqueue) and advertise it to the control plane" default:"true" negatable:"" env:"${env_eg_compute_api_enabled}"`
}

// buildopts are the options the root container is built with.
func (t daemon) buildopts() []string {
	opts := []string{"--build-arg", envx.Format(eg.EnvBuildCommit, cmdopts.BuildCommit())}

	// builds create their own network namespace, which a container the daemon is nested in may not be able to configure.
	if t.NetworkHost {
		opts = append(opts, "--network", "host")
	}

	// a private pid namespace needs a fresh /proc, which a container that masks its own /proc cannot mount.
	if t.PIDHost {
		opts = append(opts, "--pid", "host")
	}

	// within a workload podman's configuration builds within the network of the daemon's container, see runners.PodmanWorkload.
	if !t.NetworkHost {
		opts = append(opts, runners.PodmanWorkloadBuildOptions()...)
	}

	return opts
}

func (t daemon) signer(keygen cmdopts.KeyGenSeeded) (ssh.Signer, error) {
	return sshx.AutoCached(keygen(t.Seed), t.SSHKeyPath)
}

// essentially we use ssh forwarding from the control plane to the local http server
// allowing the control plane to interogate
func (t daemon) Run(gctx *cmdopts.Global, tlsc *cmdopts.TLSConfig, keygen cmdopts.KeyGenSeeded, hotswapbin *cmdopts.HotswapPath) (err error) {
	var (
		signer        ssh.Signer
		httpl         net.Listener
		grpcl         net.Listener
		authclient    *http.Client
		p2p           host.Host
		crepocacheopt runners.CompileOption = runners.CompileOptionNoop
		repocacheopt  runners.AgentOption   = runners.AgentOptionNoop
	)

	log.Println("running daemon initiated")
	defer log.Println("running daemon completed")

	rm := runners.NewResourceManager(t.RuntimeResources.Limits(runners.NewRuntimeResources()))
	rundirs := runners.DefaultSpoolDirs()
	compiledirs := runners.NewSpoolDir(userx.DefaultCacheDirectory("compilespool"))

	// we want to set the umask to 0002 to ensure that the cache (and other) directory are readable by the group.
	runtimex.Umask(0002)

	log.Println("cache directory", t.CacheDir)
	log.Println("detected runtime configuration", spew.Sdump(t.RuntimeResources))

	if httpl, err = net.Listen("unix", userx.DefaultRuntimeDirectory(eg.SocketDaemon())); err != nil {
		return err
	}
	defer httpl.Close()

	if signer, err = t.signer(keygen); err != nil {
		return errorsx.Wrap(err, "unable to retrieve identity credentials")
	}

	// the daemon's database is opened once and shared, other processes reach it through the proxy.
	db, err := migrations.Open(gctx.Context, filepath.Join(t.CacheDir, migrations.Daemon))
	if err != nil {
		return errorsx.Wrap(err, "unable to open the daemon database")
	}
	defer db.Close()

	daemons.DatabaseProxy(gctx, db)

	lanpeers := daemons.NewLANGate(db, t.LANPeerTTL)
	if p2p, err = daemons.P2PProxyGated(gctx.Context, append([]byte(machineID()), signer.PublicKey().Marshal()...), httpl, lanpeers); err != nil {
		return errorsx.Wrap(err, "unable to initialize p2p")
	}

	relays := libp2px.KeepReservedFrom(gctx.Context, p2p)

	if t.MDNSAdvertise && t.Uploadable {
		if advertisement, cause := libp2px.Advertise(p2p); cause != nil {
			log.Println(errorsx.Wrap(cause, "unable to advertise on the local network"))
		} else {
			log.Println("advertising on the local network", p2p.ID())
			context.AfterFunc(gctx.Context, func() { errorsx.Log(advertisement.Close()) })
		}
	}

	if err = daemons.Register(gctx, tlsc, &t.RuntimeResources, t.AccountID, t.MachineID, p2p, relays, signer); err != nil {
		return err
	}

	c := httpx.BindRetryTransport(tlsc.DefaultClient(), http.StatusTooManyRequests, http.StatusBadGateway)
	authclient = authn.New(gctx.Context, c, signer, t.AccountID, gctx.ProfileID, func(c *http.Client, signer ssh.Signer, endpoint string, account string, profile string) compute.TokenSourceFromEndpoint {
		// identifies this exact runner to the control plane, machines can share a key.
		return compute.NewAuthzTokenSource(c, signer, endpoint, account, profile).WithMachineID(t.MachineID)
	})

	if err = daemons.HTTP(gctx, httpl, rm, compiledirs, runners.NewDirectClient(authclient), db, t.Uploadable); err != nil {
		return err
	}

	if grpcl, err = daemons.DefaultAgentListener(); err != nil {
		return err
	}

	if err = daemons.Agent(gctx, grpcl); err != nil {
		return errorsx.Wrap(err, "unable to initialize daemon")
	}

	go func() {
		for {
			if cause := daemons.Ping(gctx, tlsc, &t.RuntimeResources, t.AccountID, t.MachineID, p2p, relays, signer, t.Uploadable); cause != nil {
				log.Println("ping failed", cause)
			}

			select {
			case <-gctx.Context.Done():
				return
			default:
			}
		}
	}()

	if t.Autodownload {
		go runners.AutoDownload(gctx.Context, authclient, rm)
	}

	if t.VCSCache {
		crepocacheopt = runners.CompileOptionRepoCache(userx.DefaultCacheDirectory("repos"))
		repocacheopt = runners.AgentOptionEnv(eg.EnvComputeRepoCache, eg.DefaultMountRoot("repos"))
	}

	go runners.AutoCompileReserved(gctx.Context, tlsc.DefaultClient(), authclient, compiledirs, rundirs, crepocacheopt)

	if _, found := os.LookupEnv("SSH_AUTH_SOCK"); !found {
		if err = daemons.SSHAgent(gctx, t.SSHAgentPath); err != nil {
			return errorsx.Wrap(err, "ssh agent failed")
		}
	}

	ctx, err := errorsx.IgnoreN[context.Context](gctx.Context, 5)(func(ctx context.Context) (context.Context, error) {
		ctx, err = podmanx.WithClient(ctx)
		return ctx, errorsx.Wrap(err, "podman context creation")
	})
	if err != nil {
		return err
	}

	if err = runners.BuildRootContainer(ctx, t.buildopts()...); err != nil {
		return err
	}

	return runners.Queue(
		ctx,
		authclient,
		rm,
		runners.QueueOptionCompletion(
			runners.NewCompletionClient(authclient),
		),
		runners.QueueOptionHistory(db, userx.DefaultCacheDirectory("history")),
		runners.QueueOptionAgentOptions(
			runners.AgentOptionVolumes(
				runners.AgentMountReadWrite(
					envx.String(t.SSHAgentPath, "SSH_AUTH_SOCK"),
					eg.DefaultRuntimeDirectory("ssh.agent.socket"),
				),
			),
			runners.AgentOptionSSHKnownHosts(t.SSHKnownHosts),
			runners.AgentOptionEnv("SSH_AUTH_SOCK", eg.DefaultRuntimeDirectory("ssh.agent.socket")),
			runners.AgentOptionVolumes(t.MountDirs...),
			runners.AgentOptionEnvKeys(t.EnvVars...),
			runners.AgentOptionEnv(eg.EnvComputeTLSInsecure, strconv.FormatBool(tlsc.Insecure)),
			repocacheopt,
			// --hotswap replaces the eg binary in workload containers with the one running this daemon.
			envx.Toggle(
				runners.AgentOptionNoop,
				runners.AgentOptionCompose(
					runners.AgentOptionEGBin(errorsx.Must(exec.LookPath(os.Args[0]))),
					runners.AgentOptionEnv(eg.EnvComputeBin, hotswapbin.String()),
				),
				hotswapbin.String() != "",
			),
			// workload containers create their own network namespace too, which a container the daemon is nested in may not be able to configure.
			envx.Toggle(runners.AgentOptionNoop, runners.AgentOptionCommandLine("--network", "host"), t.NetworkHost),
			// a private pid namespace needs a fresh /proc, which a container that masks its own /proc cannot mount.
			envx.Toggle(runners.AgentOptionNoop, runners.AgentOptionCommandLine("--pid", "host"), t.PIDHost),
			envx.Toggle(runners.AgentOptionNoop, runners.AgentOptionEnv(eg.EnvComputeModuleIsolateEgiso, "true"), t.Egiso),
		),
		runners.QueueOptionLogVerbosity(gctx.Verbosity),
		runners.QueueOptionLogUploadMaximum(t.LogMaximum),
		runners.QueueOptionGPU(t.RuntimeResources.Vram > 0),
	)
}
