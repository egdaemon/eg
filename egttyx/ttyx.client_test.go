//go:build linux

package egttyx

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDial(t *testing.T) {
	t.Run("keys, output and size", func(t *testing.T) {
		sock := filepath.Join(t.TempDir(), "h")
		h, err := NewHost(t.Context(), sock, nil)
		if err != nil {
			t.Skip("no pseudo terminal available", err)
		}
		defer h.Close()

		// prints the size of the terminal once it has one, then echoes.
		cmd := exec.Command("sh", "-c", "read line; stty size; cat")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = h.Child(), h.Child(), h.Child()
		require.NoError(t, cmd.Start())
		defer cmd.Process.Kill()

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		conn, err := Dial(ctx, sock)
		require.NoError(t, err)
		defer conn.Close()

		require.NoError(t, conn.Resize(33, 101))
		_, err = conn.Write([]byte("go\nping\n"))
		require.NoError(t, err)

		var seen []byte
		buf := make([]byte, 7) // smaller than a frame, the rest of a frame is kept for the next read.
		for !bytes.Contains(seen, []byte("33 101")) || !bytes.Contains(seen, []byte("ping")) {
			require.NoError(t, ctx.Err())
			n, err := conn.Read(buf)
			require.NoError(t, err)
			seen = append(seen, buf[:n]...)
		}
	})

	t.Run("no host", func(t *testing.T) {
		_, err := Dial(t.Context(), filepath.Join(t.TempDir(), "missing"))
		require.Error(t, err)
	})
}
