//go:build wasip1 && wasm

package gcpx

import (
	"context"
	"net"
	"net/http"
	"os"
	"time"

	"cloud.google.com/go/auth"
	authcreds "cloud.google.com/go/auth/credentials"
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/wasinet/wasinet"
)

// Auto detects the google credentials of the workload for the given scopes. the credentials provided by the agent,
// see eg.EnvUnsafeGcloudADCB64, are preferred. when there are none the credentials issued to the workload by its
// runner (workload identity) are used, they live in the runtime directory which the module has mounted. the identity
// token is rewritten on each call so long running workloads pick up the refreshed token.
//
// the token exchanges (oauth2, sts, impersonation) are made by the credentials with an http client of their own, the
// stock transport of the google libraries dials with net.Dialer which is refused within the module. dial through wasinet.
func Auto(ctx context.Context, scopes ...string) (*auth.Credentials, error) {
	detect := &authcreds.DetectOptions{
		Scopes:          scopes,
		CredentialsJSON: envx.Base64([]byte("{}"), eg.EnvUnsafeGcloudADCB64),
		Client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					return (&wasinet.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, addr)
				},
				ForceAttemptHTTP2:   true,
				MaxIdleConns:        10,
				IdleConnTimeout:     30 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		},
	}

	if os.Getenv(eg.EnvUnsafeGcloudADCB64) == "" {
		if adc, err := LoadCredentials(ctx, eg.DefaultRuntimeDirectory(Directory)); err == nil && adc != "" {
			detect.CredentialsJSON = nil
			detect.CredentialsFile = adc
		}
	}

	return authcreds.DetectDefault(detect)
}
