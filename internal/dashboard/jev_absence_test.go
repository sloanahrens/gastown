package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The JEV panel is gone from the served page and the wire state, while the
// Cost panel's Jev spend fold stays because the reranker still spends.
func TestNoJevPanelOnThePageOrWireState(t *testing.T) {
	t.Parallel()

	h := NewHub(Config{})
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		h.Handler().ServeHTTP(rec, req)
		return rec
	}

	page := get("/")
	if page.Code != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, "cost.jev") {
		t.Fatal("the served page has no cost.jev fold, so the absence checks prove nothing")
	}
	for _, gone := range []string{"jevsec", `data-fold="jev"`, "renderJev"} {
		if strings.Contains(body, gone) {
			t.Errorf("the served page still holds %q", gone)
		}
	}

	state := get("/api/state")
	if state.Code != http.StatusOK {
		t.Fatalf("GET /api/state: status %d, want 200", state.Code)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(state.Body.Bytes(), &keys); err != nil {
		t.Fatalf("decoding /api/state: %v", err)
	}
	if _, ok := keys["cost_providers"]; !ok {
		t.Fatal("/api/state has no cost_providers key, so the absence checks prove nothing")
	}
	for _, gone := range []string{"jev_scorecard", "jev_summary"} {
		if _, ok := keys[gone]; ok {
			t.Errorf("/api/state still carries a %s key", gone)
		}
	}
}
