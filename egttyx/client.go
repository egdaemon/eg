package egttyx

import (
	"context"
	"net"
	"sync"
)

// Conn is a client of a Host, for a program that shows the hosted terminal itself, e.g.) in a pane of its own,
// instead of handing it the terminal of the process as Attach does. what is read is the output of the hosted
// terminal, starting with the replay of what was printed before; what is written is typed into it. closing it
// only disconnects, the command being hosted is not told.
type Conn struct {
	conn    net.Conn
	wmu     sync.Mutex // writes and resizes share the connection.
	rmu     sync.Mutex
	pending []byte // the part of a data frame a short read left.
}

// Dial connects to the Host listening at path, see SocketPath.
func Dial(ctx context.Context, path string) (*Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}

	return &Conn{conn: conn}, nil
}

// Read the output of the hosted terminal. it returns io.EOF once the host ends.
func (t *Conn) Read(p []byte) (int, error) {
	t.rmu.Lock()
	defer t.rmu.Unlock()

	for len(t.pending) == 0 {
		kind, payload, err := readFrame(t.conn)
		if err != nil {
			return 0, err
		}

		if kind == frameData {
			t.pending = payload
		}
	}

	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

// Write types p into the hosted terminal.
func (t *Conn) Write(p []byte) (int, error) {
	if err := t.send(frameData, append([]byte(nil), p...)); err != nil {
		return 0, err
	}

	return len(p), nil
}

// Resize tells the host the size of the window the terminal is shown in.
func (t *Conn) Resize(rows, cols uint16) error {
	return t.send(frameResize, encodeSize(rows, cols))
}

// Close disconnects from the host.
func (t *Conn) Close() error {
	return t.conn.Close()
}

func (t *Conn) send(kind byte, payload []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	return writeFrame(t.conn, kind, payload)
}
