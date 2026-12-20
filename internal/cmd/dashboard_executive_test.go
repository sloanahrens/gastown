package cmd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// weeklyStub is a RoundTripper that answers /v1/weekly and counts requests; it opens no socket.
type weeklyStub struct {
	hits int
	auth string
}

func (s *weeklyStub) RoundTrip(r *http.Request) (*http.Response, error) {
	s.hits++
	s.auth = r.Header.Get("Authorization")
	if r.URL.Path != "/v1/weekly" {
		return nil, errors.New("stub: unexpected path " + r.URL.Path)
	}
	body := `{"month":"2026-12","committed_micros":1,"cap_micros":100}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// townWith writes a town whose daemon patrol config holds block and returns its root.
func townWith(t *testing.T, block *config.PeopleEaterConfig) string {
	t.Helper()
	root := t.TempDir()
	cfg := config.NewDaemonPatrolConfig()
	cfg.Patrols.PeopleEater = block
	if err := config.SaveDaemonPatrolConfig(config.DaemonPatrolConfigPath(root), cfg); err != nil {
		t.Fatalf("save the daemon patrol config: %v", err)
	}
	return root
}

// TestExecutiveFetch: the executive read uses the patrol's people_eater URL and token file, and refuses an unconfigured or unloadable town before any request.
func TestExecutiveFetch(t *testing.T) {
	t.Parallel()
	const baseURL = "https://people.test"
	// reads records the token-file path asked for and answers with data and err.
	reads := func(got *string, data string, err error) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { *got = p; return []byte(data), err }
	}

	for _, tt := range []struct{ name, tokenFile, want string }{
		{"token_file", "/run/k/token", "/run/k/token"},
		{"empty token_file", "", config.PeopleEaterDefaultTokenFile},
	} {
		t.Run(tt.name+" reads the report with the token", func(t *testing.T) {
			t.Parallel()
			stub := &weeklyStub{}
			var read string
			root := townWith(t, &config.PeopleEaterConfig{Enabled: true, URL: baseURL, TokenFile: tt.tokenFile})
			got, err := executiveFetch(root, &http.Client{Transport: stub}, reads(&read, "tok\n", nil))(context.Background())
			if err != nil || got.Month != "2026-12" || stub.hits != 1 || stub.auth != "Bearer tok" || read != tt.want {
				t.Errorf("fetch = %+v, %v; requests = %d, Authorization = %q, token file = %q; want the 2026-12 report, one request, Bearer tok, %s", got, err, stub.hits, stub.auth, read, tt.want)
			}
		})
	}

	for _, tt := range []struct {
		name, want string
		block      *config.PeopleEaterConfig
		broken     bool
	}{
		{"no block", "people_eater patrol is not configured", nil, false},
		{"disabled block", "people_eater patrol is not configured", &config.PeopleEaterConfig{URL: baseURL}, false},
		{"unloadable config", "reading daemon patrol config", nil, true},
	} {
		t.Run(tt.name+" is refused before any request", func(t *testing.T) {
			t.Parallel()
			stub := &weeklyStub{}
			root := townWith(t, tt.block)
			if tt.broken {
				if err := os.WriteFile(config.DaemonPatrolConfigPath(root), []byte("{not json"), 0o600); err != nil {
					t.Fatalf("write the broken config: %v", err)
				}
			}
			_, err := executiveFetch(root, &http.Client{Transport: stub}, reads(new(string), "", nil))(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) || stub.hits != 0 {
				t.Errorf("err = %v, requests = %d; want an error containing %q and no request", err, stub.hits, tt.want)
			}
		})
	}

	t.Run("unreadable token file holds no token text", func(t *testing.T) {
		t.Parallel()
		stub := &weeklyStub{}
		root := townWith(t, &config.PeopleEaterConfig{Enabled: true, URL: baseURL, TokenFile: "/run/k/token"})
		_, err := executiveFetch(root, &http.Client{Transport: stub}, reads(new(string), "s3cr3t\n", errors.New("permission denied")))(context.Background())
		if err == nil || strings.Contains(err.Error(), "s3cr3t") || stub.hits != 0 {
			t.Errorf("err = %v, requests = %d; want an error holding no token text and no request", err, stub.hits)
		}
	})
}

// TestDashboardConfigHasExecutive: the dashboard hub is built with the executive reader, so the hub polls it; a dropped line fails here.
func TestDashboardConfigHasExecutive(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("dashboard.go")
	if err != nil {
		t.Fatalf("read dashboard.go: %v", err)
	}
	for _, want := range []string{
		"NewExecutiveReader(executiveFetch(",
		"Executive: func(ctx context.Context)",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("dashboard.go has no %q; the hub would not poll the executive reader", want)
		}
	}
}
