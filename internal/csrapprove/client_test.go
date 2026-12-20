package csrapprove_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
)

const fakeToken = "fixed-fake-token"

type doer func(*http.Request) (*http.Response, error)

func (f doer) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestList(t *testing.T) {
	t.Parallel()
	const base, path = "https://cluster.test", "/apis/certificates.k8s.io/v1/certificatesigningrequests"
	const two = `{"items":[{"metadata":{"name":"gt-deployer-ops"},"spec":{"username":"gt-deployer-ops","signerName":"kubernetes.io/kube-apiserver-client","usages":["client auth","digital signature"],"expirationSeconds":86400,"request":"YWJj"},"status":{"conditions":[{"type":"Approved","status":"True"}],"certificate":"Y2VydA=="}},{"metadata":{"name":"gt-deployer-apply"},"spec":{"username":"system:serviceaccount:gt:daemon","signerName":"example.com/signer","usages":["cert sign"],"expirationSeconds":3600,"request":"ZGVm"},"status":{"conditions":[{"type":"Denied","status":"True"},{"type":"Failed","status":"True"}]}}]}`
	for _, tc := range []struct {
		name          string
		status        int
		body, base    string
		tokErr, doErr error
		want          []csrapprove.Request
		wantErr       string
	}{
		{"two items map every field", 200, two, "", nil, nil, []csrapprove.Request{
			{Name: "gt-deployer-ops", Username: "gt-deployer-ops", SignerName: "kubernetes.io/kube-apiserver-client", Usages: []string{"client auth", "digital signature"}, ExpirationSeconds: 86400, Request: "YWJj", Approved: true, Issued: true},
			{Name: "gt-deployer-apply", Username: "system:serviceaccount:gt:daemon", SignerName: "example.com/signer", Usages: []string{"cert sign"}, ExpirationSeconds: 3600, Request: "ZGVm", Denied: true, Failed: true},
		}, ""},
		{"denied condition with status False", 200, `{"items":[{"metadata":{"name":"gt-deployer-ops"},"status":{"conditions":[{"type":"Denied","status":"False"}]}}]}`, "", nil, nil, []csrapprove.Request{{Name: "gt-deployer-ops"}}, ""},
		{"empty list returns empty slice", 200, `{"items":[]}`, "", nil, nil, []csrapprove.Request{}, ""},
		{"status 403 errors naming status", 403, "body-secret", "", nil, nil, nil, "403"},
		{"status 500 errors naming status", 500, "body-secret", "", nil, nil, nil, "500"},
		{"body that is not JSON", 200, "not json", "", nil, nil, nil, "decode"},
		{"paged list is refused", 200, `{"metadata":{"continue":"next"},"items":[{"metadata":{"name":"a"}}]}`, "", nil, nil, nil, "paged"},
		{"token error", 200, "", "", errors.New("token unavailable"), nil, nil, "token unavailable"},
		{"Do error", 200, "", "", nil, errors.New("dial failed"), nil, "send list request"},
		{"bad base URL", 200, "", "://bad", nil, nil, nil, "build list request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseURL := tc.base
			if baseURL == "" {
				baseURL = base
			}
			c := csrapprove.Client{
				Base:  baseURL,
				Token: func() (string, error) { return fakeToken, tc.tokErr },
				HTTP: doer(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet || r.URL.Path != path {
						t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.Path, path)
					}
					if got := r.Header.Get("Authorization"); got != "Bearer "+fakeToken {
						t.Errorf("Authorization = %q, want the bearer token", got)
					}
					if got := r.Header.Get("Accept"); got != "application/json" {
						t.Errorf("Accept = %q, want application/json", got)
					}
					if tc.doErr != nil {
						return nil, tc.doErr
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				}),
			}
			got, err := c.List(context.Background())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("List() error = %v, want error holding %q", err, tc.wantErr)
				}
				for _, leak := range []string{fakeToken, baseURL, tc.body} {
					if leak != "" && strings.Contains(err.Error(), leak) {
						t.Errorf("List() error = %q contains %q", err, leak)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("List() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestListReadsTokenEveryCall(t *testing.T) {
	t.Parallel()
	tokens := []string{fakeToken, "rotated-fake-token"}
	var auths []string
	c := csrapprove.Client{
		Base: "https://cluster.test",
		Token: func() (string, error) {
			tok := tokens[0]
			tokens = tokens[1:]
			return tok, nil
		},
		HTTP: doer(func(r *http.Request) (*http.Response, error) {
			auths = append(auths, r.Header.Get("Authorization"))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
		}),
	}
	for i := 0; i < 2; i++ {
		if _, err := c.List(context.Background()); err != nil {
			t.Fatalf("List() call %d error = %v", i+1, err)
		}
	}
	if !reflect.DeepEqual(auths, []string{"Bearer " + fakeToken, "Bearer rotated-fake-token"}) {
		t.Fatalf("Authorization headers = %q", auths)
	}
}
