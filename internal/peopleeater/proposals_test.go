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
	"time"
)

// proposalsAPI answers every request with status and body after asserting the
// method, path and bearer token FetchProposals must send.
func proposalsAPI(t *testing.T, status int, body string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/proposals" || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request = %s %s with %q; want GET /v1/proposals with the test bearer", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		rec := httptest.NewRecorder()
		rec.WriteHeader(status)
		fmt.Fprint(rec, body)
		return rec.Result(), nil
	})}
}

func TestFetchProposals(t *testing.T) {
	t.Parallel()
	const proposalsOKBody = `{"proposals":[{"id":"p-1","kind":"spend","text":"pay the vendor","amount_micros":12000000,"created_at":"2026-12-21T09:00:00Z","expires_at":"2026-12-28T09:00:00Z"},{"id":"p-2","kind":"post","text":"publish the note","created_at":"2026-12-22T08:00:00Z","expires_at":"2026-12-23T08:00:00Z"}]}`
	proposalsOKWant := []Proposal{
		{ID: "p-1", Kind: "spend", Text: "pay the vendor", AmountMicros: 12000000,
			CreatedAt: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC), ExpiresAt: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)},
		{ID: "p-2", Kind: "post", Text: "publish the note",
			CreatedAt: time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC), ExpiresAt: time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)},
	}
	const overCapPrefix = `{"proposals":[],"pad":"`
	const overCapSuffix = `"}`
	overCap := overCapPrefix + strings.Repeat("x", maxProposalsBodyBytes+1-len(overCapPrefix)-len(overCapSuffix)) + overCapSuffix
	cases := []struct {
		name, base, body, wantErr string
		status                    int
		wantUnauth                bool
		want                      []Proposal
		client                    func() *http.Client
	}{
		{name: "reads each proposal and sends the bearer token", base: testBase + "/", status: http.StatusOK, body: proposalsOKBody, want: proposalsOKWant},
		{name: "an empty list is a good answer", status: http.StatusOK, body: `{"proposals":[]}`, want: []Proposal{}},
		{name: "an HTTP 401 wraps ErrUnauthorized and names the status", status: http.StatusUnauthorized, body: "denied-body", wantErr: "proposals endpoint answered HTTP 401", wantUnauth: true},
		{name: "an HTTP 403 wraps ErrUnauthorized and names the status", status: http.StatusForbidden, body: "denied-body", wantErr: "proposals endpoint answered HTTP 403", wantUnauth: true},
		{name: "an HTTP 400 is not an unauthorized refusal", status: http.StatusBadRequest, body: "denied-body", wantErr: "proposals endpoint answered HTTP 400"},
		{name: "an HTTP 502 names the status", status: http.StatusBadGateway, body: "denied-body", wantErr: "proposals endpoint answered HTTP 502"},
		{name: "a body over 256 KiB is refused", status: http.StatusOK, body: overCap, wantErr: "exceeds"},
		{name: "a non-JSON body names the parse", status: http.StatusOK, body: "not-json-body", wantErr: "parse proposals response: invalid JSON"},
		{name: "a body with no proposals key is refused", status: http.StatusOK, body: `{"other":[]}`, wantErr: "no proposals list"},
		{name: "a null proposals list is refused", status: http.StatusOK, body: `{"proposals":null}`, wantErr: "no proposals list"},
		{name: "an entry with an empty id is refused", status: http.StatusOK, body: `{"proposals":[{"id":"  ","kind":"spend"}]}`, wantErr: "proposal 0 has an empty id"},
		{name: "an entry with an empty kind is refused", status: http.StatusOK, body: `{"proposals":[{"id":"p-1","kind":""}]}`, wantErr: "proposal 0 has an empty kind"},
		{name: "a body read error is named", wantErr: "read proposals response", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				partial := io.MultiReader(strings.NewReader(`{"proposals":[`), iotest.ErrReader(errors.New("read failed")))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(partial), Header: http.Header{}}, nil
			})}
		}},
		{name: "a transport error is named", wantErr: "connection refused", client: func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })}
		}},
		{name: "a nil client is refused", wantErr: "nil http client", client: func() *http.Client { return nil }},
		{name: "an unparseable base URL is named", base: "http://[::1", status: http.StatusOK, wantErr: "build proposals request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := tc.base
			if base == "" {
				base = testBase
			}
			client := proposalsAPI(t, tc.status, tc.body)
			if tc.client != nil {
				client = tc.client()
			}
			got, err := FetchProposals(context.Background(), client, base, testToken)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("FetchProposals = %+v; want %+v", got, tc.want)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("FetchProposals error = %v; want nil", err)
			} else if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("FetchProposals error = %v; want one naming %q", err, tc.wantErr)
			}
			if errors.Is(err, ErrUnauthorized) != tc.wantUnauth {
				t.Errorf("FetchProposals error = %v; errors.Is(err, ErrUnauthorized) = %t; want %t", err, !tc.wantUnauth, tc.wantUnauth)
			}
			if err != nil && (strings.Contains(err.Error(), testToken) || (tc.body != "" && strings.Contains(err.Error(), tc.body))) {
				t.Errorf("FetchProposals error = %q; want none carrying the token or response body", err)
			}
		})
	}
}
