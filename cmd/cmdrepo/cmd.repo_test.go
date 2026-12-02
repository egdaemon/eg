package cmdrepo

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egdaemon/eg/authn"
	"github.com/egdaemon/eg/cmd/cmdidentity"
	"github.com/egdaemon/eg/cmd/cmdopts"
	"github.com/egdaemon/eg/identity"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/httpx"
	"github.com/egdaemon/eg/internal/sshx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/stretchr/testify/require"
)

const (
	oneprofile  = `{"profiles":[{"token":"t1","profile":{"id":"profile-1","display":"dave","account_id":"acct-001"},"account":{"id":"acct-001"}}]}`
	twoprofiles = `{"profiles":[{"token":"t1","profile":{"id":"profile-1","display":"dave","account_id":"acct-001"},"account":{"id":"acct-001"}},{"token":"t2","profile":{"id":"profile-2","display":"erin","account_id":"acct-002"},"account":{"id":"acct-002"}}]}`
	vcsuri      = "git@github.com:u/r.git"
)

func TestWhoami(t *testing.T) {
	t.Run("single profile is the account", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, oneprofile) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), vcsuri)
		require.Contains(t, logged.String(), "account acct-001\n")
		require.Contains(t, logged.String(), " - dave - SHA256:")
	})

	t.Run("explicit account is reported with its profile", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		// the server narrows the profiles to the requested account.
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"profiles":[{"token":"t2","profile":{"id":"profile-2","display":"erin","account_id":"acct-002"},"account":{"id":"acct-002"}}]}`)
		})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context(), AccountID: "acct-002"}, tlsc, ident))
		require.Contains(t, logged.String(), "account acct-002\n")
	})

	t.Run("reports the settings of the repository", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"profiles":[{"token":"t1","profile":{"id":"profile-1","display":"jatone","account_id":"acct-001"},"account":{"id":"acct-001","description":"EG Technologies"}}]}`)
		})
		mux.HandleFunc("/authn/current", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"token":"session"}`) })
		mux.HandleFunc("/c/authz/", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"token":{"expires":%d,"bearer":"bearer"}}`, time.Now().Add(time.Hour).UnixMilli())
		})
		mux.HandleFunc("/repositories/", func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, vcsuri, r.URL.Query().Get("vcs_uri"))
			fmt.Fprint(w, `{"next":{"offset":"0","limit":"100"},"items":[{"id":"r1","account_id":"acct-001","vcs_uri":"git@github.com:u/r.git","allow_shared":true,"os":"linux","arch":"amd64","cores":"8","memory":"8589934592"}]}`)
		})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), " - jatone - SHA256:")
		require.Contains(t, logged.String(), vcsuri+" - compute shared\n")
		require.Contains(t, logged.String(), "account acct-001 - EG Technologies\n")
		require.Contains(t, logged.String(), "default workload cores 8 memory 8g vram 0\n")
		require.NotContains(t, logged.String(), "unable to read the repository settings")
	})

	t.Run("reports a repository that does not allow shared compute as private", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"profiles":[{"token":"t1","profile":{"id":"profile-1","display":"jatone","account_id":"acct-001"},"account":{"id":"acct-001","description":"EG Technologies"}}]}`)
		})
		mux.HandleFunc("/authn/current", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"token":"session"}`) })
		mux.HandleFunc("/c/authz/", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"token":{"expires":%d,"bearer":"bearer"}}`, time.Now().Add(time.Hour).UnixMilli())
		})
		mux.HandleFunc("/repositories/", func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, vcsuri, r.URL.Query().Get("vcs_uri"))
			fmt.Fprint(w, `{"next":{"offset":"0","limit":"100"},"items":[{"id":"r1","account_id":"acct-001","vcs_uri":"git@github.com:u/r.git","allow_shared":false,"os":"linux","arch":"amd64","cores":"8","memory":"8589934592"}]}`)
		})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), " - jatone - SHA256:")
		require.Contains(t, logged.String(), vcsuri+" - compute private\n")
		require.Contains(t, logged.String(), "account acct-001 - EG Technologies\n")
		require.Contains(t, logged.String(), "default workload cores 8 memory 8g vram 0\n")
		require.NotContains(t, logged.String(), "unable to read the repository settings")
	})

	t.Run("an unreadable repository does not fail whoami", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, oneprofile) })
		mux.HandleFunc("/repositories/", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), "unable to read the repository settings")
		require.Contains(t, logged.String(), "account acct-001\n")
		require.NotContains(t, logged.String(), "default workload")
	})

	t.Run("ambiguous accounts are listed as candidates", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, twoprofiles) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := Whoami{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), "account ambiguous, candidates:")
		require.Contains(t, logged.String(), "profile acct-001 - dave")
		require.Contains(t, logged.String(), "profile acct-002 - erin")
	})
}

func TestDefaultAccount(t *testing.T) {
	t.Run("requires a repository", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, oneprofile) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := DefaultAccount{SSHKeyPath: sshkey}

		err := cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident)
		require.ErrorContains(t, err, "unable to detect the repository")
	})

	t.Run("an associated account id is remembered for the repository", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, twoprofiles) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := DefaultAccount{SSHKeyPath: sshkey, ID: "acct-002"}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), "account acct-002 will be used for "+vcsuri)

		signer, err := sshx.AutoCached(sshx.NewKeyGen(), sshkey)
		require.NoError(t, err)
		db, err := ident.Store()
		require.NoError(t, err)
		defer db.Close()

		found := identity.RepoIdentitySearch(t.Context(), db, identity.Remembered(t.Context(), signer).Where(identity.QueryVCSURI(vcsuri)).Where(identity.QueryDefault()))
		defer found.Close()
		require.True(t, found.Next())
		var remembered identity.RepoIdentity
		require.NoError(t, found.Scan(&remembered))
		require.Equal(t, "acct-002", remembered.AccountID)
	})

	t.Run("an account the key is not associated with is rejected", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, twoprofiles) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		cmd := DefaultAccount{SSHKeyPath: sshkey, ID: "acct-999"}
		cmd.VcsURI = vcsuri

		err := cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident)
		require.ErrorContains(t, err, "is not associated with account acct-999")
	})

	t.Run("detection ignores the remembered account", func(t *testing.T) {
		t.Setenv(userx.EnvCacheDirectory, t.TempDir())
		t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
		t.Setenv("EG_SESSION_TOKEN", "refresh")

		mux := http.NewServeMux()
		mux.HandleFunc("/oauth2/ssh/token", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"access_token":"access","token_type":"BEARER","refresh_token":"refresh","expires_in":3600}`)
		})
		mux.HandleFunc("/authn/s/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
		mux.HandleFunc("/authn/ssh", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, oneprofile) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)

		dst := errorsx.Must(url.Parse(srv.URL))
		tlsc := &cmdopts.TLSConfig{Wrap: func(client *http.Client) *http.Client {
			client.Transport = httpx.RewriteHostTransport(dst, client.Transport)
			return client
		}}

		var logged bytes.Buffer
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		// the chooser must never be reached, the tests are not interactive.
		ident := cmdidentity.New(t.Context(), "", "", func([]*authn.Authn) (*authn.Authn, error) {
			t.Fatal("unexpected chooser invocation")
			return nil, nil
		})
		sshkey := filepath.Join(t.TempDir(), "sshkey")

		signer, err := sshx.AutoCached(sshx.NewKeyGen(), sshkey)
		require.NoError(t, err)
		db, err := ident.Store()
		require.NoError(t, err)
		require.NoError(t, identity.Remember(t.Context(), db, signer, vcsuri, &authn.Identity{}, &authn.Authn{Account: &authn.Account{Id: "remembered"}, Profile: &authn.Profile{Id: "profile-remembered", AccountId: "remembered"}}, true))
		require.NoError(t, db.Close())

		cmd := DefaultAccount{SSHKeyPath: sshkey}
		cmd.VcsURI = vcsuri

		require.NoError(t, cmd.Run(&cmdopts.Global{Context: t.Context()}, tlsc, ident))
		require.Contains(t, logged.String(), "account acct-001 - cached - will be used for "+vcsuri)
	})
}
