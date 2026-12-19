package eggcp

import (
	"context"
	"net/http"
	"time"

	"golang.org/x/net/http2"
	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"
)

// idle is how long an http/2 connection may be silent before it is pinged, and dropped when the ping fails.
// the google libraries default to 31s which stalls large uploads on connections that went bad while idle.
const idle = 15 * time.Second

// Client returns an http client authenticated with the google credentials of the workload for the given scopes,
// see Auto, for apis without a grpc client library, i.e.)
//
//	client, err := eggcp.Client(ctx, androidpublisher.AndroidpublisherScope)
//	androidpublisher.NewService(ctx, option.WithHTTPClient(client))
//
// the client dials through the network of the module and prunes idle http/2 connections after 15s, it cannot be
// done by tuning http.DefaultTransport: the google libraries clone it and reconfigure the clone with their own 31s.
func Client(ctx context.Context, scopes ...string) (*http.Client, error) {
	creds, err := Auto(ctx, scopes...)
	if err != nil {
		return nil, err
	}

	bt := &http.Transport{DialContext: dialcontext}

	// http2.ConfigureTransports is required to get a handle to the embedded *http2.Transport
	// so ReadIdleTimeout can be set at all.
	h2t, err := http2.ConfigureTransports(bt)
	if err != nil {
		return nil, err
	}
	h2t.ReadIdleTimeout = idle

	// by supplying the base round tripper the google libraries do not build, and reconfigure, their own.
	rt, err := htransport.NewTransport(ctx, bt, option.WithAuthCredentials(creds))
	if err != nil {
		return nil, err
	}

	return &http.Client{Transport: rt}, nil
}
