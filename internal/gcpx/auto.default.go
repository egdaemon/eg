//go:build !(wasip1 && wasm)

package gcpx

import (
	"context"

	"cloud.google.com/go/auth"
	authcreds "cloud.google.com/go/auth/credentials"
)

// Auto detects the google credentials of the process for the given scopes, outside of a module the ambient
// application default credentials are the credentials of the workload.
func Auto(ctx context.Context, scopes ...string) (*auth.Credentials, error) {
	return authcreds.DetectDefault(&authcreds.DetectOptions{Scopes: scopes})
}
