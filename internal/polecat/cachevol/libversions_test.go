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

type fakeReply struct {
	status int
	read   io.Reader
	err    error
}

func (f fakeReply) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	if req.URL.Path != "/go/gt.local/devops/@v/list" {
		return nil, errors.New("requested " + req.URL.Path)
	}
	return &http.Response{StatusCode: f.status, Body: io.NopCloser(f.read)}, nil
}

func TestListVersions(t *testing.T) {
	t.Parallel()
	const module, proxy = "gt.local/devops", "http://forgejo:3000/go"
	ok := fakeReply{status: 200, read: strings.NewReader("v1.2.0\nv1.0.0\nv1.2.0\nv1.1.0\n")}
	tests := []struct {
		name, proxy, module string
		transport           http.RoundTripper
		want                []string
		wantErr             string
	}{
		{"a proxy that is not http", "ftp://forgejo/go", module, ok, nil, "not an http or https URL, or carries credentials"},
		{"a proxy with a password", "http://:pw@forgejo/go", module, ok, nil, "not an http or https URL, or carries credentials"},
		{"a module outside gt.local", proxy, "github.com/x/y", ok, nil, `the library Job module "github.com/x/y"`},
		{"a module with whitespace", proxy, "gt.local/a b", ok, nil, `"gt.local/a b"`},
		{"a module with @", proxy, "gt.local/a@v1.0.0", ok, nil, `"gt.local/a@v1.0.0"`},
		{"status 404", proxy, module, fakeReply{status: 404, read: strings.NewReader("secret-body")}, nil, "status 404"},
		{"status 500", proxy, module, fakeReply{status: 500, read: strings.NewReader("secret-body")}, nil, "status 500"},
		{"a transport error", proxy, module, fakeReply{err: errors.New("dial failed")}, nil, "request failed"},
		{"a body that fails on read", proxy, module, fakeReply{status: 200, read: iotest.ErrReader(io.ErrUnexpectedEOF)}, nil, "could not be read"},
		{"a non-version line", proxy, module, fakeReply{status: 200, read: strings.NewReader("v1.0.0\nsecret-body\n")}, nil, "not a version with a leading v"},
		{"an empty list", proxy, module, fakeReply{status: 200, read: strings.NewReader("\n")}, nil, "lists no published version"},
		{"a valid listing", proxy, module, ok, []string{"v1.0.0", "v1.1.0", "v1.2.0"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ListVersions(context.Background(), &http.Client{Transport: tc.transport}, tc.proxy, tc.module)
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
		"version": {"gt.local/a": {"v1.0.0", "v1.1.0", "v1.2.0"}, "gt.local/b": {"v1.0.0"}},
		"module":  {"gt.local/a": {"v1.0.0", "v1.1.0"}, "gt.local/b": {"v1.0.0"}, "gt.local/c": {"v1.0.0"}},
	} {
		if VersionsKey(m) == VersionsKey(a) {
			t.Errorf("a new %s left the key", name)
		}
	}
	if VersionsKey(nil) == "" {
		t.Error("the empty map gave an empty key")
	}
}
