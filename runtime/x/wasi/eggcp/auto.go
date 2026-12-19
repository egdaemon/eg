package eggcp

import (
	"context"

	"cloud.google.com/go/auth"
	"github.com/egdaemon/eg/internal/gcpx"
)

// Auto detects the google credentials of the workload for the given scopes: the credentials provided by the agent
// (eg compute local --gcp-auto) are preferred, otherwise the credentials the runner issued to the workload
// (workload identity) are used. the result is for the google client libraries, i.e.)
//
//	creds, err := eggcp.Auto(ctx, androidpublisher.AndroidpublisherScope)
//	option.WithAuthCredentials(creds)
//
// see Client for an http client which also dials through the module's network.
func Auto(ctx context.Context, scopes ...string) (*auth.Credentials, error) {
	return gcpx.Auto(ctx, scopes...)
}
