package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Writes through http.DefaultTransport share idle connections that a server's
// Close closes, and a write that loses one is not retried (gt-djzxe, gt-vcgnd,
// gt-ez3ju): no keep-alives.
func init() {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	http.DefaultTransport = tr
}

func TestDefaultTransportKeepsNoIdleConnection(t *testing.T) {
	t.Parallel()
	if !http.DefaultTransport.(*http.Transport).DisableKeepAlives {
		t.Fatal("http.DefaultTransport.DisableKeepAlives = false, want true")
	}
	var conns atomic.Int64
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	ts.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	ts.Start()
	t.Cleanup(ts.Close)
	for i := 0; i < 2; i++ {
		resp, err := (&http.Client{}).Post(ts.URL, "application/json", http.NoBody)
		if err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		resp.Body.Close()
	}
	if got := conns.Load(); got != 2 {
		t.Errorf("two writes to one server opened %d connections, want 2 with keep-alives off", got)
	}
}
