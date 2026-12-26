package presubmit

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHookPatternError(t *testing.T) {
	t.Parallel()
	const body = "package makegate\n\nfunc TestIntegrationPrePushRefs(t *testing.T) {}\n"
	const tagged = "//go:build integration\n\n" + body
	for _, tt := range []struct {
		name    string
		files   map[string]string
		pattern string
		wantErr string
	}{
		{"tagged match", map[string]string{"x_test.go": tagged}, "^TestIntegrationPrePush", ""},
		{"pattern matches no test", map[string]string{"x_test.go": tagged}, "^TestRenamed", "matches no Test"},
		{"only untagged match", map[string]string{"x_test.go": body}, "^TestIntegrationPrePush", "matches no Test"},
		{"unparsable file", map[string]string{"x_test.go": "package makegate\nfunc TestX() {"}, "^TestIntegrationPrePush", "x_test.go"},
		{"unparsable sibling after tagged match", map[string]string{
			"a_test.go": tagged,
			"b_test.go": "package makegate\nfunc TestX() {",
		}, "^TestIntegrationPrePush", "b_test.go"},
		{"unparsable pattern", map[string]string{"x_test.go": tagged}, "[", "missing closing"},
	} {
		err := hookPatternError(tt.files, tt.pattern)
		if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
			t.Errorf("%s: err = %v, want one naming %q or nil", tt.name, err, tt.wantErr)
		}
	}
}

// brokenHookFS fails Open for the named paths with the mapped error, so a directory or file read through it fails with that cause.
type brokenHookFS struct {
	fs.FS
	fail map[string]error
}

func (b brokenHookFS) Open(name string) (fs.File, error) {
	if err, ok := b.fail[name]; ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return b.FS.Open(name)
}

// TestHookTestsPatternMatchesATest holds every hookTestRules pattern to a Test function in an integration-tagged file of its package (gt-i0842r): CheckHookTests passes on the tree, and every refusal and read or parse error is driven over an in-memory repo.
func TestHookTestsPatternMatchesATest(t *testing.T) {
	t.Parallel()
	if err := CheckHookTests(os.DirFS("../..")); err != nil {
		t.Fatalf("CheckHookTests on tree: %v", err)
	}
	const body = "package makegate\n\nfunc TestIntegrationPrePushRefs(t *testing.T) {}\n"
	const file = "internal/makegate/prepush_integration_test.go"
	tagged := fstest.MapFS{file: {Data: []byte("//go:build integration\n\n" + body)}}
	dirReadErr := errors.New("directory read failed")
	fileReadErr := errors.New("file read failed")
	for _, tt := range []struct {
		name    string
		repo    fs.FS
		wantErr string
		cause   error
	}{
		{"tagged match", tagged, "", nil},
		{"pattern matches no test", fstest.MapFS{file: {Data: []byte("//go:build integration\n\npackage makegate\n\nfunc TestRenamed(t *testing.T) {}\n")}}, "matches no Test", nil},
		{"only untagged match", fstest.MapFS{file: {Data: []byte(body)}}, "matches no Test", nil},
		{"failing directory read", brokenHookFS{FS: fstest.MapFS{}, fail: map[string]error{"internal/makegate": dirReadErr}}, "reading internal/makegate", dirReadErr},
		{"failing file read", brokenHookFS{FS: tagged, fail: map[string]error{file: fileReadErr}}, "reading " + file, fileReadErr},
		{"unparsable file", fstest.MapFS{file: {Data: []byte("package makegate\nfunc TestIntegrationPrePush() {")}}, file, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckHookTests(tt.repo)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CheckHookTests() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), ".githooks/") || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CheckHookTests() = %v, want error naming rule .githooks/ and %q", err, tt.wantErr)
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) {
				t.Errorf("CheckHookTests() = %v, want cause %v", err, tt.cause)
			}
		})
	}
}
