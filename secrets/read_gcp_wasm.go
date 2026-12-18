//go:build wasip1 && wasm

package secrets

import (
	"context"
	"crypto/tls"
	"net"
	"os"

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
	gcpcreds := option.WithCredentialsJSON(envx.Base64([]byte("{}"), eg.EnvUnsafeGcloudADCB64))
	if os.Getenv(eg.EnvUnsafeGcloudADCB64) == "" {
		if adc, err := gcpx.LoadCredentials(ctx, eg.DefaultRuntimeDirectory(gcpx.Directory)); err == nil && adc != "" {
			gcpcreds = option.WithAuthCredentialsFile(option.ExternalAccount, adc)
		}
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

	return secretmanager.NewClient(ctx, gcpcreds, dialer, tlscreds)
}
