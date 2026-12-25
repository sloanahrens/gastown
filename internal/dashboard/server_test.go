package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStateCarriesNoReports pins that the overseer's report reader is gone: the
// encoded state has no reports key, /api/report is not a route, and the bird
// report routes still answer. On the code before the reader was removed, the
// report route row answered 502 for a hub with no reports directory, so it is
// the row that is red there.
func TestStateCarriesNoReports(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeBird(t, root, "dunlin", birdWrites{json: "{}", page: "<!doctype html><p>dunlin</p>"})
	h := NewHub(Config{BirdsDir: root})

	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()

		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		h.Handler().ServeHTTP(rec, req)
		return rec
	}

	state := get("/api/state")
	if state.Code != http.StatusOK {
		t.Fatalf("GET /api/state: status %d, want 200 (body %q)", state.Code, state.Body.String())
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(state.Body.Bytes(), &keys); err != nil {
		t.Fatalf("decoding /api/state: %v", err)
	}
	if _, ok := keys["reports"]; ok {
		t.Errorf("/api/state carries a reports key, want none")
	}

	for _, c := range []struct {
		name string
		path string
		want int
	}{
		{"the report route is gone", "/api/report?name=20261008T150000Z", http.StatusNotFound},
		{"the birds' rows still answer", "/api/birds", http.StatusOK},
		{"a bird's page still answers", "/birds/dunlin/daily.html", http.StatusOK},
	} {
		rec := get(c.path)
		if rec.Code != c.want {
			t.Errorf("%s: GET %s = %d, want %d (body %q)", c.name, c.path, rec.Code, c.want, rec.Body.String())
		}
	}
}

// TestWriteJSONAnswers500ForUnencodableValue pins that a value json cannot
// encode answers 500, so a caller can tell a broken answer from an empty one.
func TestWriteJSONAnswers500ForUnencodableValue(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	writeJSON(rec, make(chan int))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("writeJSON(chan): status %d, want 500 (body %q)", rec.Code, rec.Body.String())
	}
}

// TestWriteJSONEncodesSmallStruct pins the success answer: 200, application/json,
// and the encoded value followed by a newline.
func TestWriteJSONEncodesSmallStruct(t *testing.T) {
	t.Parallel()

	type answer struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, answer{Name: "dunlin", Count: 2})

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q, want application/json", got)
	}
	if want := "{\"name\":\"dunlin\",\"count\":2}\n"; rec.Body.String() != want {
		t.Errorf("body %q, want %q", rec.Body.String(), want)
	}
}
