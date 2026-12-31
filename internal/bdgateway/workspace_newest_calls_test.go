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

// fillByte is an endless stream of one byte, ended by the LimitReader around it,
// so a padded answer is made as the client reads it, never held whole.
type fillByte byte

func (b fillByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// newestCallsPadPrefix and newestCallsPadSuffix wrap pad bytes in a newest calls
// answer that carries no entries.
const (
	newestCallsPadPrefix = `{"calls":[],"dropped":0,"newest":true,"pad":"`
	newestCallsPadSuffix = `"}`
)

// streamedCallsPusher answers every request with prefix, pad copies of x and
// suffix, generated as the client reads them.
func streamedCallsPusher(t *testing.T, status int, prefix, suffix string, pad int64) GatewayPusher {
	t.Helper()
	body := io.MultiReader(strings.NewReader(prefix), io.LimitReader(fillByte('x'), pad), strings.NewReader(suffix))
	doer := doerFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(body)}, nil
	})
	return GatewayPusher{URL: "http://127.0.0.1:7440", TokenFile: clientToken(t, "s3cret"), HTTP: doer}
}

// TestGatewayNewestCallsRefusals is acceptance boxes 2-3: an answer without
// "newest": true and a non-200 answer error through NewestCalls, and an answer
// over the read bound errors through the shared helper with a small bound.
func TestGatewayNewestCallsRefusals(t *testing.T) {
	t.Parallel()
	const smallBound = 256
	tests := []struct {
		name, prefix, suffix, wantErr string
		status                        int
		pad                           int64
		bound                         int
	}{
		{"no newest field", `{"calls":[{"verb":"show"}],"dropped":0}`, "", "not marked newest", http.StatusOK, 0, 0},
		{"non-200", `{"code":"forbidden","message":"no"}`, "", "refused", http.StatusForbidden, 0, 0},
		{"over the bound", newestCallsPadPrefix, newestCallsPadSuffix, "calls answer is over", http.StatusOK, smallBound, smallBound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pusher := streamedCallsPusher(t, tt.status, tt.prefix, tt.suffix, tt.pad)
			var page CallsPage
			var err error
			if tt.bound > 0 {
				page, err = pusher.calls(context.Background(), time.Time{}, 3, true, "", tt.bound)
			} else {
				page, err = pusher.NewestCalls(context.Background(), time.Time{}, 3)
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || page.Entries != nil {
				t.Errorf("NewestCalls = %+v, %v; want an error naming %q and no entries", page, err, tt.wantErr)
			}
		})
	}
}

// TestGatewayNewestCallsReadsAPageOver4MiB is acceptance box 3: a newest page
// over Calls's 4 MiB bound is read by NewestCalls.
func TestGatewayNewestCallsReadsAPageOver4MiB(t *testing.T) {
	t.Parallel()
	pusher := streamedCallsPusher(t, http.StatusOK, newestCallsPadPrefix, newestCallsPadSuffix, callsResponseLimit)
	page, err := pusher.NewestCalls(context.Background(), time.Time{}, 3)
	if err != nil {
		t.Fatalf("NewestCalls: %v", err)
	}
	if len(page.Entries) != 0 {
		t.Errorf("entries = %d, want the empty page the answer carried", len(page.Entries))
	}
}

// TestNewestCallsResponseLimitHoldsTheServerCap is acceptance box 4: the bound
// holds maxNewestCallsLimit entries of maxCallEntryBytes each.
func TestNewestCallsResponseLimitHoldsTheServerCap(t *testing.T) {
	t.Parallel()
	if got := newestCallsResponseLimit / maxCallEntryBytes; got != maxNewestCallsLimit {
		t.Errorf("newestCallsResponseLimit %d holds %d entries of maxCallEntryBytes %d, want maxNewestCallsLimit %d",
			newestCallsResponseLimit, got, maxCallEntryBytes, maxNewestCallsLimit)
	}
}
