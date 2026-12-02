// Package repositories reads the repositories registered with the control plane.
// the functions take an http client authorized for the compute api, see authn.New.
package repositories

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/jsonx"
)

func endpoint() string {
	return fmt.Sprintf("%s/repositories", eg.EnvAPIHostDefault())
}

// Search a single page of the account's repositories. the response's next carries the offset of the following
// page, zero once there are no more pages.
func Search(ctx context.Context, c *http.Client, req *SearchRequest) (_ *SearchResponse, err error) {
	var (
		out SearchResponse
		q   = url.Values{
			"query":   {req.GetQuery()},
			"vcs_uri": {req.GetVcsUri()},
			"offset":  {strconv.FormatUint(req.GetOffset(), 10)},
			"limit":   {strconv.FormatUint(req.GetLimit(), 10)},
		}
	)

	httpreq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint()+"/?"+q.Encode(), nil)
	if err != nil {
		return nil, errorsx.Wrap(err, "unable to create request")
	}

	resp, err := httpx.AsError(c.Do(httpreq))
	defer func() { errorsx.Log(httpx.AutoClose(resp)) }()
	if err != nil {
		return nil, errorsx.Wrap(err, "unable to search repositories")
	}

	if err = jsonx.UnmarshalRead(resp.Body, &out); err != nil {
		return nil, errorsx.Wrap(err, "unable to decode response")
	}

	return &out, nil
}
