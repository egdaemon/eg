//go:build !(wasip1 && wasm)

package eggcp

import (
	"context"
	"net"
)

func dialcontext(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}
