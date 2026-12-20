package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/beads"
)

// TestBdRouteSetBackendWiring: set-backend passes its prefix, backend and label to Set and prints the route line.
func TestBdRouteSetBackendWiring(t *testing.T) {
	t.Parallel()
	const backup = "/town/.beads/routes.jsonl.bak-20261220T150405.123456789Z-flip"
	var out bytes.Buffer
	var gotDir, gotPrefix, gotBackend, gotStamp string
	deps := beads.RouteBackendDeps{
		FindTown: func() (string, error) { return "/town", nil },
		Now:      func() time.Time { return time.Date(2026, 12, 20, 15, 4, 5, 123456789, time.UTC) },
		Set: func(beadsDir, prefix, backend, stamp string) (beads.RouteBackendChange, error) {
			gotDir, gotPrefix, gotBackend, gotStamp = beadsDir, prefix, backend, stamp
			return beads.RouteBackendChange{Prefix: prefix, Was: beads.BackendDolt, Now: backend, Backup: backup}, nil
		},
		Push: func(context.Context, string) (string, error) { return "abc123", nil },
		Out:  &out,
	}
	root := &cobra.Command{Use: "gt", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(newRouteSetBackendCmd(deps))
	root.SetArgs([]string{"set-backend", "al-", "tracker", "--label", "flip"})
	if err := root.Execute(); err != nil {
		t.Fatalf("gt bd route set-backend: %v", err)
	}
	if gotDir != "/town/.beads" || gotPrefix != "al-" || gotBackend != beads.BackendTracker || gotStamp != "20261220T150405.123456789Z-flip" {
		t.Errorf("Set args = %q %q %q %q, want /town/.beads, al-, tracker and the stamped label", gotDir, gotPrefix, gotBackend, gotStamp)
	}
	if got := out.String(); got != "route al-: backend dolt -> tracker; backup "+backup+"\nworkspace abc123\n" {
		t.Errorf("output = %q, want the route line and the workspace line", got)
	}
}

// TestBdRoutePush: the push goes to the gateway the workspace push settings name
// and returns the hash it stored; with no gateway named it is refused unsent.
func TestBdRoutePush(t *testing.T) {
	t.Parallel()
	var sentTo string
	var sent bdgateway.WorkspaceDocument
	doer := pushDoerFunc(func(req *http.Request) (*http.Response, error) {
		sentTo = req.URL.String()
		if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
			t.Fatalf("the request body is not a workspace document: %v", err)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"manifest_sha":"` + sent.ManifestSHA + `"}`))}, nil
	})
	settings := map[string]string{bdgateway.WorkspaceURLEnv: "https://gw.test", bdgateway.WorkspaceTokenEnv: writePushToken(t, "tok")}
	hash, err := routeBackendPush(func(key string) string { return settings[key] }, doer)(context.Background(), writePushTown(t))
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if sent.ManifestSHA == "" || hash != sent.ManifestSHA {
		t.Errorf("hash = %q, want the manifest the gateway answered with, %q", hash, sent.ManifestSHA)
	}
	if want := "https://gw.test" + bdgateway.WorkspacePath; sentTo != want {
		t.Errorf("the push went to %s, want %s", sentTo, want)
	}

	noGateway := pushDoerFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a request was sent with no gateway named")
		return nil, errors.New("sent")
	})
	_, err = routeBackendPush(func(string) string { return "" }, noGateway)(context.Background(), writePushTown(t))
	if !errors.Is(err, bdgateway.ErrNoGatewayURL) {
		t.Errorf("error = %v, want %v with no gateway named", err, bdgateway.ErrNoGatewayURL)
	}
}
