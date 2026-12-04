package cmdsecret_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/cmd/cmdsecret"
	"github.com/egdaemon/eg/secrets"
	"github.com/stretchr/testify/require"
)

func TestCmdEnv(t *testing.T) {
	t.Run("no command prints resolved env vars", func(t *testing.T) {
		tmp := t.TempDir()
		uri := "chachasm://p@" + filepath.Join(tmp, "env.chacha")
		require.NoError(t, secrets.Update(t.Context(), uri, bytes.NewReader([]byte("FOO=bar\nBAZ=qux"))))

		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		err := runSecretCLI(t, []string{"secret", "env", "--uri", uri})

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		require.Equal(t, "FOO=bar\nBAZ=qux\n", buf.String())
	})

	t.Run("command runs with secret env vars set", func(t *testing.T) {
		tmp := t.TempDir()
		uri := "chachasm://p@" + filepath.Join(tmp, "env.chacha")
		require.NoError(t, secrets.Update(t.Context(), uri, bytes.NewReader([]byte("EGTEST_SECRET=hello"))))

		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		err := runSecretCLI(t, []string{"secret", "env", "--uri", uri, "printenv", "EGTEST_SECRET"})

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		require.Equal(t, "hello\n", buf.String())
	})

	t.Run("multiple uris are merged", func(t *testing.T) {
		tmp := t.TempDir()
		uri1 := "chachasm://p@" + filepath.Join(tmp, "1.chacha")
		uri2 := "chachasm://p@" + filepath.Join(tmp, "2.chacha")
		require.NoError(t, secrets.Update(t.Context(), uri1, bytes.NewReader([]byte("EGTEST_A=one"))))
		require.NoError(t, secrets.Update(t.Context(), uri2, bytes.NewReader([]byte("EGTEST_B=two"))))

		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		err := runSecretCLI(t, []string{"secret", "env", "--uri", uri1, "--uri", uri2, "printenv", "EGTEST_A", "EGTEST_B"})

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		require.Equal(t, "one\ntwo\n", buf.String())
	})

	t.Run("unix-nano adds the invocation timestamp", func(t *testing.T) {
		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		before := time.Now().UnixNano()
		err := runSecretCLI(t, []string{"secret", "env", "--unix-nano", "printenv", eg.EnvInitiatedUnixNano})
		after := time.Now().UnixNano()

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		ts, err := strconv.ParseInt(strings.TrimSpace(buf.String()), 10, 64)
		require.NoError(t, err)
		require.GreaterOrEqual(t, ts, before)
		require.LessOrEqual(t, ts, after)
	})

	t.Run("timestamp is omitted by default", func(t *testing.T) {
		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		err := runSecretCLI(t, []string{"secret", "env"})

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		require.NotContains(t, buf.String(), eg.EnvInitiatedUnixNano)
	})
}

func TestCmdEnvAdditionalEnvironment(t *testing.T) {
	tmp := t.TempDir()
	uri := "chachasm://p@" + filepath.Join(tmp, "env.chacha")
	require.NoError(t, secrets.Update(t.Context(), uri, bytes.NewReader([]byte("FOO=bar\nBAZ=qux"))))
	t.Setenv("EGTEST_BARE", "fromenv")

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := runSecretCLI(t, []string{"secret", "env", "--uri", uri, "-e", "EXTRA=1", "-e", "EGTEST_BARE", "-e", "FOO=override"})

	w.Close()
	os.Stdout = oldStdout
	require.NoError(t, err)

	var buf bytes.Buffer
	_, err = io.Copy(&buf, r)
	require.NoError(t, err)

	require.Equal(t, "FOO=bar\nBAZ=qux\nEXTRA=1\nEGTEST_BARE=fromenv\nFOO=override\n", buf.String())
}

func TestCmdEnvGracefulShutdown(t *testing.T) {
	t.Run("cancelling the context lets the command finish instead of killing it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		oldStdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w

		time.AfterFunc(100*time.Millisecond, cancel)
		err := cmdsecret.CmdEnv{Cmd: []string{"sh", "-c", "sleep 0.5; echo finished"}}.Run(&cmdopts.Global{Context: ctx})

		w.Close()
		os.Stdout = oldStdout
		require.NoError(t, err)

		var buf bytes.Buffer
		_, err = io.Copy(&buf, r)
		require.NoError(t, err)

		require.Equal(t, "finished\n", buf.String())
	})
}
