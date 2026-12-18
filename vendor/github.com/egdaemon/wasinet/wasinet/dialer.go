package wasinet

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/egdaemon/wasinet/wasinet/ffierrors"
	"github.com/egdaemon/wasinet/wasinet/internal/errorsx"
	"github.com/egdaemon/wasinet/wasinet/stdlib/wasip1net"
	"github.com/egdaemon/wasinet/wasinet/stdlib/wasip1syscall"
	"github.com/egdaemon/wasinet/wasinet/wasipoll"
)

// Dialer is a type similar to net.Dialer but it uses the dial functions defined
// in this package instead of those from the standard library.
//
// For details about the configuration, see: https://pkg.go.dev/net#Dialer
//
// Note that depending on the WebAssembly runtime being employed, certain
// functionalities of the Dialer may not be available.
type Dialer struct {
	Timeout        time.Duration
	Deadline       time.Time
	LocalAddr      net.Addr
	DualStack      bool
	FallbackDelay  time.Duration
	Resolver       *net.Resolver   // ignored
	Cancel         <-chan struct{} // ignored
	Control        func(network, address string, c syscall.RawConn) error
	ControlContext func(ctx context.Context, network, address string, c syscall.RawConn) error
}

func (d *Dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	timeout := d.Timeout
	if !d.Deadline.IsZero() {
		dl := max(0, time.Until(d.Deadline))
		timeout = min(max(d.Timeout, dl), dl)
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if d.LocalAddr != nil {
		log.Println("wasip1.Dialer: LocalAddr not yet supported on GOOS=wasip1")
	}
	if d.Resolver != nil {
		log.Println("wasip1.Dialer: Resolver ignored because it is not supported on GOOS=wasip1")
	}
	if d.Cancel != nil {
		log.Println("wasip1.Dialer: Cancel channel not implemented on GOOS=wasip1")
	}
	if d.Control != nil {
		log.Println("wasip1.Dialer: Control function not yet supported on GOOS=wasip1")
	}
	if d.ControlContext != nil {
		log.Println("wasip1.Dialer: ControlContext function not yet supported on GOOS=wasip1")
	}
	// TOOD:
	// - use LocalAddr to bind to a socket prior to establishing the connection
	// - use Control and ControlContext functions
	// - emulate the Cancel channel with context.Context
	return dialContext(ctx, network, address, max(d.FallbackDelay, 300*time.Millisecond))
}

// Dial connects to the address on the named network.
func Dial(network, address string) (net.Conn, error) {
	return DialContext(context.Background(), network, address)
}

// DialContext is a variant of Dial that accepts a context.
func DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return dialContext(ctx, network, address, 300*time.Millisecond)
}

// dialContext resolves the address and dials it. For the "tcp" network with
// addresses from both families the families are raced (see dialParallel) after
// fallbackDelay; a negative delay disables the race.
// Otherwise addresses are tried in order, each bounded to a slice of the
// remaining time.
func dialContext(ctx context.Context, network, address string, fallbackDelay time.Duration) (net.Conn, error) {
	addrs, err := wasip1syscall.LookupAddress(ctx, opdial, network, address)
	if err != nil {
		return nil, netOpErr(opdial, unresolvedaddr(network, address), err)
	}

	var conn net.Conn
	if primaries, fallbacks := partitionAddrs(addrs); network == "tcp" && fallbackDelay >= 0 && len(fallbacks) > 0 {
		conn, err = dialParallel(ctx, primaries, fallbacks, fallbackDelay)
	} else {
		conn, err = dialSerial(ctx, addrs)
	}
	if err != nil {
		return nil, netOpErr(opdial, unresolvedaddr(network, address), err)
	}

	return conn, nil
}

// partitionAddrs splits addrs into primaries (the first address and every
// address of the same family) and fallbacks (the other family).
func partitionAddrs(addrs []net.Addr) (primaries, fallbacks []net.Addr) {
	isIPv4 := func(addr net.Addr) bool {
		switch a := addr.(type) {
		case *net.TCPAddr:
			return a.IP.To4() != nil
		case *net.UDPAddr:
			return a.IP.To4() != nil
		case *net.IPAddr:
			return a.IP.To4() != nil
		default:
			return false
		}
	}

	if len(addrs) == 0 {
		return nil, nil
	}

	primaryIPv4 := isIPv4(addrs[0])
	for _, addr := range addrs {
		if isIPv4(addr) == primaryIPv4 {
			primaries = append(primaries, addr)
			continue
		}
		fallbacks = append(fallbacks, addr)
	}

	return primaries, fallbacks
}

// dialSerial tries the addresses in order, giving each an equal share of the time
// remaining (with a 2s floor) so a single unreachable address cannot consume the
// whole dial budget.
func dialSerial(ctx context.Context, addrs []net.Addr) (net.Conn, error) {
	const minimum = 2 * time.Second

	var firstErr error

	for i, addr := range addrs {
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		default:
		}

		dialCtx, cancel := ctx, context.CancelFunc(func() {})
		if deadline, ok := ctx.Deadline(); ok {
			now := time.Now()
			remaining := deadline.Sub(now)
			if remaining <= 0 {
				return nil, errorsx.Compact(firstErr, context.DeadlineExceeded)
			}

			share := remaining / time.Duration(len(addrs)-i)
			if share < minimum {
				share = min(remaining, minimum)
			}

			if share < remaining {
				dialCtx, cancel = context.WithTimeout(ctx, share)
			}
		}

		conn, err := dialAddr(dialCtx, addr)
		cancel()
		if err == nil {
			return conn, nil
		}

		if firstErr == nil {
			firstErr = err
		}
	}

	if firstErr == nil {
		firstErr = errors.New("no addresses to dial")
	}

	return nil, firstErr
}

// dialParallel races the primary family against the fallback family, the same
// way the net package does: at most two racers, the fallback starting after
// delay or as soon as the primary fails. The first success wins and the loser
// is closed; when both fail the primary's error is returned.
func dialParallel(ctx context.Context, primaries, fallbacks []net.Addr, delay time.Duration) (net.Conn, error) {
	if len(fallbacks) == 0 {
		return dialSerial(ctx, primaries)
	}

	returned := make(chan struct{})
	defer close(returned)

	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
		done    bool
	}
	results := make(chan dialResult) // unbuffered

	race := func(ctx context.Context, primary bool) {
		addrs := primaries
		if !primary {
			addrs = fallbacks
		}

		conn, err := dialSerial(ctx, addrs)
		select {
		case results <- dialResult{conn: conn, err: err, primary: primary, done: true}:
		case <-returned:
			if conn != nil {
				_ = conn.Close() // lost the race.
			}
		}
	}

	var primary, fallback dialResult

	primaryCtx, primaryCancel := context.WithCancel(ctx)
	defer primaryCancel()
	go race(primaryCtx, true)

	fallbackTimer := time.NewTimer(delay)
	defer fallbackTimer.Stop()

	var fallbackCancel context.CancelFunc
	defer func() {
		if fallbackCancel != nil {
			fallbackCancel()
		}
	}()

	startFallback := func() {
		var fallbackCtx context.Context
		fallbackCtx, fallbackCancel = context.WithCancel(ctx)
		go race(fallbackCtx, false)
	}

	for {
		select {
		case <-fallbackTimer.C:
			startFallback()

		case res := <-results:
			if res.err == nil {
				return res.conn, nil
			}

			if res.primary {
				primary = res
			} else {
				fallback = res
			}

			if primary.done && fallback.done {
				return nil, primary.err
			}

			if res.primary && fallbackCancel == nil {
				// primary failed before the delay elapsed: start the fallback now.
				fallbackTimer.Stop()
				startFallback()
			}
		}
	}
}

func dialAddr(ctx context.Context, addr net.Addr) (_ net.Conn, err error) {
	defer func() {
		if err == nil {
			return
		}
	}()

	af := wasip1syscall.NetaddrAFFamily(addr)
	sotype, err := socketType(addr)
	if err != nil {
		return nil, err
	}

	fd, err := wasip1syscall.Socket(af, sotype, netaddrproto(addr))
	if err != nil {
		return nil, err
	}
	defer func() {
		if fd >= 0 {
			syscall.Close(fd)
		}
	}()

	if sotype == syscall.SOCK_DGRAM && af != syscall.AF_UNIX {
		if err := wasip1syscall.SetSockoptBroadcast(fd); err != nil {
			return nil, err
		}
	}

	caddr, err := wasip1syscall.NetaddrToRaw(af, sotype, addr)
	if err != nil {
		return nil, err
	}

	var inProgress bool
	if err := wasip1syscall.Connect(fd, caddr); err != nil {
		switch errno := ffierrors.Errno(err); errno {
		case syscall.EINPROGRESS:
			inProgress = true
		default:
			return nil, errno
		}
	}

	if sotype == syscall.SOCK_DGRAM {
		defer func() {
			fd = -1 // now the *netFD owns the file descriptor
		}()

		return wasip1net.Conn(af, sotype, wasip1net.Socket(uintptr(fd)))
	}

	sysfd := fd
	sconn := wasip1net.Socket(uintptr(fd))
	fd = -1 // now the sconn owns the file descriptor
	defer func() {
		if err == nil {
			return
		}

		_ = sconn.Close()
	}()

	if !inProgress {
		return wasip1net.Conn(af, sotype, sconn)
	}

	// wait for the connect to finish. each wait is sliced so a cancelled context is noticed.
	timeout := 3 * wasipoll.Frequency
	deadline, hasdeadline := ctx.Deadline()

	for {
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}

		value, err := wasip1syscall.GetSockoptInt(sysfd, SOL_SOCKET, wasip1syscall.SO_ERROR)
		if err != nil {
			return nil, os.NewSyscallError("connect", err)
		}

		switch errno := syscall.Errno(value); errno {
		case 0:
			// the host can report no error before the connection is established, confirm it.
			if _, err := wasip1syscall.Getpeername(sysfd); err == nil {
				return wasip1net.Conn(af, sotype, sconn)
			}
		case syscall.EINPROGRESS, syscall.EINTR:
		case syscall.EISCONN:
			return wasip1net.Conn(af, sotype, sconn)
		default:
			return nil, os.NewSyscallError("connect", errno)
		}

		if hasdeadline {
			timeout = time.Until(deadline)
		}

		if err := wasipoll.Wait(timeout, sysfd, wasipoll.Write); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, os.NewSyscallError("connect", err)
		}
	}
}
