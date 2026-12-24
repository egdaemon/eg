package shell_test

import (
	"context"
	"strings"
	"testing"
	"time"

	_eg "github.com/egdaemon/eg"
	"github.com/egdaemon/eg/runtime/wasi/shell"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	t.Run("defaults to bash in the module", func(t *testing.T) {
		t.Setenv(_eg.EnvExperimentalGuestShell, "")
		cmd := shell.New("echo hello")
		rec := shell.NewRecorder(&cmd)
		require.NoError(t, shell.Run(t.Context(), cmd))
		require.True(t, strings.HasSuffix(rec.Result(), "bash -c echo hello"), rec.Result())
	})

	t.Run("names the command timeout when it expires", func(t *testing.T) {
		err := shell.Run(t.Context(), shell.New("sleep 1").Timeout(10*time.Millisecond).UnsafeExec(func(ctx context.Context, dir string, environ []string, cmd string, args []string) error {
			<-ctx.Done()
			return ctx.Err()
		}))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "the command exceeded its timeout of 10ms")
	})

	t.Run("names the context deadline when it expires first", func(t *testing.T) {
		ctx, done := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer done()

		err := shell.Run(ctx, shell.New("sleep 1").Timeout(time.Hour).UnsafeExec(func(ctx context.Context, dir string, environ []string, cmd string, args []string) error {
			<-ctx.Done()
			return ctx.Err()
		}))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "the deadline of the context was exceeded")
	})
}
