package dashboard

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed index.html
var indexHTML []byte

const keepAlive = 20 * time.Second

// Handler serves the page, the event stream and a JSON snapshot. It is
// read-only: every method but GET and HEAD is refused, and a request whose
// Host is not a loopback name is refused too, which is what stops a hostile
// web page from reaching the dashboard through DNS rebinding.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})
	// Any loopback GET starts the pollers, not only an open page, so a script that
	// polls this often costs the same poll work as a page left open.
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, h.answerState(r.Context(), r.URL.Query().Get("wait") == "health"))
	})
	mux.HandleFunc("/api/bead", h.serveBead)
	mux.HandleFunc("/api/birds", h.serveBirds)
	mux.HandleFunc(birdPagePrefix, h.serveBirdPage)
	mux.HandleFunc("/stream", h.serveStream)
	return guard(h.birdPathsToTheRoute(mux))
}

func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "read-only", http.StatusMethodNotAllowed)
			return
		}
		if !loopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether a Host header names this machine.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsLoopbackAddr reports whether addr (host:port) binds only to loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return loopbackHost(host)
}

func (h *Hub) serveStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")
	sub, initial := h.Subscribe()
	defer h.Unsubscribe(sub)
	for _, f := range initial {
		if _, err := w.Write(f); err != nil {
			return
		}
	}
	fl.Flush()
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case f, ok := <-sub.C:
			if !ok {
				return
			}
			if _, err := w.Write(f); err != nil {
				return
			}
			fl.Flush()
		case <-tick.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

// serveBead returns one bead's text for the queue's expandable rows. The query
// is validated before it reaches bd, a read failure says nothing about why, and
// reads are cached and serialized in the hub.
func (h *Hub) serveBead(w http.ResponseWriter, r *http.Request) {
	rig, id := r.URL.Query().Get("rig"), r.URL.Query().Get("id")
	if !ValidBeadRef(rig, id) {
		http.Error(w, "bad bead reference", http.StatusBadRequest)
		return
	}
	d, err := h.beadDetail(rig, id)
	if errors.Is(err, errDetailQuiescing) {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "dashboard restarting, retry", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "bead unavailable", http.StatusBadGateway)
		return
	}
	writeJSON(w, d)
}

// writeJSON answers v as one JSON document with a trailing newline. It encodes
// into a buffer before it writes, so a value json cannot encode answers 500 and
// never an empty 200. A write error means the client has gone, so it is not
// reported to the caller.
func writeJSON(w http.ResponseWriter, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		log.Printf("dashboard: encoding JSON answer: %v", err)
		http.Error(w, "answer could not be encoded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}
