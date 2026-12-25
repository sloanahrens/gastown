package testpolicy

import (
	"errors"
	"fmt"
	"go/build/constraint"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const allowedBuildTags = " integration unix linux darwin windows race fixturecount "

func TestTestFilesUseKnownBuildTags(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	if err := CheckTestBuildTags(root); err != nil {
		t.Error(err)
	}
	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ body, want string }{
		{"//go:build integration || e2e\n\npackage x\n", `x_test.go: build tag "e2e"`},
		{"//go:build integration &&\n\npackage x\n", "x_test.go:"},
		{"package x\n", "no _test.go"},
		{"", "x_test.go"},
	} {
		dir := t.TempDir()
		if tc.body == "" {
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "x_test.go")); err != nil {
				t.Fatal(err)
			}
		} else {
			write(dir, "x_test.go", tc.body)
		}
		if err := CheckTestBuildTags(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("body %q: err = %v, want %q", tc.body, err, tc.want)
		}
	}
	skip := t.TempDir()
	write(skip, "testdata/bad_test.go", "//go:build e2e\n\npackage x\n")
	write(skip, "vendor/bad_test.go", "//go:build e2e\n\npackage x\n")
	if err := CheckTestBuildTags(skip); err == nil || !strings.Contains(err.Error(), "no _test.go") {
		t.Errorf("testdata and vendor must be skipped: %v", err)
	}
	if err := CheckTestBuildTags(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing root must fail")
	}
}

// CheckTestBuildTags reports any _test.go file under root (testdata and vendor excluded) whose //go:build line names an unset tag, fails to parse, cannot be read, or when none carries one.
func CheckTestBuildTags(root string) error {
	var bad []error
	tagged := false
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && skipForGoTool(d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(data), "\n") {
			if constraint.IsGoBuild(line) {
				tagged = true
				if _, err := constraint.Parse(line); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				expr := strings.TrimSpace(strings.TrimPrefix(line, "//go:build"))
				for _, tag := range strings.FieldsFunc(expr, func(r rune) bool { return strings.ContainsRune("!&|() \t", r) }) {
					if !strings.Contains(allowedBuildTags, " "+tag+" ") {
						bad = append(bad, fmt.Errorf("%s: build tag %q is set by no tier", path, tag))
					}
				}
				break
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if !tagged {
		bad = append(bad, fmt.Errorf("no _test.go file under %s has a //go:build line", root))
	}
	return errors.Join(bad...)
}
