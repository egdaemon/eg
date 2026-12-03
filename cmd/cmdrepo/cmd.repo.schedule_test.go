package cmdrepo

import (
	"bytes"
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/egdaemon/eg/schedules"
	"github.com/stretchr/testify/require"
)

func TestSchedule(t *testing.T) {
	t.Run("ls", func(t *testing.T) {
		t.Run("follows the pages and returns every schedule", func(t *testing.T) {
			var offsets []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				offsets = append(offsets, r.URL.Query().Get("offset"))
				require.Equal(t, "nightly", r.URL.Query().Get("query"))
				require.Equal(t, "https://example.com/r.git", r.URL.Query().Get("vcs_uri"))
				if r.URL.Query().Get("offset") == "0" {
					_, _ = w.Write([]byte(`{"next":{"offset":"1","limit":"100"},"items":[{"id":"a","description":"first"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"next":{"offset":"0","limit":"100"},"items":[{"id":"b"}]}`))
			}))
			defer srv.Close()

			tr := srv.Client().Transport.(*http.Transport)
			tr.TLSClientConfig.InsecureSkipVerify = true
			tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}

			cmd := ScheduleLs{Query: "nightly", Limit: 100}
			cmd.VcsURI = "https://example.com/r.git"

			items, err := cmd.list(t.Context(), srv.Client())
			require.NoError(t, err)
			require.Len(t, items, 2)
			require.Equal(t, "a", items[0].GetId())
			require.Equal(t, "b", items[1].GetId())
			require.Equal(t, []string{"0", "1"}, offsets)
		})
	})

	t.Run("render", func(t *testing.T) {
		t.Run("renders the count, headers and values", func(t *testing.T) {
			out := renderSchedules(
				&schedules.Schedule{Id: "a", Description: "nightly build", Entry: "build", Cron: "0 3 * * *", Os: "linux", Arch: "amd64", PausedAt: "infinity"},
				&schedules.Schedule{Id: "b", PausedAt: "2000-01-01T00:00:00Z"},
			)

			require.Contains(t, out, "schedules: 2")
			require.Contains(t, out, "NEXT RUN")
			require.Contains(t, out, "nightly build")
			require.Contains(t, out, "0 3 * * *")
			require.Contains(t, out, "linux/amd64")
			require.Contains(t, out, "⏱")
			require.Contains(t, out, "⏸")
		})
	})

	t.Run("rm", func(t *testing.T) {
		t.Run("removes each schedule and reports the ones that do not exist", func(t *testing.T) {
			var deleted []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, http.MethodDelete, r.Method)
				deleted = append(deleted, r.URL.Path)
				if r.URL.Path == "/r/schedule/missing" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			tr := srv.Client().Transport.(*http.Transport)
			tr.TLSClientConfig.InsecureSkipVerify = true
			tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}

			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			require.NoError(t, ScheduleRm{IDs: []string{"a", "missing", "b"}}.remove(t.Context(), srv.Client()))
			require.Equal(t, []string{"/r/schedule/a", "/r/schedule/missing", "/r/schedule/b"}, deleted)
			require.Contains(t, logged.String(), "removed a")
			require.Contains(t, logged.String(), "schedule not found missing")
			require.Contains(t, logged.String(), "removed b")
		})

		t.Run("a failure does not stop the remaining schedules", func(t *testing.T) {
			var deleted []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deleted = append(deleted, r.URL.Path)
				if r.URL.Path == "/r/schedule/bad" {
					http.Error(w, "boom", http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			tr := srv.Client().Transport.(*http.Transport)
			tr.TLSClientConfig.InsecureSkipVerify = true
			tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}

			err := ScheduleRm{IDs: []string{"bad", "good"}}.remove(t.Context(), srv.Client())
			require.ErrorContains(t, err, "unable to remove schedule: bad")
			require.Equal(t, []string{"/r/schedule/bad", "/r/schedule/good"}, deleted)
		})
	})
}
