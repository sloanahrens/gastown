package client

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Writes through http.DefaultTransport share idle connections that a server's
// Close closes, and a write that loses one is not retried (gt-ez3ju): no keep-alives.
func init() {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	http.DefaultTransport = tr
}

func TestASiblingServersCleanupCannotBreakTheDefaultTransport(t *testing.T) {
	t.Parallel()
	var conns atomic.Int64
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ts.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	ts.Start()
	t.Cleanup(ts.Close)
	write := func(i int) {
		resp, err := (&http.Client{}).Post(ts.URL, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		resp.Body.Close()
	}
	write(0)
	httptest.NewServer(http.NotFoundHandler()).Close() // a sibling test's cleanup
	write(1)
	if got := conns.Load(); got != 2 {
		t.Errorf("two writes across a sibling's cleanup opened %d connections, want 2", got)
	}
}
