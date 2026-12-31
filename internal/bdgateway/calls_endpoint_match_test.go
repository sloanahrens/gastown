package bdgateway

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCallsEndpointMatch: match is applied to each line before limit cuts the
// answer, so a matching call older than the newest limit is served and marked
// matched, and a regexp that does not compile is a bad request.
func TestCallsEndpointMatch(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return callLogBase.Add(time.Duration(s) * time.Second) }
	dir := t.TempDir()
	log := newTestCallLogWithDir(t, dir)
	writeCallLog(t, dir, callLine(t, at(1), "seat-a"), callLine(t, at(2), "other"), callLine(t, at(3), "other"), callLine(t, at(4), "other"))
	g := newTestGateway(t, mustStore(t), log, exitByVerb{"show": 0})
	rec := getCalls(t, g, testReadToken, "?since="+at(0).Format(time.RFC3339)+"&limit=1&newest=true&match=seat-a")
	if body := decodeCalls(t, rec); !slices.Equal(callers(body.Calls), []string{"seat-a"}) || !body.Matched {
		t.Errorf("answer %s, want the older matching call with matched:true", rec.Body.String())
	}
	if rec := getCalls(t, g, testReadToken, "?since="+at(0).Format(time.RFC3339)+"&limit=1&newest=true"); strings.Contains(rec.Body.String(), `"matched"`) {
		t.Errorf("answer %s, want no matched key without match", rec.Body.String())
	}
	if rec := getCalls(t, g, testReadToken, "?limit=1&match=("); rec.Code != http.StatusBadRequest {
		t.Errorf("bad regexp = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
}

// TestGatewayMatchingCallsSendsMatch: MatchingCalls sends match with newest=true
// and limit, and Matched tells an applied match from an older gateway's answer.
func TestGatewayMatchingCallsSendsMatch(t *testing.T) {
	t.Parallel()
	var got *http.Request
	answer := `{"calls":[],"dropped":0,"newest":true,"matched":true}`
	gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, answer)
	})
	pusher := GatewayPusher{URL: "http://127.0.0.1:7440", TokenFile: clientToken(t, "s3cret"), HTTP: inProcessGateway(gateway)}
	since := time.Date(2026, 11, 19, 3, 0, 0, 0, time.UTC)
	page, err := pusher.MatchingCalls(context.Background(), since, 3, "seat-a")
	if err != nil || !page.Matched {
		t.Fatalf("MatchingCalls = %+v, %v, want matched", page, err)
	}
	if q := got.URL.Query(); q.Get("match") != "seat-a" || q.Get("newest") != "true" || q.Get("limit") != "3" {
		t.Errorf("query = %q, want match, newest=true and limit", got.URL.RawQuery)
	}
	answer = `{"calls":[],"dropped":0,"newest":true}`
	if page, err := pusher.MatchingCalls(context.Background(), since, 3, "seat-a"); err != nil || page.Matched {
		t.Errorf("older gateway's answer = %+v, %v, want unmatched", page, err)
	}
}
