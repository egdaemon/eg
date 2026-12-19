//go:build wasip1 && wasm

package eggcp

import (
	"context"
	"net"

	"github.com/egdaemon/wasinet/wasinet"
)

// the net.Dialer of the google libraries is refused within the module, dial through wasinet.
func dialcontext(ctx context.Context, network, addr string) (net.Conn, error) {
	return wasinet.DialContext(ctx, network, addr)
}
