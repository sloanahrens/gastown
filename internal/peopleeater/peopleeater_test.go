package peopleeater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	testBase  = "http://peopleeater.test"
	testToken = "tok-test-0000"
	okBody    = `{"month":"2026-12","committed_micros":26000000,"soft_micros":25000000,"hard_micros":50000000,"soft_reached":true}`
)

// roundTripFunc adapts a function to http.RoundTripper, so the fake API runs in process.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// statusAPI answers every request with status and body after asserting the
// method, path and bearer token Fetch must send.
func statusAPI(t *testing.T, status int, body string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/status" || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request = %s %s with %q; want GET /v1/status with the test bearer", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		rec := httptest.NewRecorder()
		rec.WriteHeader(status)
		fmt.Fprint(rec, body)
		return rec.Result(), nil
	})}
}

func TestFetch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, base, body, wantErr string
		status                    int
		want                      Status
		client                    func() *http.Client
	}{
		{name: "reads the status and sends the bearer token", base: testBase + "/", status: http.StatusOK, body: okBody,
			want: Status{Month: "2026-12", CommittedMicros: 26000000, SoftMicros: 25000000, HardMicros: 50000000, SoftReached: true}},
		{name: "unknown keys are ignored", status: http.StatusOK, body: `{"month":"2026-12","extra":true}`, want: Status{Month: "2026-12"}},
		{name: "401 names the status", status: http.StatusUnauthorized, body: "denied-body", wantErr: "HTTP 401"},
		{name: "500 names the status", status: http.StatusInternalServerError, body: "error-body", wantErr: "HTTP 500"},
		{name: "non-JSON names the parse", status: http.StatusOK, body: "not-json-body", wantErr: "parse status response"},
		{name: "empty month is an error", status: http.StatusOK, body: `{"month":""}`, wantErr: "empty month"},
		{name: "a body over 64 KiB is refused", status: http.StatusOK, body: `{"month":"2026-12","pad":"` + strings.Repeat("x", maxBodyBytes) + `"}`, wantErr: "exceeds"},
		{name: "a body read error is named", wantErr: "read status response", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(errors.New("read failed"))), Header: http.Header{}}, nil
			})}
		}},
		{name: "a transport error is named", wantErr: "connection refused", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })}
		}},
		{name: "a nil client is refused", wantErr: "nil http client", client: func() *http.Client { return nil }},
		{name: "an unparseable base URL is named", base: "http://[::1", status: http.StatusOK, wantErr: "build status request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := tc.base
			if base == "" {
				base = testBase
			}
			client := statusAPI(t, tc.status, tc.body)
			if tc.client != nil {
				client = tc.client()
			}
			got, err := Fetch(context.Background(), client, base, testToken)
			if got != tc.want {
				t.Errorf("Fetch = %+v; want %+v", got, tc.want)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("Fetch error = %v; want nil", err)
			} else if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("Fetch error = %v; want one naming %q", err, tc.wantErr)
			}
			if err != nil && (strings.Contains(err.Error(), testToken) || (tc.body != "" && strings.Contains(err.Error(), tc.body))) {
				t.Errorf("Fetch error = %q; want none carrying the token or response body", err)
			}
		})
	}
}

func TestEvaluate(t *testing.T) {
	t.Parallel()
	soft := Status{Month: "2026-12", CommittedMicros: 26000000, SoftMicros: 25000000, HardMicros: 50000000, SoftReached: true}
	cases := []struct {
		name        string
		cur         Status
		failures    int
		wantLine    string
		wantSoft    bool
		wantUnreach bool
	}{
		{name: "soft reached", cur: soft, wantSoft: true,
			wantLine: "people-eater spend $26.00 for 2026-12 has reached the soft threshold $25.00; the hard cap is $50.00"},
		{name: "soft not reached", cur: Status{Month: "2026-12", CommittedMicros: 26000000, SoftMicros: 25000000, HardMicros: 50000000}},
		{name: "cents are truncated", cur: Status{Month: "2026-12", CommittedMicros: 26999999, SoftMicros: 25000000, HardMicros: 50000000, SoftReached: true}, wantSoft: true,
			wantLine: "people-eater spend $26.99 for 2026-12 has reached the soft threshold $25.00; the hard cap is $50.00"},
		{name: "two failures", cur: soft, failures: 2},
		{name: "three failures", cur: soft, failures: 3, wantUnreach: true,
			wantLine: "people-eater status endpoint unreachable for 3 consecutive checks"},
		{name: "four failures", cur: soft, failures: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Evaluate(tc.cur, tc.failures)
			if tc.wantLine == "" {
				if len(got) != 0 {
					t.Fatalf("Evaluate = %q; want none", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.wantLine {
				t.Fatalf("Evaluate = %q; want [%q]", got, tc.wantLine)
			}
			if IsSoft(got[0]) != tc.wantSoft || IsUnreachable(got[0]) != tc.wantUnreach {
				t.Errorf("IsSoft = %v, IsUnreachable = %v on %q; want %v, %v",
					IsSoft(got[0]), IsUnreachable(got[0]), got[0], tc.wantSoft, tc.wantUnreach)
			}
		})
	}
}
