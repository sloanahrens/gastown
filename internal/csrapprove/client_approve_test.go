package csrapprove

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	settleToken = "settle-fake-token"
	settleApply = "gt-deployer-apply"
	settlePath  = "/apis/certificates.k8s.io/v1/certificatesigningrequests/gt-deployer-apply"
	settleGet   = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"}]}}`
)

// settleFake serves the GET and records each request; the PUT body is kept.
type settleFake struct {
	getStatus, putStatus int
	getBody              string
	getReadErr, putErr   error
	calls                []string
	putType              string
	putBody              []byte
}

func (f *settleFake) Do(r *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Method == http.MethodGet {
		var body io.Reader = strings.NewReader(f.getBody)
		if f.getReadErr != nil {
			body = iotest.ErrReader(f.getReadErr)
		}
		return &http.Response{StatusCode: f.getStatus, Body: io.NopCloser(body)}, nil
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

func failEncode(any) ([]byte, error) { return nil, errors.New("encode failed") }

func TestSettle(t *testing.T) {
	t.Parallel()
	const approved = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"},{"type":"Approved","status":"True","reason":"GtAutomaticRenewal","message":"renew 2027"}]}}`
	const denied = `{"metadata":{"name":"gt-deployer-apply","resourceVersion":"41"},"spec":{"username":"gt-deployer-apply","extra":"kept"},"status":{"conditions":[{"type":"Failed","status":"True"},{"type":"Denied","status":"True","reason":"GtAutomaticRenewal","message":"renew 2027"}]}}`
	for _, tc := range []struct {
		name                 string
		call                 func(Client, context.Context, string, string) error
		req                  string
		getStatus, putStatus int
		getBody              string
		getReadErr, putErr   error
		tokErr               error
		base                 string
		marshal              func(any) ([]byte, error)
		calls                int
		want, wantErr        string
	}{
		{name: "approve appends Approved and keeps fields", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, calls: 2, want: approved},
		{name: "deny appends Denied", call: Client.Deny, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, calls: 2, want: denied},
		{name: "name outside the two is refused", call: Client.Approve, req: "gt-bird-read", getStatus: 200, putStatus: 200, getBody: settleGet, wantErr: "not a renewable identity name"},
		{name: "GET status 404", call: Client.Approve, req: settleApply, getStatus: 404, putStatus: 200, getBody: settleGet, calls: 1, wantErr: "get signing request: status 404"},
		{name: "GET status 409 is not a conflict", call: Client.Approve, req: settleApply, getStatus: 409, putStatus: 200, getBody: settleGet, calls: 1, wantErr: "get signing request: status 409"},
		{name: "PUT status 403", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 403, getBody: settleGet, calls: 2, wantErr: "put approval: status 403"},
		{name: "PUT status 409", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 409, getBody: settleGet, calls: 2, wantErr: "put approval: signing request changed since it was read"},
		{name: "GET body not JSON", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: "not json", calls: 1, wantErr: "get signing request: decode body"},
		{name: "GET body without status", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: `{"metadata":{"name":"gt-deployer-apply"}}`, calls: 1, wantErr: "get signing request: no status conditions list"},
		{name: "GET body read fails", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getReadErr: errors.New("read failed"), calls: 1, wantErr: "get signing request: read body"},
		{name: "PUT body fails to encode", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, marshal: failEncode, calls: 1, wantErr: "put approval: encode request"},
		{name: "PUT transport error", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, putErr: errors.New("dial failed"), calls: 2, wantErr: "put approval: send request"},
		{name: "token error", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, tokErr: errors.New("token unavailable"), wantErr: "read token"},
		{name: "bad base URL", call: Client.Approve, req: settleApply, getStatus: 200, putStatus: 200, getBody: settleGet, base: "://bad", wantErr: "build request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &settleFake{getStatus: tc.getStatus, putStatus: tc.putStatus, getBody: tc.getBody, getReadErr: tc.getReadErr, putErr: tc.putErr}
			base := tc.base
			if base == "" {
				base = "https://cluster.test"
			}
			c := Client{Base: base, Token: func() (string, error) { return settleToken, tc.tokErr }, HTTP: f, marshal: tc.marshal}
			err := tc.call(c, context.Background(), tc.req, "renew 2027")
			if len(f.calls) != tc.calls {
				t.Fatalf("requests = %q, want %d", f.calls, tc.calls)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("settle() error = %v, want error holding %q", err, tc.wantErr)
				}
				for _, leak := range []string{settleToken, base, tc.getBody} {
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
