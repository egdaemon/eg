package egvm

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	systemd "github.com/coreos/go-systemd/v22/dbus"
	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/slicesx"
	"github.com/egdaemon/eg/interp/execproxy"
	"github.com/egdaemon/wasinet/wasinet/wnetruntime"
	"github.com/godbus/dbus/v5"
	subids "github.com/moby/sys/user"
	"go.podman.io/common/pkg/cgroups"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// dnsforward is the address pasta answers DNS on inside the machine, as it does for rootless podman.
const dnsforward = "169.254.1.1"

// sshdir is where systemd-ssh-generator binds sshd's AF_UNIX socket, which the host shares into the
// machine so the socket is the host's to dial.
const sshdir = "/run/ssh-unix-local"

// VM is a running machine: the root's init in namespaces of its own, rooted at the egiso.
type VM struct {
	dir     string
	netns   string
	socket  string
	client  *ssh.ClientConfig
	host    *host
	devs    []*os.File
	owned   []*os.Root
	init    *exec.Cmd
	stopped chan struct{}
	served  sync.WaitGroup
	closers []io.Closer
}

// Boot starts the machine as an unprivileged user, or as root of a machine, which boots one within
// it: its init runs as root of a user namespace mapping the user's subordinate ids, or root's own, in
// mount, pid, uts, ipc and cgroup namespaces of its own, rooted at the egiso served over FUSE, as is
// each directory the host user owns. Its network namespace belongs to the user namespace above its
// own, and pasta connects it to the host's, as it does for rootless podman, in a scope of the user's
// systemd limited to the machine's cpus and memory. Its init's output is copied to console.
func Boot(m Machine, console io.Writer) (_ *VM, err error) {
	var (
		t          = &VM{stopped: make(chan struct{})}
		root       string
		shared     string
		authorized string
		mapped     [2]*os.File
		mounted    [2]int
		owned      *os.Root
		args       []string
		keys       fs.FS
	)
	defer func() {
		if err != nil {
			errorsx.Log(t.Close())
		}
	}()

	if t.dir, err = os.MkdirTemp("", "egvm.*"); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's directory")
	}
	root, shared = filepath.Join(t.dir, "root"), filepath.Join(t.dir, "ssh")
	t.socket = filepath.Join(shared, "socket")
	if err = os.Mkdir(root, 0755); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's root")
	}
	if err = os.Mkdir(shared, 0700); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's ssh directory")
	}
	if err = t.listen(filepath.Join(shared, rootsocket), m); err != nil {
		return nil, err
	}

	keys = m.root.Upper()
	if m.egiso != "" {
		if t.host, err = dialhost(); err != nil {
			return nil, err
		}
	}
	if t.host != nil {
		keys = t.host
	}
	if t.client, authorized, err = client(keys); err != nil {
		return nil, err
	}

	// the network namespace file goes where rootless podman keeps its own, which pasta may read.
	t.netns = filepath.Join(envx.String(t.dir, "XDG_RUNTIME_DIR"), "netns", filepath.Base(t.dir))
	if err = os.MkdirAll(filepath.Dir(t.netns), 0700); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the network namespace directory")
	}
	// SELinux policy labels the directory as it does ip netns's, which pasta may read, but one Boot
	// creates takes the runtime directory's label until restorecon applies the policy's.
	if restorecon, cause := exec.LookPath("restorecon"); cause == nil {
		if b, cause := exec.Command(restorecon, filepath.Dir(t.netns)).CombinedOutput(); cause != nil {
			return nil, errorsx.Wrapf(cause, "unable to label the network namespace directory: %s", b)
		}
	}
	if err = os.WriteFile(t.netns, nil, 0600); err != nil {
		return nil, errorsx.Wrap(err, "unable to create the machine's network namespace file")
	}

	if mapped[0], mapped[1], err = os.Pipe(); err != nil {
		return nil, err
	}
	defer mapped[1].Close()
	if mounted, err = unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0); err != nil {
		return nil, errorsx.Compact(err, mapped[0].Close())
	}
	defer unix.Close(mounted[0])

	args = []string{stagemap, root, m.init, t.netns, authorized, nftables(m.firewall), shared, sshdir, sharerw}
	for _, v := range m.volumes {
		if err = os.MkdirAll(v.dir, 0700); err != nil {
			return nil, errorsx.Wrapf(err, "unable to create the volume %s", v.dir)
		}
	}
	for _, mnt := range slices.Concat(m.mounts, m.volumes) {
		args = append(args, mnt.dir, mnt.path, mnt.mode())
	}

	t.init = &exec.Cmd{
		Path:        "/proc/self/exe",
		Args:        args,
		Stdout:      console,
		Stderr:      console,
		ExtraFiles:  []*os.File{mapped[0], os.NewFile(uintptr(mounted[1]), "mounted")},
		SysProcAttr: &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL},
	}
	err = t.init.Start()
	mapped[0].Close()
	t.init.ExtraFiles[1].Close()
	if err != nil {
		return nil, errorsx.Wrap(err, "unable to start the machine")
	}
	go func() {
		defer close(t.stopped)
		errorsx.Log(t.init.Wait())
	}()

	// the machine starts nothing else until its ids are mapped, so all of it starts in the scope.
	if err = scope(t.init.Process.Pid, m); err != nil {
		return nil, err
	}

	if err = idmap(t.init.Process.Pid); err != nil {
		return nil, err
	}

	mapped[1].Close()
	if err = t.root(mounted[0], m); err != nil {
		return nil, errorsx.Wrap(err, "the machine did not mount its root")
	}

	// the machine mounts what the host user owns after its root, in order. Its files belong to whoever
	// asks, so the root's accounts would name no owner.
	for _, mnt := range m.mounts {
		if mnt.mode() != sharefuse {
			continue
		}
		if owned, err = os.OpenRoot(mnt.dir); err != nil {
			return nil, errorsx.Wrapf(err, "unable to open %s", mnt.dir)
		}
		t.owned = append(t.owned, owned)
		if err = t.serve(mounted[0], egiso.NewShare(owned)); err != nil {
			return nil, errorsx.Wrapf(err, "the machine did not mount %s", mnt.dir)
		}
	}

	return t, nil
}

// root serves the machine's root on the /dev/fuse descriptor it sends over the socket fd, or has the
// host of the machine Boot runs in serve it.
func (t *VM) root(fd int, m Machine) (err error) {
	var (
		dev *os.File
	)

	if t.host == nil {
		return t.serve(fd, m.root, m.nfs...)
	}

	if dev, err = received(fd); err != nil {
		return err
	}
	defer dev.Close()
	return t.host.serve(dev, m.egiso)
}

// serve serves fsys on the /dev/fuse descriptor the machine sends over the socket fd, once it mounts
// it.
func (t *VM) serve(fd int, fsys *egiso.SysFS, options ...egiso.NFSOption) (err error) {
	var (
		dev *os.File
	)

	if dev, err = received(fd); err != nil {
		return err
	}
	t.devs = append(t.devs, dev)

	t.served.Add(1)
	go func() {
		defer t.served.Done()
		errorsx.Log(egiso.ServeFUSE(dev, fsys, options...))
	}()
	return nil
}

// mode is how stageroot mounts mnt: bound, read write or read only, or over FUSE when the host user
// owns it. A directory a machine already serves as the host user's is bound as it is, as eg module
// binds it.
func (t mount) mode() string {
	switch {
	case t.owned && !Owned(t.dir):
		return sharefuse
	case t.readonly:
		return sharero
	default:
		return sharerw
	}
}

// scope moves pid into a transient scope of the user's systemd, as systemd-run --user --scope -p
// Delegate=yes runs a command, limited to the machine's cpus and, unless it is the host's, memory. The
// root's systemd manages the scope's cgroup, which the scope delegates to it.
func scope(pid int, m Machine) (err error) {
	var (
		conn       *systemd.Conn
		done       = make(chan string, 1)
		result     string
		properties = []systemd.Property{
			systemd.PropDescription("eg machine"),
			systemd.PropPids(uint32(pid)),
			{Name: "Delegate", Value: dbus.MakeVariant(true)},
			{Name: "CollectMode", Value: dbus.MakeVariant("inactive-or-failed")},
			{Name: "CPUQuotaPerSecUSec", Value: dbus.MakeVariant(uint64(m.cpus) * uint64(time.Second/time.Microsecond))},
		}
	)

	if m.memory > 0 {
		properties = append(properties, systemd.Property{Name: "MemoryMax", Value: dbus.MakeVariant(m.memory)})
	}

	// root, as a machine's is, has the system's systemd, as podman connects to it as root.
	if os.Getuid() == 0 {
		conn, err = systemd.NewWithContext(context.Background())
	} else {
		conn, err = cgroups.UserConnection(os.Getuid())
	}
	if err != nil {
		return errorsx.Wrap(err, "unable to reach the user's systemd, which machines run under")
	}
	defer conn.Close()

	if _, err = conn.StartTransientUnitContext(context.Background(), fmt.Sprintf("egvm-%d.scope", pid), "fail", properties, done); err != nil {
		return errorsx.Wrap(err, "unable to start the machine's scope")
	}
	if result = <-done; result != "done" {
		return errorsx.Errorf("unable to start the machine's scope: %s", result)
	}
	return nil
}

// nftables is the ruleset the machine loads to reach only what fw permits, besides its loopback, DNS
// and IPv6 neighbor discovery: fw's allowed prefixes, then nothing of its blocked ones. It filters what
// leaves the machine and what the machine forwards for its own containers; nothing enters a machine it
// did not ask for. Neighbor discovery goes to the link-local and multicast prefixes fw blocks, and
// without it the machine loses its IPv6 gateway once the gateway's neighbor entry goes stale.
func nftables(fw wnetruntime.Firewall) string {
	var (
		b strings.Builder
	)

	b.WriteString("table inet eg {\n\tchain reach {\n\t\tmeta l4proto { tcp, udp } th dport 53 accept\n\t\ticmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert } accept\n")
	addresses(&b, fw.Allow, "accept")
	addresses(&b, fw.Block, "drop")
	b.WriteString("\t}\n\tchain output {\n\t\ttype filter hook output priority filter; policy accept;\n\t\toifname \"lo\" accept\n\t\tjump reach\n\t}\n")
	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter; policy accept;\n\t\tjump reach\n\t}\n}\n")
	return b.String()
}

// addresses writes the rules giving packets to the prefixes of rules verdict, one per address family.
// Rules limited to a port are left out: machines are filtered by address alone.
func addresses(b *strings.Builder, rules []wnetruntime.Rule, verdict string) {
	rules = slicesx.Filter(func(r wnetruntime.Rule) bool { return r.Port == 0 }, rules...)
	prefixes := slicesx.MapTransform(func(r wnetruntime.Rule) netip.Prefix { return unmap(r.Prefix) }, rules...)

	for _, family := range []struct {
		match string
		is    func(netip.Addr) bool
	}{
		{match: "ip", is: netip.Addr.Is4},
		{match: "ip6", is: func(a netip.Addr) bool { return !a.Is4() }},
	} {
		set := slicesx.Filter(func(p netip.Prefix) bool { return family.is(p.Addr()) }, prefixes...)
		if len(set) == 0 {
			continue
		}
		fmt.Fprintf(b, "\t\t%s daddr { %s } %s\n", family.match, strings.Join(slicesx.MapTransform(netip.Prefix.String, set...), ", "), verdict)
	}
}

// unmap is the ipv4 prefix p maps into ipv6, as wnetruntime.Firewall holds ipv4 prefixes, or p when it
// maps none. An ip6 rule never matches an ipv4 packet, so a mapped prefix left as is filters nothing.
func unmap(p netip.Prefix) netip.Prefix {
	if !p.Addr().Is4In6() || p.Bits() < 96 {
		return p
	}
	return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
}

// received is the descriptor the machine sends over the socket fd.
func received(fd int) (_ *os.File, err error) {
	var (
		b    = make([]byte, 1)
		oob  = make([]byte, unix.CmsgSpace(4))
		oobn int
		msgs []unix.SocketControlMessage
		fds  []int
	)

	if _, oobn, _, _, err = unix.Recvmsg(fd, b, oob, unix.MSG_CMSG_CLOEXEC); err != nil {
		return nil, err
	}
	if msgs, err = unix.ParseSocketControlMessage(oob[:oobn]); err != nil {
		return nil, err
	}
	if len(msgs) != 1 {
		return nil, errorsx.String("the machine sent no descriptor")
	}
	if fds, err = unix.ParseUnixRights(&msgs[0]); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fds[0]), "fuse"), nil
}

// idmap maps root of the machine's user namespace to the user, and the ids after it to the user's
// subordinate ids, as rootless podman maps a container's. Root, as a machine's is, maps each of its
// ids to itself, as podman nested with --userns host does.
func idmap(pid int) error {
	var (
		current *user.User
		ids     []syscall.SysProcIDMap
		err     error
	)

	if os.Getuid() == 0 {
		for _, file := range []string{"uid_map", "gid_map"} {
			if ids, err = identity(filepath.Join("/proc/self", file)); err != nil {
				return err
			}
			if err = os.WriteFile(filepath.Join("/proc", strconv.Itoa(pid), file), []byte(strings.Join(slicesx.MapTransform(func(m syscall.SysProcIDMap) string {
				return fmt.Sprintf("%d %d %d", m.ContainerID, m.HostID, m.Size)
			}, ids...), "\n")), 0); err != nil {
				return errorsx.Wrap(err, "unable to map the machine's ids")
			}
		}
		return nil
	}

	if current, err = user.Current(); err != nil {
		return err
	}

	for _, m := range []struct {
		tool string
		file string
		id   string
	}{
		{tool: "newuidmap", file: "/etc/subuid", id: current.Uid},
		{tool: "newgidmap", file: "/etc/subgid", id: current.Gid},
	} {
		ranges, cause := subids.ParseSubIDFileFilter(m.file, func(s subids.SubID) bool { return s.Name == current.Username || s.Name == current.Uid })
		if cause != nil {
			return errorsx.Wrapf(cause, "unable to read %s", m.file)
		}
		if len(ranges) == 0 {
			return errorsx.Errorf("%s has no ids for %s", m.file, current.Username)
		}
		cmd := exec.Command(m.tool, strconv.Itoa(pid), "0", m.id, "1", "1", strconv.FormatInt(ranges[0].SubID, 10), strconv.FormatInt(ranges[0].Count, 10))
		if b, cause := cmd.CombinedOutput(); cause != nil {
			return errorsx.Wrapf(cause, "unable to map the machine's ids: %s", b)
		}
	}

	return nil
}

// Exec runs req in the machine and waits for it, with no input and its output discarded unless
// options say otherwise. A command that exits with other than 0 returns an ExitError. It waits for
// the machine to serve commands. Cancelling ctx kills the command.
func (t *VM) Exec(ctx context.Context, req *execproxy.ExecRequest, options ...ExecOption) (err error) {
	var (
		conn net.Conn
	)

	if conn, err = redial(ctx, func() (net.Conn, error) { return net.Dial("unix", t.socket) }, t.stopped, func() error { return nil }); err != nil {
		return err
	}
	return command(ctx, conn, t.client, req, options...)
}

// Forward makes the host's unix socket host reachable in the machine at path, a socket the machine's
// sshd listens on until the machine stops. It waits for the machine to serve commands.
func (t *VM) Forward(ctx context.Context, host string, path string) (err error) {
	var (
		conn      net.Conn
		forwarded io.Closer
	)

	if conn, err = redial(ctx, func() (net.Conn, error) { return net.Dial("unix", t.socket) }, t.stopped, func() error { return nil }); err != nil {
		return err
	}
	if forwarded, err = forward(conn, t.client, host, path); err != nil {
		return err
	}
	t.closers = append(t.closers, forwarded)
	return nil
}

// Close stops the machine, which ends every process of its namespaces and with them the mount of its
// root, and waits for its root to stop being served.
func (t *VM) Close() error {
	var (
		errs []error
	)

	for _, c := range t.closers {
		errorsx.Log(c.Close())
	}
	if t.init != nil && t.init.Process != nil {
		errorsx.Log(errorsx.Ignore(t.init.Process.Signal(syscall.SIGTERM), os.ErrProcessDone))
		<-t.stopped
	}
	if t.host != nil {
		errs = append(errs, t.host.Close())
	}
	t.served.Wait()
	for _, dev := range t.devs {
		errs = append(errs, dev.Close())
	}
	for _, owned := range t.owned {
		errs = append(errs, owned.Close())
	}
	if t.netns != "" {
		errs = append(errs, errorsx.Ignore(os.Remove(t.netns), os.ErrNotExist))
	}
	if t.dir != "" {
		errs = append(errs, os.RemoveAll(t.dir))
	}
	return errorsx.Compact(errs...)
}
