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
)

// decisionCall is one request the fake decision API received.
type decisionCall struct {
	method, escapedPath, auth, contentType, body string
}

// decisionFake records every request into calls, then answers it with respond.
func decisionFake(t *testing.T, calls *[]decisionCall, respond func(*http.Request) (*http.Response, error)) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read decision request body: %v", err)
		}
		*calls = append(*calls, decisionCall{
			method:      r.Method,
			escapedPath: r.URL.EscapedPath(),
			auth:        r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
			body:        string(sent),
		})
		return respond(r)
	})}
}

// decisionStatus answers every request with status and body.
func decisionStatus(status int, body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(status)
		fmt.Fprint(rec, body)
		return rec.Result(), nil
	}
}

func TestPostDecisionSendsDecision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, decision, wantBody string
	}{
		{"an approved decision is posted once", "approved", `{"decision":"approved"}`},
		{"a rejected decision is posted once", "rejected", `{"decision":"rejected"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []decisionCall
			client := decisionFake(t, &calls, decisionStatus(http.StatusOK, ""))
			err := PostDecision(context.Background(), client, testBase+"/", testToken, "p-1", tc.decision)
			if err != nil {
				t.Fatalf("PostDecision error = %v; want nil", err)
			}
			want := []decisionCall{{
				method:      http.MethodPost,
				escapedPath: "/v1/proposals/p-1/decision",
				auth:        "Bearer " + testToken,
				contentType: "application/json",
				body:        tc.wantBody,
			}}
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("PostDecision requests = %+v; want %+v", calls, want)
			}
		})
	}
}

func TestPostDecisionSettled(t *testing.T) {
	t.Parallel()
	const body = `{"error":"not_held"}`
	cases := []struct {
		name, wantCode string
		status         int
	}{
		{"a 404 is settled and names the code", "HTTP 404", http.StatusNotFound},
		{"a 409 is settled and names the code", "HTTP 409", http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []decisionCall
			client := decisionFake(t, &calls, decisionStatus(tc.status, body))
			err := PostDecision(context.Background(), client, testBase, testToken, "p-1", "approved")
			if !errors.Is(err, ErrSettled) {
				t.Fatalf("PostDecision error = %v; want one wrapping ErrSettled", err)
			}
			if !strings.Contains(err.Error(), tc.wantCode) {
				t.Errorf("PostDecision error = %q; want one naming %q", err, tc.wantCode)
			}
			if errors.Is(err, ErrUnauthorized) {
				t.Errorf("PostDecision error = %v; want one not wrapping ErrUnauthorized", err)
			}
			if strings.Contains(err.Error(), body) {
				t.Errorf("PostDecision error = %q; want none carrying the response body", err)
			}
		})
	}
}

func TestPostDecisionFailures(t *testing.T) {
	t.Parallel()
	const body = "denied-body"
	transportErr := errors.New("connection refused")
	cases := []struct {
		name, base, wantErr, respBody string
		status                        int
		fail                          error
		nilClient                     bool
		wantCalls                     int
		wantUnauth                    bool
	}{
		{name: "a 400 names the code and is not settled", status: http.StatusBadRequest, respBody: body, wantErr: "HTTP 400", wantCalls: 1},
		{name: "a 401 names the code and wraps ErrUnauthorized", status: http.StatusUnauthorized, respBody: body, wantErr: "HTTP 401", wantCalls: 1, wantUnauth: true},
		{name: "a 403 names the code and wraps ErrUnauthorized", status: http.StatusForbidden, respBody: body, wantErr: "HTTP 403", wantCalls: 1, wantUnauth: true},
		{name: "a 502 names the code and is not settled", status: http.StatusBadGateway, respBody: body, wantErr: "HTTP 502", wantCalls: 1},
		{name: "any other status names the code and is not settled", status: http.StatusServiceUnavailable, respBody: body, wantErr: "HTTP 503", wantCalls: 1},
		{name: "a transport error is named and is not settled", fail: transportErr, wantErr: "connection refused", wantCalls: 1},
		{name: "a nil client is refused and is not settled", nilClient: true, wantErr: "nil http client", wantCalls: 0},
		{name: "an unparseable base URL is named and is not settled", base: "http://[::1", wantErr: "build decision request", wantCalls: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := tc.base
			if base == "" {
				base = testBase
			}
			var calls []decisionCall
			respond := decisionStatus(tc.status, tc.respBody)
			if tc.fail != nil {
				respond = func(*http.Request) (*http.Response, error) { return nil, tc.fail }
			}
			client := decisionFake(t, &calls, respond)
			if tc.nilClient {
				client = nil
			}
			err := PostDecision(context.Background(), client, base, testToken, "p-1", "approved")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("PostDecision error = %v; want one naming %q", err, tc.wantErr)
			}
			if errors.Is(err, ErrSettled) {
				t.Errorf("PostDecision error = %v; want one not wrapping ErrSettled", err)
			}
			if errors.Is(err, ErrUnauthorized) != tc.wantUnauth {
				t.Errorf("PostDecision error = %v; errors.Is(err, ErrUnauthorized) = %t; want %t", err, !tc.wantUnauth, tc.wantUnauth)
			}
			if strings.Contains(err.Error(), testToken) || (tc.respBody != "" && strings.Contains(err.Error(), tc.respBody)) {
				t.Errorf("PostDecision error = %q; want none carrying the token or response body", err)
			}
			if len(calls) != tc.wantCalls {
				t.Errorf("PostDecision sent %d requests; want %d", len(calls), tc.wantCalls)
			}
		})
	}
}

func TestPostDecisionRefusesBeforeRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, id, decision, wantErr string
	}{
		{"an empty id is refused", "", "approved", "proposal id is empty"},
		{"an id of spaces is refused as empty", "   ", "approved", "proposal id is empty"},
		{"a decision other than the two is refused", "p-1", "held", "not approved or rejected"},
		{"an empty decision is refused", "p-1", "", "not approved or rejected"},
		{"a decision in another case is refused", "p-1", "Approved", "not approved or rejected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []decisionCall
			client := decisionFake(t, &calls, decisionStatus(http.StatusOK, ""))
			err := PostDecision(context.Background(), client, testBase, testToken, tc.id, tc.decision)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("PostDecision error = %v; want one naming %q", err, tc.wantErr)
			}
			if errors.Is(err, ErrSettled) {
				t.Errorf("PostDecision error = %v; want one not wrapping ErrSettled", err)
			}
			if errors.Is(err, ErrUnauthorized) {
				t.Errorf("PostDecision error = %v; want one not wrapping ErrUnauthorized", err)
			}
			if len(calls) != 0 {
				t.Errorf("PostDecision sent %d requests; want none", len(calls))
			}
		})
	}
}

func TestPostDecisionEscapesID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, id, wantPath string
	}{
		{"a slash in the id is escaped in the path", "p/1", "/v1/proposals/p%2F1/decision"},
		{"surrounding space is trimmed before the id is escaped", " p-1 ", "/v1/proposals/p-1/decision"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []decisionCall
			client := decisionFake(t, &calls, decisionStatus(http.StatusOK, ""))
			if err := PostDecision(context.Background(), client, testBase, testToken, tc.id, "rejected"); err != nil {
				t.Fatalf("PostDecision error = %v; want nil", err)
			}
			if len(calls) != 1 || calls[0].escapedPath != tc.wantPath {
				t.Errorf("PostDecision requests = %+v; want one at %q", calls, tc.wantPath)
			}
		})
	}
}
