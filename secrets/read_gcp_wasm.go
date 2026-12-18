//go:build wasip1 && wasm

package secrets

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"time"

	authcreds "cloud.google.com/go/auth/credentials"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/gcpx"
	"github.com/egdaemon/wasinet/wasinet"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func newgcpclient(ctx context.Context) (*secretmanager.Client, error) {
	// prefer the credentials provided by the agent, see eg.EnvUnsafeGcloudADCB64. when there are none the credentials
	// issued to the workload by its runner (workload identity) are used, they live in the runtime directory which the
	// module has mounted. the identity token is rewritten on each call so long running workloads pick up the refreshed token.
	// the token exchanges (oauth2, sts, impersonation) are made by the credentials with an http client of their own, the
	// stock transport of the google libraries dials with net.Dialer which is refused within the module. dial through wasinet.
	detect := &authcreds.DetectOptions{
		Scopes:          []string{"https://www.googleapis.com/auth/cloud-platform"},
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
		if adc, err := gcpx.LoadCredentials(ctx, eg.DefaultRuntimeDirectory(gcpx.Directory)); err == nil && adc != "" {
			detect.CredentialsJSON = nil
			detect.CredentialsFile = adc
		}
	}

	gcpcreds, err := authcreds.DetectDefault(detect)
	if err != nil {
		return nil, err
	}

	tlscreds := option.WithGRPCDialOption(
		grpc.WithTransportCredentials(
			credentials.NewTLS(&tls.Config{
				InsecureSkipVerify: true,
			}),
		),
	)

	dialer := option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
		return wasinet.DialContext(ctx, "tcp", addr)
	}))

	return secretmanager.NewClient(ctx, option.WithAuthCredentials(gcpcreds), dialer, tlscreds)
}
