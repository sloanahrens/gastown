package bdgateway

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCallsEndpointNewest is acceptance boxes 1-3: newest=true serves the newest
// entries after since, marks the answer and raises the cap; other cases are unchanged.
func TestCallsEndpointNewest(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return callLogBase.Add(time.Duration(s) * time.Second) }
	dir := t.TempDir()
	log := newTestCallLogWithDir(t, dir)
	writeCallLog(t, dir, callLine(t, at(1), "first"), callLine(t, at(2), "second"), callLine(t, at(3), "third"), callLine(t, at(4), "fourth"))
	g := newTestGateway(t, mustStore(t), log, exitByVerb{"show": 0})
	rec := getCalls(t, g, testReadToken, "?since="+at(1).Format(time.RFC3339)+"&limit=2&newest=true")
	if body := decodeCalls(t, rec); !slices.Equal(callers(body.Calls), []string{"third", "fourth"}) || !strings.Contains(rec.Body.String(), `"newest":true`) {
		t.Errorf("answer %s, want the newest two marked newest:true", rec.Body.String())
	}
	rec = getCalls(t, g, testReadToken, "?limit=1")
	if body := decodeCalls(t, rec); !slices.Equal(callers(body.Calls), []string{"first"}) || strings.Contains(rec.Body.String(), "newest") || !strings.Contains(rec.Body.String(), `"dropped":`) {
		t.Errorf("answer %s, want the oldest entry and calls and dropped keys with no newest", rec.Body.String())
	}
	for _, tc := range []struct {
		q    string
		want int
	}{{"?newest=true&limit=5000", http.StatusOK}, {"?limit=500", http.StatusOK}, {"?newest=true&limit=5001", http.StatusBadRequest},
		{"?limit=501", http.StatusBadRequest}, {"?newest=1", http.StatusBadRequest}, {"?newest=false", http.StatusBadRequest},
		{"?newest=TRUE", http.StatusBadRequest}, {"?newest=", http.StatusBadRequest}} {
		if rec := getCalls(t, g, testReadToken, tc.q); rec.Code != tc.want {
			t.Errorf("%s = %d, want %d; body %s", tc.q, rec.Code, tc.want, rec.Body.String())
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "pod-a", DefaultCallLogName), 0o700); err != nil {
		t.Fatalf("mkdir broken pod log: %v", err)
	}
	rec = getCalls(t, g, testReadToken, "?newest=true")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), callsLogUnreadableMessage) {
		t.Fatalf("unreadable log with newest=true = %d %s, want 500", rec.Code, rec.Body.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, DefaultCallLogName))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(data), callsLogReadFailurePrefix) {
		t.Errorf("log = %s, want the read failure line", data)
	}
}
