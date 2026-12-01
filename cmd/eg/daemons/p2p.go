package daemons

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/cryptox"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/libp2px"
	"github.com/egdaemon/eg/internal/netx"
	"github.com/egdaemon/eg/p2pwebrtc"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/gologshim"

	dht "github.com/libp2p/go-libp2p-kad-dht"

	rhost "github.com/libp2p/go-libp2p/p2p/host/routed"

	logging "github.com/ipfs/go-log/v2"

	ds "github.com/ipfs/go-datastore"
	dsync "github.com/ipfs/go-datastore/sync"
)

// go-libp2p logs through slog (gologshim), route it through go-log so its subsystems are
// controlled by the same levels as the rest of libp2p, see SetAllLoggers in P2PProxyGated.
// it must happen before the first log line, the handler is resolved on first use.
func init() {
	gologshim.SetDefaultHandler(logging.SlogHandler())
}

// webrtcDebug logs the webrtc transports at debug level: the libp2p transport, the udp mux that demultiplexes
// webrtc-direct by ice ufrag, and pion (ice, stun, dtls, sctp). pion reports every failure at debug.
func webrtcDebug() {
	for _, subsystem := range []string{"webrtc-transport", "webrtc-transport-pion", "webrtc-udpmux"} {
		if err := logging.SetLogLevel(subsystem, "debug"); err != nil {
			log.Println("unable to enable webrtc debug logging", subsystem, err)
		}
	}
}

// P2PProxy creates the p2p host that proxies incoming streams to the local http listener.
func P2PProxy(ctx context.Context, seed []byte, httpl net.Listener) (zero host.Host, err error) {
	return P2PProxyGated(ctx, seed, httpl, nil)
}

// P2PProxyGated is P2PProxy that consults the gate for every incoming proxy stream,
// a nil gate allows every stream.
func P2PProxyGated(ctx context.Context, seed []byte, httpl net.Listener, gate Gate) (zero host.Host, err error) {
	logging.SetAllLoggers(logging.LevelError)
	if envx.Boolean(false, eg.EnvP2PWebRTCDebug) {
		webrtcDebug()
	}
	priv, _, err := crypto.GenerateEd25519Key(cryptox.NewChaCha8(seed))
	if err != nil {
		return zero, errorsx.Wrap(err, "unable to generate p2p credentials")
	}

	listen := []string{
		"/ip4/0.0.0.0/tcp/0",
		"/ip6/::/tcp/0",
		"/ip4/0.0.0.0/udp/0/quic-v1",
		"/ip6/::/udp/0/quic-v1",
	}

	// development only: browsers can dial webrtc-direct without a relay. DefaultTransports includes the transport.
	if port := envx.Int(0, eg.EnvP2PWebRTCDirect); port > 0 {
		listen = append(listen, fmt.Sprintf("/ip4/0.0.0.0/udp/%d/webrtc-direct", port), fmt.Sprintf("/ip6/::/udp/%d/webrtc-direct", port))
	}

	self := errorsx.Must(libp2p.New(
		libp2p.ListenAddrStrings(listen...),
		libp2p.Identity(priv),
		libp2p.DefaultTransports,
		libp2p.DefaultMuxers,
		libp2p.DefaultSecurity,
		libp2p.NATPortMap(),
		libp2p.EnableNATService(),
		libp2p.EnableAutoNATv2(),
		libp2p.EnableRelay(),
		libp2p.EnableHolePunching(),
		// advertise <relay>/p2p-circuit/webrtc next to every relayed address.
		libp2p.AddrsFactory(p2pwebrtc.AddrsFactory(nil)),
	))

	// browsers reach the runner through its relay reservation and upgrade to a direct webrtc
	// connection (/p2p-circuit/webrtc), the relay only carries the signaling.
	if _, err = p2pwebrtc.Add(self, p2pwebrtc.WithSTUN(p2pwebrtc.DefaultSTUNServers...)); err != nil {
		return zero, errorsx.Wrap(err, "unable to enable the webrtc transport")
	}

	// Construct a datastore (needed by the DHT). This is just a simple, in-memory thread-safe datastore.
	dstore := dsync.MutexWrap(ds.NewMapDatastore())

	// Make the DHT
	ldht, err := dht.New(self, dht.Datastore(dstore), dht.Mode(dht.ModeClient))
	if err != nil {
		return nil, errorsx.Wrap(err, "unable to setup dht")
	}

	// Make the routed host
	p2p := rhost.Wrap(self, ldht)

	if err = ldht.Bootstrap(ctx); err != nil {
		log.Fatalln(err)
	}

	// go timex.Every(10*time.Minute, func() {
	// 	libp2px.SampledPeers(p2p)
	// })

	// Set a stream handler on host A. /echo/1.0.0 is
	// a user-defined protocol name.
	p2p.SetStreamHandler("/echo/1.0.0", func(s network.Stream) {
		log.Println("listener received new stream from", s.Conn().RemotePeer())
		defer s.Close()
		var buf [1024]byte
		if _, err = io.CopyBuffer(s, s, buf[:]); err != nil {
			s.Reset()
			return
		}
	})

	p2p.SetStreamHandler("/egdaemon/proxy", func(s network.Stream) {
		log.Println("received new stream from", s.Conn().RemotePeer())
		defer s.Close()

		if gate != nil && !gate.Allow(ctx, s.Conn().RemotePeer(), s.Conn().RemoteMultiaddr()) {
			log.Println("rejecting stream from disabled peer", s.Conn().RemotePeer())
			s.Reset()
			return
		}

		dstaddr := httpl.Addr()
		dst, err := net.Dial(dstaddr.Network(), dstaddr.String())
		if err != nil {
			log.Println("unable to dial destination", dstaddr.Network(), dstaddr.String(), err)
			return
		}
		defer dst.Close()

		if err = netx.Proxy(ctx, s, dst); err != nil {
			log.Println("proxy ended", s.Conn().RemotePeer(), err)
			return
		}
	})

	// go libp2px.DebugEvents(p2p)
	log.Println("p2p identity", p2p.ID(), libp2px.Address(p2p))
	log.Println("p2p addresses", p2p.Addrs())

	return p2p, nil
}
