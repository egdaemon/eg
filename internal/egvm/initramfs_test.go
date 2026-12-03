package egvm

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestMachineInitramfs(t *testing.T) {
	var (
		// builtin are the modules ubuntu's kernel has built in.
		builtin = []string{
			"fs/fuse/fuse.ko",
			"net/core/failover.ko",
			"drivers/net/net_failover.ko",
			"drivers/net/virtio_net.ko",
			"net/packet/af_packet.ko",
			"lib/crc/crc16.ko",
			"fs/mbcache.ko",
			"fs/jbd2/jbd2.ko",
			"fs/ext4/ext4.ko",
			"drivers/block/virtio_blk.ko",
		}
		loaded = []string{
			"net/sunrpc/sunrpc.ko",
			"fs/nfs_common/grace.ko",
			"fs/lockd/lockd.ko",
			"fs/netfs/netfs.ko",
			"fs/nfs/nfs.ko",
			"fs/nfs_common/nfs_acl.ko",
			"fs/nfs/nfsv3.ko",
			"fs/fuse/virtiofs.ko",
			"net/vmw_vsock/vsock.ko",
			"net/vmw_vsock/vmw_vsock_virtio_transport_common.ko",
			"net/vmw_vsock/vmw_vsock_virtio_transport.ko",
			"fs/overlayfs/overlay.ko",
		}
	)

	// kernel writes the kernel's modules beneath a lib/modules/<release>, each holding its own path,
	// compressed with zstd when compress, and the modules.builtin listing builtin; omitting the modules omitted.
	kernel := func(t *testing.T, compress bool, omitted ...string) string {
		release := filepath.Join(t.TempDir(), "lib", "modules", "7.0.0-14-generic")
		dir := filepath.Join(release, "kernel")
		listed := ""
		for _, m := range builtin {
			listed += "kernel/" + m + "\n"
		}
		require.NoError(t, os.MkdirAll(release, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(release, "modules.builtin"), []byte(listed), 0644))

		enc, err := zstd.NewWriter(nil)
		require.NoError(t, err)
		defer enc.Close()

		for _, m := range loaded {
			path := filepath.Join(dir, m)
			if slices.Contains(omitted, m) {
				continue
			}
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
			if compress {
				require.NoError(t, os.WriteFile(path+".zst", enc.EncodeAll([]byte(m), nil), 0644))
			} else {
				require.NoError(t, os.WriteFile(path, []byte(m), 0644))
			}
		}
		return dir
	}

	// unpack reads the regular files of a newc cpio archive, in order.
	unpack := func(t *testing.T, archive []byte) (files []File) {
		for len(archive) > 0 {
			field := func(i int) int {
				n, err := strconv.ParseUint(string(archive[6+8*i:14+8*i]), 16, 32)
				require.NoError(t, err)
				return int(n)
			}
			mode, size, namesize := field(1), field(6), field(11)
			name := string(archive[110 : 110+namesize-1])
			if name == "TRAILER!!!" {
				return files
			}
			start := 110 + namesize + len(pad(110+namesize))
			if mode&0o100000 != 0 {
				files = append(files, File{Name: name, Data: archive[start : start+size]})
			}
			archive = archive[start+size+len(pad(size)):]
		}
		return files
	}

	modules := func(t *testing.T, files []File) (names []string, data []string) {
		for _, f := range files {
			if strings.HasPrefix(f.Name, "modules/") {
				names = append(names, f.Name)
				data = append(data, string(f.Data))
			}
		}
		return names, data
	}

	t.Run("loads the modules not built in, in order, after vminit", func(t *testing.T) {
		var (
			out bytes.Buffer
		)

		require.NoError(t, MachineInitramfs(&out, []byte("vminit"), kernel(t, false)))

		files := unpack(t, out.Bytes())
		require.Equal(t, File{Name: "init", Data: []byte("vminit")}, files[0])

		names, data := modules(t, files)
		require.Equal(t, loaded, data)
		require.Equal(t, []string{
			"modules/00.sunrpc.ko",
			"modules/01.grace.ko",
			"modules/02.lockd.ko",
			"modules/03.netfs.ko",
			"modules/04.nfs.ko",
			"modules/05.nfs_acl.ko",
			"modules/06.nfsv3.ko",
			"modules/08.virtiofs.ko",
			"modules/09.vsock.ko",
			"modules/10.vmw_vsock_virtio_transport_common.ko",
			"modules/11.vmw_vsock_virtio_transport.ko",
			"modules/21.overlay.ko",
		}, names)
	})

	t.Run("decompresses modules compressed with zstd", func(t *testing.T) {
		var (
			out bytes.Buffer
		)

		require.NoError(t, MachineInitramfs(&out, []byte("vminit"), kernel(t, true)))

		_, data := modules(t, unpack(t, out.Bytes()))
		require.Equal(t, loaded, data)
	})

	t.Run("fails without a module the kernel does not build in", func(t *testing.T) {
		err := MachineInitramfs(&bytes.Buffer{}, []byte("vminit"), kernel(t, true, "fs/overlayfs/overlay.ko"))
		require.ErrorContains(t, err, "overlay.ko.zst")
	})

	t.Run("fails without the kernel's modules.builtin", func(t *testing.T) {
		dir := kernel(t, false)
		require.NoError(t, os.Remove(filepath.Join(dir, "..", "modules.builtin")))

		err := MachineInitramfs(&bytes.Buffer{}, []byte("vminit"), dir)
		require.ErrorContains(t, err, "modules.builtin")
	})
}
