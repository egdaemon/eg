package repositories_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/repositories"
	"github.com/stretchr/testify/require"
)

func TestSearch(t *testing.T) {
	t.Run("should send the filters and decode the repositories", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "/repositories/", r.URL.Path)
			require.Equal(t, "git@github.com:retrovibed/deeppool.git", r.URL.Query().Get("vcs_uri"))
			require.Equal(t, "100", r.URL.Query().Get("limit"))
			fmt.Fprint(w, `{"next":{"offset":"0","limit":"100"},"items":[{"id":"r1","account_id":"a1","vcs_uri":"git@github.com:retrovibed/deeppool.git","allow_shared":true}]}`)
		}))
		defer srv.Close()

		c := &http.Client{Transport: httpx.RewriteHostTransport(errorsx.Must(url.Parse(srv.URL)), nil)}

		page, err := repositories.Search(t.Context(), c, &repositories.SearchRequest{VcsUri: "git@github.com:retrovibed/deeppool.git", Limit: 100})
		require.NoError(t, err)
		require.Len(t, page.GetItems(), 1)
		require.Equal(t, "a1", page.GetItems()[0].GetAccountId())
		require.True(t, page.GetItems()[0].GetAllowShared())
	})

	t.Run("should report a failed request", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		c := &http.Client{Transport: httpx.RewriteHostTransport(errorsx.Must(url.Parse(srv.URL)), nil)}

		_, err := repositories.Search(t.Context(), c, &repositories.SearchRequest{Limit: 100})
		require.Error(t, err)
	})
}
