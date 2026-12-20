package csrapprove_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
)

const (
	settlePath = "/apis/certificates.k8s.io/v1/certificatesigningrequests/gt-deployer-apply"
	settleGet  = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"}]}}`
)

// settleFake serves the GET and records each request; the PUT body is kept.
type settleFake struct {
	getStatus, putStatus int
	getBody              string
	putErr               error
	calls                []string
	putType              string
	putBody              []byte
}

func (f *settleFake) Do(r *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Method == http.MethodGet {
		return &http.Response{StatusCode: f.getStatus, Body: io.NopCloser(strings.NewReader(f.getBody))}, nil
	}
	f.putType = r.Header.Get("Content-Type")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	f.putBody = body
	if f.putErr != nil {
		return nil, f.putErr
	}
	return &http.Response{StatusCode: f.putStatus, Body: io.NopCloser(strings.NewReader("put-response-body"))}, nil
}

func TestSettle(t *testing.T) {
	t.Parallel()
	const approved = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"},{"type":"Approved","status":"True","reason":"GtAutomaticRenewal","message":"renew 2027"}]}}`
	const denied = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"},{"type":"Denied","status":"True","reason":"GtAutomaticRenewal","message":"renew 2027"}]}}`
	for _, tc := range []struct {
		name                 string
		call                 func(csrapprove.Client, context.Context, string, string) error
		req                  string
		getStatus, putStatus int
		getBody              string
		putErr, tokErr       error
		base                 string
		calls                int
		want, wantErr        string
	}{
		{"approve appends Approved and keeps fields", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, settleGet, nil, nil, "", 2, approved, ""},
		{"deny appends Denied", csrapprove.Client.Deny, "gt-deployer-apply", 200, 200, settleGet, nil, nil, "", 2, denied, ""},
		{"name outside the two is refused", csrapprove.Client.Approve, "gt-bird-read", 200, 200, settleGet, nil, nil, "", 0, "", "not a renewable identity name"},
		{"GET status 404", csrapprove.Client.Approve, "gt-deployer-apply", 404, 200, settleGet, nil, nil, "", 1, "", "get signing request: status 404"},
		{"PUT status 403", csrapprove.Client.Approve, "gt-deployer-apply", 200, 403, settleGet, nil, nil, "", 2, "", "put approval: status 403"},
		{"PUT status 409", csrapprove.Client.Approve, "gt-deployer-apply", 200, 409, settleGet, nil, nil, "", 2, "", "changed since it was read"},
		{"GET body not JSON", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, "not json", nil, nil, "", 1, "", "get signing request: decode body"},
		{"GET body without status", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, `{"metadata":{"name":"gt-deployer-apply"}}`, nil, nil, "", 1, "", "no status conditions list"},
		{"PUT transport error", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, settleGet, errors.New("dial failed"), nil, "", 2, "", "put approval: send request"},
		{"token error", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, settleGet, nil, errors.New("token unavailable"), "", 0, "", "read token"},
		{"bad base URL", csrapprove.Client.Approve, "gt-deployer-apply", 200, 200, settleGet, nil, nil, "://bad", 0, "", "build request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &settleFake{getStatus: tc.getStatus, putStatus: tc.putStatus, getBody: tc.getBody, putErr: tc.putErr}
			base := tc.base
			if base == "" {
				base = "https://cluster.test"
			}
			c := csrapprove.Client{Base: base, Token: func() (string, error) { return fakeToken, tc.tokErr }, HTTP: f}
			err := tc.call(c, context.Background(), tc.req, "renew 2027")
			if len(f.calls) != tc.calls {
				t.Fatalf("requests = %q, want %d", f.calls, tc.calls)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("settle() error = %v, want error holding %q", err, tc.wantErr)
				}
				for _, leak := range []string{fakeToken, base, tc.getBody} {
					if leak != "" && strings.Contains(err.Error(), leak) {
						t.Errorf("settle() error = %q contains %q", err, leak)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("settle() error = %v", err)
			}
			if want := []string{"GET " + settlePath, "PUT " + settlePath + "/approval"}; !reflect.DeepEqual(f.calls, want) {
				t.Fatalf("requests = %q, want %q", f.calls, want)
			}
			if f.putType != "application/json" {
				t.Errorf("PUT Content-Type = %q, want application/json", f.putType)
			}
			var got, want any
			if err := json.Unmarshal(f.putBody, &got); err != nil {
				t.Fatalf("PUT body is not JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatalf("test want is not JSON: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("PUT body = %s, want %s", f.putBody, tc.want)
			}
		})
	}
}
