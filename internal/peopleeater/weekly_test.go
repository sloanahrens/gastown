package peopleeater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestParseWeekly(t *testing.T) {
	t.Parallel()
	const full = `{"month":"2026-12","committed_micros":26000000,"cap_micros":50000000,"drafts":{"week":"2026-W51","drafts":[{"platform":"x","text":"draft text","source":"idea-1"}]},"scores":{"week":"2026-W51","ideas":[{"idea":{"Title":"Lean idea","Link":"https://example.test/lean"},"sheet":{"lean":"yes"},"error":""},{"idea":{"title":"Broken idea","link":"https://example.test/broken"},"error":"sheet missing"}]},"cards":{"held":[{"id":"c-1","kind":"spend","text":"hold for review"}],"approved":3,"rejected":1}}`
	fullWant := Weekly{Month: "2026-12", CommittedMicros: 26000000, CapMicros: 50000000, Drafts: WeeklyDrafts{Week: "2026-W51", Drafts: []WeeklyDraft{{Platform: "x", Text: "draft text", Source: "idea-1"}}},
		Scores: WeeklyScores{Week: "2026-W51", Ideas: []WeeklyIdea{{Idea: WeeklyIdeaText{Title: "Lean idea", Link: "https://example.test/lean"}, Sheet: &WeeklySheet{Lean: "yes"}},
			{Idea: WeeklyIdeaText{Title: "Broken idea", Link: "https://example.test/broken"}, Err: "sheet missing"}}},
		Cards: WeeklyCards{Held: []WeeklyCard{{ID: "c-1", Kind: "spend", Text: "hold for review"}}, Approved: 3, Rejected: 1}}
	cases := []struct {
		name, body, wantErr string
		want                Weekly
	}{
		{"a full body decodes into every field", full, "", fullWant},
		{"invalid JSON is named without the body", "not-json-body", "peopleeater: parse weekly response: invalid JSON", Weekly{}},
		{"an empty month is an error", `{"month":"","cap_micros":50000000}`, "peopleeater: parse weekly response: empty month", Weekly{}},
		{"a cap_micros of 0 is not positive", `{"month":"2026-12","cap_micros":0}`, "peopleeater: parse weekly response: cap_micros not positive", Weekly{}},
		{"a committed_micros of -1 is negative", `{"month":"2026-12","committed_micros":-1,"cap_micros":50000000}`, "peopleeater: parse weekly response: committed_micros negative", Weekly{}},
		{"an unknown top-level key is ignored", `{"month":"2026-12","cap_micros":50000000,"extra":{"x":1}}`, "", Weekly{Month: "2026-12", CapMicros: 50000000}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseWeekly([]byte(tc.body))
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("parseWeekly error = %v; want one containing %q", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), tc.body) {
				t.Errorf("parseWeekly error = %q; want none carrying the response body", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseWeekly = %+v; want %+v", got, tc.want)
			}
		})
	}
}

// weeklyAPI answers every request with status and body after asserting the
// method, path and bearer token FetchWeekly must send.
func weeklyAPI(t *testing.T, status int, body string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/weekly" || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request = %s %s with %q; want GET /v1/weekly with the test bearer", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		rec := httptest.NewRecorder()
		rec.WriteHeader(status)
		fmt.Fprint(rec, body)
		return rec.Result(), nil
	})}
}

func TestFetchWeekly(t *testing.T) {
	t.Parallel()
	const weeklyOKBody = `{"month":"2026-12","committed_micros":26000000,"cap_micros":50000000,"cards":{"approved":3,"rejected":1}}`
	const overCapPrefix = `{"month":"2026-12","pad":"`
	const overCapSuffix = `"}`
	overCap := overCapPrefix + strings.Repeat("x", maxWeeklyBodyBytes+1-len(overCapPrefix)-len(overCapSuffix)) + overCapSuffix
	cases := []struct {
		name, base, body, wantErr string
		status                    int
		want                      Weekly
		client                    func() *http.Client
	}{
		{name: "reads the weekly report and sends the bearer token", base: testBase + "/", status: http.StatusOK, body: weeklyOKBody,
			want: Weekly{Month: "2026-12", CommittedMicros: 26000000, CapMicros: 50000000, Cards: WeeklyCards{Approved: 3, Rejected: 1}}},
		{name: "an HTTP 503 names the status", status: http.StatusServiceUnavailable, body: "denied-body", wantErr: "HTTP 503"},
		{name: "a body over 256 KiB is refused", status: http.StatusOK, body: overCap, wantErr: "exceeds"},
		{name: "a non-JSON body names the parse", status: http.StatusOK, body: "not-json-body", wantErr: "parse weekly response"},
		{name: "a body read error is named", wantErr: "read weekly response", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				partial := io.MultiReader(strings.NewReader(`{"month":"2026-12",`), iotest.ErrReader(errors.New("read failed")))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(partial), Header: http.Header{}}, nil
			})}
		}},
		{name: "a transport error is named", wantErr: "connection refused", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })}
		}},
		{name: "a nil client is refused", wantErr: "nil http client", client: func() *http.Client { return nil }},
		{name: "an unparseable base URL is named", base: "http://[::1", status: http.StatusOK, wantErr: "build weekly request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := tc.base
			if base == "" {
				base = testBase
			}
			client := weeklyAPI(t, tc.status, tc.body)
			if tc.client != nil {
				client = tc.client()
			}
			got, err := FetchWeekly(context.Background(), client, base, testToken)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("FetchWeekly = %+v; want %+v", got, tc.want)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("FetchWeekly error = %v; want nil", err)
			} else if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("FetchWeekly error = %v; want one naming %q", err, tc.wantErr)
			}
			if err != nil && (strings.Contains(err.Error(), testToken) || (tc.body != "" && strings.Contains(err.Error(), tc.body))) {
				t.Errorf("FetchWeekly error = %q; want none carrying the token or response body", err)
			}
		})
	}
}
