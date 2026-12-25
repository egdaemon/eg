// Package egvm boots small Linux virtual machines, so Linux binaries can run where the host kernel
// is not Linux. A machine's root is an egiso the host serves over NFS; the guest's init (vminit)
// mounts it and hands the machine to the root's own init, as a container runtime starts an image
// with /usr/sbin/init. The kernel's command line tells the root's systemd what the machine attaches:
// the virtio-fs devices to mount and the network to configure. vminit keeps running beside the root's
// init, forwarding NFS. On Linux the machine shares the host's kernel: the root's init runs in
// namespaces of its own, rooted at the egiso served over FUSE. Commands run over ssh into the root's
// own sshd, which systemd-ssh-generator binds to vsock port 22 in a virtual machine and to
// /run/ssh-unix-local/socket on Linux, as root with a key the machine authorizes when it boots.
package egvm

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egdaemon/eg/internal/egiso"
	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/wasinet/wasinet/wnetruntime"
	"github.com/moby/sys/mountinfo"
)

// resolvlink is the tmpfiles.extra credential pointing resolv.conf at resolved, replacing the empty
// placeholder image builds leave behind.
const resolvlink = "L+ /etc/resolv.conf - - - - ../run/systemd/resolve/stub-resolv.conf\n"

// mount is a host directory the machine attaches as the virtio-fs device tag and mounts at path, or a
// volume, which a virtual machine attaches as a disk in the order of its volumes. What the machine
// writes in a host directory belongs to the machine's own ids, unless it is owned by the host user.
type mount struct {
	tag      string
	dir      string
	path     string
	readonly bool
	owned    bool
}

// Machine describes a virtual machine: the image it boots, its size, its root, what it mounts, and
// the addresses a Linux machine may reach. A memory of 0 is the host's: a Linux machine shares it,
// a virtual machine, which reserves its memory, is given half of it.
type Machine struct {
	dir      string
	init     string
	cpus     uint
	memory   uint64
	root     *egiso.SysFS
	egiso    string
	client   *http.Client
	nfs      []egiso.NFSOption
	mounts   []mount
	volumes  []mount
	firewall wnetruntime.Firewall
}

// Option changes the machine New describes.
type Option func(*Machine)

// Directory holds the machine image machines boot: an uncompressed arm64 kernel, Image, and an
// initramfs holding vminit and the modules it loads, initramfs.
func Directory() string {
	return userx.DefaultConfigLocation("egvm.d")
}

// New describes a machine rooted at root that boots the image in Directory, as large as the host,
// with the root's systemd as its init, reaching its own loopback and public addresses only.
func New(root *egiso.SysFS, options ...Option) Machine {
	return langx.Clone(Machine{
		dir:      Directory(),
		init:     "/usr/sbin/init",
		cpus:     uint(runtime.NumCPU()),
		root:     root,
		client:   http.DefaultClient,
		firewall: wnetruntime.PublicFirewall(wnetruntime.FirewallOptionAllow(netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"))),
	}, options...)
}

// OptionEgiso names the egiso root serves, as egiso.OpenURI opens it. A Linux machine booted within
// one the host serves has the host serve its root from it, which is not then served over the root
// machine's own FUSE mount.
func OptionEgiso(uri string) Option {
	return func(m *Machine) {
		m.egiso = uri
	}
}

// OptionClient fetches the egisos of machines booted within a Linux machine through c, when they are
// https URLs.
func OptionClient(c *http.Client) Option {
	return func(m *Machine) {
		m.client = c
	}
}

// OptionFirewall limits the addresses a Linux machine reaches to those fw permits.
func OptionFirewall(fw wnetruntime.Firewall) Option {
	return func(m *Machine) {
		m.firewall = fw
	}
}

// OptionCPUs gives the machine n cpus; 0 keeps the host's.
func OptionCPUs(n uint) Option {
	return func(m *Machine) {
		m.cpus = langx.FirstNonZero(n, m.cpus)
	}
}

// OptionMemory gives the machine n bytes of memory; 0 keeps the host's, half of it for a virtual
// machine.
func OptionMemory(n uint64) Option {
	return func(m *Machine) {
		m.memory = n
	}
}

// OptionDirectory boots the machine image in dir.
func OptionDirectory(dir string) Option {
	return func(m *Machine) {
		m.dir = dir
	}
}

// OptionInit runs path as the machine's pid 1.
func OptionInit(path string) Option {
	return func(m *Machine) {
		m.init = path
	}
}

// OptionAccounts reports the root's owners to the machine as these accounts' ids.
func OptionAccounts(users []egiso.Account, groups []egiso.Account) Option {
	return func(m *Machine) {
		m.nfs = append(m.nfs, egiso.NFSOptionAccounts(users, groups))
	}
}

// OptionMountReadWrite mounts the host directory dir in the machine at path. On Linux what the
// machine writes in it belongs to the machine's ids, as the host maps them, and a socket bound in it
// is the host's to dial.
func OptionMountReadWrite(dir string, path string) Option {
	return optionMount(mount{dir: dir, path: path})
}

// OptionMountReadOnly mounts the host directory dir in the machine at path, read only. A Linux machine
// mounts a host file the same way, as podman mounts one.
func OptionMountReadOnly(dir string, path string) Option {
	return optionMount(mount{dir: dir, path: path, readonly: true})
}

// OptionMountOwned mounts the host directory dir in the machine at path, owned by the host user: what
// the machine writes in it belongs to the host user, whichever of the machine's users writes it, so
// the host user can change and delete it. Every user of the machine, its containers' too, sees each
// file in it as its own and may do with it what the host user may; changing a file's owner changes
// nothing, as it can not give the file to anyone but the host user. A Linux machine serves it over
// FUSE, where a socket the machine binds is the machine's to dial and not the host's; a virtual
// machine's virtio-fs already writes as the host user.
func OptionMountOwned(dir string, path string) Option {
	return optionMount(mount{dir: dir, path: path, owned: true})
}

// Owned reports whether dir is a directory OptionMountOwned mounted in a Linux machine: a FUSE mount
// without default_permissions, whose server checks writes as the host user, so the kernel checks none.
func Owned(dir string) bool {
	mounts, err := mountinfo.GetMounts(mountinfo.SingleEntryFilter(dir))
	if err != nil || len(mounts) == 0 {
		return false
	}
	return mounts[0].FSType == "fuse" && !slices.Contains(strings.Split(mounts[0].VFSOptions, ","), "default_permissions")
}

// OptionMountVolume mounts a filesystem of the machine's own at path, kept in the host directory dir
// between boots, for what a share can not hold, as containers' storage: its owners, devices and
// mounts. A Linux machine mounts dir; a virtual machine keeps an ext4 disk image in it, which vminit
// formats when it is empty.
func OptionMountVolume(dir string, path string) Option {
	return func(m *Machine) {
		m.volumes = append(m.volumes, mount{dir: dir, path: path})
	}
}

func optionMount(mnt mount) Option {
	return func(m *Machine) {
		mnt.tag = fmt.Sprintf("egvm%d", len(m.mounts))
		m.mounts = append(m.mounts, mnt)
	}
}

// ExitError is the exit code of a command that exited with other than 0.
type ExitError struct {
	Code int32
}

func (t ExitError) Error() string {
	return fmt.Sprintf("exit code %d", t.Code)
}

// stdio is a command's standard streams.
type stdio struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

// ExecOption changes the stdio of a command Exec runs.
type ExecOption func(*stdio)

// ExecOptionStdin feeds r to the command until r ends.
func ExecOptionStdin(r io.Reader) ExecOption {
	return func(s *stdio) {
		s.stdin = r
	}
}

// ExecOptionStdout copies the command's stdout to w.
func ExecOptionStdout(w io.Writer) ExecOption {
	return func(s *stdio) {
		s.stdout = w
	}
}

// ExecOptionStderr copies the command's stderr to w.
func ExecOptionStderr(w io.Writer) ExecOption {
	return func(s *stdio) {
		s.stderr = w
	}
}

// newstdio is a command's stdio: no input, and output discarded, unless options say otherwise.
func newstdio(options ...ExecOption) stdio {
	return langx.Clone(stdio{stdout: io.Discard, stderr: io.Discard}, options...)
}

// VolumeParam names, once per volume, in the order their disks attach, the path vminit mounts a
// volume at.
const VolumeParam = "egvm.volume"

// TimeParam names the host's time when it boots the machine, in nanoseconds since the epoch, which vminit
// sets the machine's clock to: a macOS machine has no clock of its own to start from.
const TimeParam = "egvm.time"

// Container is the container manager a Linux machine names to its systemd, which records it in
// /run/systemd/container.
const Container = "egvm"

// cmdline is the machine's kernel command line. Container images hold no udev to announce the
// console, so systemd starts no getty on it: one would wait out its device's timeout before the
// machine boots. systemd-fstab-generator mounts the virtio-fs devices from systemd.mount-extra, and
// systemd-network-generator configures the machine's NAT device for networkd from ip=. Without udev
// systemd mounts no block device, so vminit mounts the volumes from egvm.volume=, and sets the clock from
// egvm.time=. authorized is the key root accepts over ssh.
func (t Machine) cmdline(authorized string) string {
	var (
		resolv = base64.StdEncoding.EncodeToString([]byte(resolvlink))
		params = []string{
			"console=hvc0",
			"quiet",
			"init=" + t.init,
			"systemd.getty_auto=0",
			"ip=eth0:dhcp",
			"systemd.wants=systemd-network-generator.service",
			"systemd.wants=systemd-networkd.service",
			"systemd.set_credential_binary=tmpfiles.extra:" + resolv,
			"systemd.set_credential_binary=ssh.ephemeral-authorized_keys-all:" + base64.StdEncoding.EncodeToString([]byte(authorized)),
			fmt.Sprintf("%s=%d", TimeParam, time.Now().UnixNano()),
		}
	)

	for _, m := range t.mounts {
		mode := "rw"
		if m.readonly {
			mode = "ro"
		}
		params = append(params, fmt.Sprintf("systemd.mount-extra=%s:%s:virtiofs:%s", m.tag, m.path, mode))
	}

	for _, v := range t.volumes {
		params = append(params, VolumeParam+"="+v.path)
	}

	return strings.Join(params, " ")
}
