package cmd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestExecutiveFetch: the executive read uses the patrol's people_eater URL and token file, and refuses a town with no enabled block before any request.
func TestExecutiveFetch(t *testing.T) {
	t.Parallel()
	const report = `{"month":"2026-12","committed_micros":1,"cap_micros":100}`
	// stub serves the report, counting requests and keeping the last Authorization header.
	stub := func(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Value) {
		var hits atomic.Int32
		var auth atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			auth.Store(r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, report)
		}))
		t.Cleanup(srv.Close)
		return srv, &hits, &auth
	}
	// town writes a town whose patrol config holds block (nil writes none) and returns its root.
	town := func(t *testing.T, block *config.PeopleEaterConfig) string {
		t.Helper()
		root := t.TempDir()
		cfg := config.NewDaemonPatrolConfig()
		cfg.Patrols.PeopleEater = block
		if err := config.SaveDaemonPatrolConfig(config.DaemonPatrolConfigPath(root), cfg); err != nil {
			t.Fatalf("save the daemon patrol config: %v", err)
		}
		return root
	}

	t.Run("enabled block reads the report with the token", func(t *testing.T) {
		t.Parallel()
		srv, _, auth := stub(t)
		root := town(t, &config.PeopleEaterConfig{Enabled: true, URL: srv.URL, TokenFile: "/run/k/token"})
		read := func(string) ([]byte, error) { return []byte("tok\n"), nil }
		if got, err := executiveFetch(root, srv.Client(), read)(context.Background()); err != nil || got.Month != "2026-12" {
			t.Fatalf("fetch = %+v, %v; want the 2026-12 report", got, err)
		}
		if a, _ := auth.Load().(string); a != "Bearer tok" {
			t.Errorf("Authorization = %q, want %q", a, "Bearer tok")
		}
	})

	for _, tt := range []struct {
		name  string
		block func(url string) *config.PeopleEaterConfig
	}{
		{"no block", func(string) *config.PeopleEaterConfig { return nil }},
		{"disabled block", func(url string) *config.PeopleEaterConfig { return &config.PeopleEaterConfig{URL: url} }},
	} {
		t.Run(tt.name+" is not configured", func(t *testing.T) {
			t.Parallel()
			srv, hits, _ := stub(t)
			root := town(t, tt.block(srv.URL))
			read := func(string) ([]byte, error) { return nil, errors.New("token file read not expected") }
			_, err := executiveFetch(root, srv.Client(), read)(context.Background())
			if err == nil || err.Error() != "people_eater patrol is not configured" || hits.Load() != 0 {
				t.Errorf("err = %v, requests = %d; want the not-configured error and no request", err, hits.Load())
			}
		})
	}

	t.Run("unloadable patrol config is refused, not read as unconfigured", func(t *testing.T) {
		t.Parallel()
		srv, _, _ := stub(t)
		root := town(t, &config.PeopleEaterConfig{Enabled: true})
		read := func(string) ([]byte, error) { return nil, errors.New("token file read not expected") }
		if _, err := executiveFetch(root, srv.Client(), read)(context.Background()); err == nil || strings.Contains(err.Error(), "not configured") {
			t.Errorf("err = %v, want the load error for an enabled block with no URL", err)
		}
	})

	t.Run("unreadable token file holds no token text", func(t *testing.T) {
		t.Parallel()
		srv, _, _ := stub(t)
		root := town(t, &config.PeopleEaterConfig{Enabled: true, URL: srv.URL, TokenFile: "/run/k/token"})
		read := func(string) ([]byte, error) { return []byte("s3cr3t\n"), errors.New("permission denied") }
		if _, err := executiveFetch(root, srv.Client(), read)(context.Background()); err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Error("want an error that holds no token text")
		}
	})
}
