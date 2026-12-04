package egttyx

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"

	xterm "golang.org/x/term"
)

// ErrNoTerminal is returned by Attach when there is no terminal to show the session on.
var ErrNoTerminal = errors.New("attaching needs stdin and stdout to be a terminal")

// Attach connects the terminal of this process to the Host listening at path: its output is shown, with what was printed
// before as a replay, and key presses are sent to it. it returns nil when the host ends, or the context is done, and leaving
// is only a disconnect: the command being hosted is not told.
func Attach(ctx context.Context, path string) error {
	return attach(ctx, path, stdin(), os.Stdout)
}

func attach(ctx context.Context, path string, in, out *os.File) error {
	if !isterminal(in) || !isterminal(out) {
		return ErrNoTerminal
	}

	conn, err := Dial(ctx, path)
	if err != nil {
		return err
	}
	defer conn.Close()

	restore, err := Raw(in)
	if err != nil {
		return err
	}
	defer restore()

	size := func() {
		if cols, rows, err := xterm.GetSize(int(in.Fd())); err == nil && rows > 0 && cols > 0 {
			_ = conn.Resize(uint16(rows), uint16(cols))
		}
	}

	size()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	if sig, ok := sigwinch(); ok {
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, sig)
		defer signal.Stop(winch)

		go func() {
			for {
				select {
				case <-winch:
					size()
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	go func() {
		// key presses are copied as they come, a write failing means the host is gone.
		_, _ = io.Copy(conn, in)
	}()

	if _, err = io.Copy(out, conn); err != nil && (ctx.Err() != nil || errors.Is(err, net.ErrClosed)) {
		return nil
	}

	return err
}
