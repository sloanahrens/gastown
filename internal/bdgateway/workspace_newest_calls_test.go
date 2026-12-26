package bdgateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestGatewayNewestCallsSendsNewest is acceptance box 1: NewestCalls sends newest=true with since and limit.
func TestGatewayNewestCallsSendsNewest(t *testing.T) {
	t.Parallel()
	var got *http.Request
	gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, `{"calls":[],"dropped":0,"newest":true}`)
	})
	pusher := GatewayPusher{URL: "http://127.0.0.1:7440", TokenFile: clientToken(t, "s3cret"), HTTP: inProcessGateway(gateway)}
	if _, err := pusher.NewestCalls(context.Background(), time.Date(2026, 11, 19, 3, 0, 0, 0, time.UTC), 3); err != nil {
		t.Fatalf("NewestCalls: %v", err)
	}
	if q := got.URL.Query(); q.Get("newest") != "true" || q.Get("since") != "2026-11-19T03:00:00Z" || q.Get("limit") != "3" {
		t.Errorf("query = %q, want newest=true, since and limit", got.URL.RawQuery)
	}
}

// TestGatewayNewestCallsRefusals is acceptance boxes 2-3: an answer without
// "newest": true, a non-200 and one over 16 MiB error; one over 4 MiB under 16 MiB is read.
func TestGatewayNewestCallsRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, wantErr string
		status              int
	}{
		{"no newest field", `{"calls":[{"verb":"show"}],"dropped":0}`, "not marked newest", http.StatusOK},
		{"non-200", `{"code":"forbidden","message":"no"}`, "refused", http.StatusForbidden},
		{"over 16 MiB", `{"calls":[],"dropped":0,"newest":true,"pad":"` + strings.Repeat("x", newestCallsResponseLimit) + `"}`, "over 16 MiB", http.StatusOK},
		{"over 4 MiB under 16 MiB", `{"calls":[],"dropped":0,"newest":true,"pad":"` + strings.Repeat("x", callsResponseLimit) + `"}`, "", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})
			pusher := GatewayPusher{URL: "http://127.0.0.1:7440", TokenFile: clientToken(t, "s3cret"), HTTP: inProcessGateway(gateway)}
			page, err := pusher.NewestCalls(context.Background(), time.Time{}, 3)
			if tt.wantErr == "" && (err != nil || len(page.Entries) != 0) {
				t.Fatalf("NewestCalls = %+v, %v; want it read with no entries", page, err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr) || page.Entries != nil) {
				t.Errorf("NewestCalls = %+v, %v; want an error naming %q and no entries", page, err, tt.wantErr)
			}
		})
	}
}
