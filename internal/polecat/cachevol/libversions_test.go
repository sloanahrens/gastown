package cachevol

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// listPath is the proxy-protocol path the test module must request under /go.
const listPath = "/go/gt.local/devops/@v/list"

// fakeReply is a RoundTripper that builds a fresh reader per call, so parallel subtests share no
// reader, and pins the path the proxy-protocol request must carry.
type fakeReply struct {
	status  int
	body    string
	readErr error
	err     error
}

func (f fakeReply) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path != listPath {
		return nil, errors.New("requested " + req.URL.Path)
	}
	if f.err != nil {
		return nil, f.err
	}
	var r io.Reader = strings.NewReader(f.body)
	if f.readErr != nil {
		r = iotest.ErrReader(f.readErr)
	}
	return &http.Response{StatusCode: f.status, Body: io.NopCloser(r)}, nil
}

func TestListVersions(t *testing.T) {
	t.Parallel()
	const module, proxy = "gt.local/devops", "http://forgejo:3000/go"
	tests := []struct {
		name, proxy, module string
		reply               http.RoundTripper
		want                []string
		wantErr             string
	}{
		{"a proxy that is not http", "ftp://forgejo/go", module, fakeReply{}, nil, "not an http or https URL, or carries credentials"},
		{"a proxy with a password", "http://:pw@forgejo/go", module, fakeReply{}, nil, "not an http or https URL, or carries credentials"},
		{"a module outside gt.local", proxy, "github.com/x/y", fakeReply{}, nil, "cannot be listed"},
		{"a module with whitespace", proxy, "gt.local/a b", fakeReply{}, nil, "cannot be listed"},
		{"a module with @", proxy, "gt.local/a@v1.0.0", fakeReply{}, nil, "cannot be listed"},
		{"status 404", proxy, module, fakeReply{status: 404, body: "secret-body"}, nil, "status 404"},
		{"status 500", proxy, module, fakeReply{status: 500, body: "secret-body"}, nil, "status 500"},
		{"a transport error", proxy, module, fakeReply{err: errors.New("dial failed")}, nil, "request failed"},
		{"a body that fails on read", proxy, module, fakeReply{status: 200, readErr: io.ErrUnexpectedEOF}, nil, "could not be read"},
		{"a body over the cap", proxy, module, fakeReply{status: 200, body: strings.Repeat("v1.0.0\n", maxVersionListBytes/len("v1.0.0\n")+1)}, nil, "larger than"},
		{"a non-version line", proxy, module, fakeReply{status: 200, body: "v1.0.0\nsecret-body\n"}, nil, "not a version with a leading v"},
		{"an empty list", proxy, module, fakeReply{status: 200, body: "\n"}, nil, "lists no published version"},
		{"a valid listing", proxy, module, fakeReply{status: 200, body: "v1.2.0\nv1.0.0\nv1.2.0\nv1.1.0\n"}, []string{"v1.0.0", "v1.1.0", "v1.2.0"}, ""},
		{"a valid listing sorts by semver", proxy, module, fakeReply{status: 200, body: "v1.10.0\nv1.2.0\nv1.1.0\n"}, []string{"v1.1.0", "v1.2.0", "v1.10.0"}, ""},
		{"CRLF lines and a trailing-slash proxy", "http://forgejo:3000/go/", module, fakeReply{status: 200, body: "v1.1.0\r\nv1.0.0\r\n"}, []string{"v1.0.0", "v1.1.0"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ListVersions(context.Background(), &http.Client{Transport: tc.reply}, tc.proxy, tc.module)
			if tc.wantErr == "" {
				if err != nil || !slices.Equal(got, tc.want) {
					t.Fatalf("ListVersions = %v, %v, want %v", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ListVersions = %v, %v, want an error naming %q", got, err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.module) || strings.Contains(err.Error(), "secret-body") {
				t.Fatalf("error %q: want module %q and no reply body", err, tc.module)
			}
		})
	}
}

func TestVersionsKey(t *testing.T) {
	t.Parallel()
	a := map[string][]string{"gt.local/a": {"v1.0.0", "v1.1.0"}, "gt.local/b": {"v1.0.0"}}
	if b := map[string][]string{"gt.local/b": {"v1.0.0"}, "gt.local/a": {"v1.1.0", "v1.0.0"}}; VersionsKey(a) != VersionsKey(b) {
		t.Error("map order changed the key")
	}
	for name, m := range map[string]map[string][]string{
		"version":            {"gt.local/a": {"v1.0.0", "v1.1.0", "v1.2.0"}, "gt.local/b": {"v1.0.0"}},
		"module":             {"gt.local/a": {"v1.0.0", "v1.1.0"}, "gt.local/b": {"v1.0.0"}, "gt.local/c": {"v1.0.0"}},
		"versionless module": {"gt.local/a": {"v1.0.0", "v1.1.0"}, "gt.local/b": {"v1.0.0"}, "gt.local/c": {}},
	} {
		if VersionsKey(m) == VersionsKey(a) {
			t.Errorf("a new %s left the key", name)
		}
	}
	if VersionsKey(nil) == "" {
		t.Error("the empty map gave an empty key")
	}
}
