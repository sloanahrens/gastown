package presubmit

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strings"
	"testing"
)

// hookPatternError returns why pattern matches no top-level Test function in an integration-tagged file among files; a parse or pattern error is returned, never read as no match.
func hookPatternError(files map[string]string, pattern string) error {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return err
	}
	for name, text := range files {
		src := []byte(text)
		parsed, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if !IntegrationTagged(src) {
			continue
		}
		for _, d := range parsed.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && isTestFunc(fd) && re.MatchString(fd.Name.Name) {
				return nil
			}
		}
	}
	return fmt.Errorf("pattern %q matches no Test function in an integration-tagged test file", pattern)
}

func TestHookPatternError(t *testing.T) {
	t.Parallel()
	const body = "package makegate\n\nfunc TestIntegrationPrePushRefs(t *testing.T) {}\n"
	const tagged = "//go:build integration\n\n" + body
	for _, tt := range []struct{ name, src, pattern, wantErr string }{
		{"tagged match", tagged, "^TestIntegrationPrePush", ""},
		{"pattern matches no test", tagged, "^TestRenamed", "matches no Test"},
		{"only untagged match", body, "^TestIntegrationPrePush", "matches no Test"},
		{"unparsable file", "package makegate\nfunc TestX() {", "^TestIntegrationPrePush", "x_test.go"},
		{"unparsable pattern", tagged, "[", "missing closing"},
	} {
		err := hookPatternError(map[string]string{"x_test.go": tt.src}, tt.pattern)
		if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
			t.Errorf("%s: err = %v, want one naming %q or nil", tt.name, err, tt.wantErr)
		}
	}
}

// TestHookTestsPatternMatchesATest holds every hookTestRules pattern to a Test function in an integration-tagged file of its package (gt-i0842r).
func TestHookTestsPatternMatchesATest(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	entries, err := os.ReadDir("../makegate")
	if err != nil {
		t.Fatalf("reading ../makegate: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
			src, err := os.ReadFile("../makegate/" + e.Name())
			if err != nil {
				t.Fatalf("reading %s: %v", e.Name(), err)
			}
			files[e.Name()] = string(src)
		}
	}
	for _, r := range hookTestRules {
		if r.pkg != "./internal/makegate" {
			t.Fatalf("rule %s: package %q is not read by this guard", r.prefix, r.pkg)
		}
		if err := hookPatternError(files, r.pattern); err != nil {
			t.Errorf("rule %s: %v", r.prefix, err)
		}
	}
}
