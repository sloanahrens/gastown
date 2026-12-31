package land

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

var errFakeRead = errors.New("simulated read failure")

type failedTestFake struct {
	files   map[string]map[string]string
	changed []string
	fail    string
}

func (f failedTestFake) ShowFileAtRev(ref, file string) (string, error) {
	if f.fail == "show" {
		return "", errFakeRead
	}
	if f.fail == "nomodule" {
		return "go 1.24\n", nil
	}
	return f.files[ref][file], nil
}

func (f failedTestFake) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if f.fail == "grep" || f.fail == "grep-"+rev {
		return nil, errFakeRead
	}
	var out []string
	for p, t := range f.files[rev] {
		if strings.Contains(t, needles[0]) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f failedTestFake) DiffNameOnly(string, string) ([]string, error) {
	if f.fail == "diff" {
		return nil, errFakeRead
	}
	return f.changed, nil
}

// TestFailedTestFacts: OnBase and FileChanged come from the three reads; an unresolvable test stays unknown for both, and each failed read returns its error.
func TestFailedTestFacts(t *testing.T) {
	t.Parallel()
	base := map[string]string{"go.mod": "module example.com/m\n", "root_test.go": "func TestRoot(", "pkg/old_test.go": "func TestOld(",
		"pkg/chg_test.go": "func TestChanged(", "other/x_test.go": "func TestElsewhere(", "pkg/main.go": "func TestInMain("}
	head := maps.Clone(base)
	head["pkg/new_test.go"] = "func TestNew("
	files := map[string]map[string]string{"base": base, "head": head}
	changed := []string{"pkg/chg_test.go", "pkg/new_test.go"}
	const pkg = "example.com/m/pkg"
	for _, tc := range []struct {
		name, pkg, test, onBase, changed, fail string
	}{
		{"existing test in an unchanged file", pkg, "TestOld", "yes", "no", ""},
		{"existing test in a changed file", pkg, "TestChanged", "yes", "yes", ""},
		{"new test", pkg, "TestNew", "no", "yes", ""},
		{"test in the module root package", "example.com/m", "TestRoot", "yes", "no", ""},
		{"declaration only in another package directory", pkg, "TestElsewhere", "unknown", "unknown", ""},
		{"declaration only in a non-test file", pkg, "TestInMain", "unknown", "unknown", ""},
		{"package outside the module", "example.com/other/pkg", "TestOld", "unknown", "unknown", ""},
		{"name declared nowhere", pkg, "TestGhost", "unknown", "unknown", ""},
		{"empty test name", pkg, "", "unknown", "unknown", ""},
		{"go.mod read fails", pkg, "TestOld", "unknown", "unknown", "show"},
		{"go.mod has no module line", pkg, "TestOld", "unknown", "unknown", "nomodule"},
		{"base grep fails", pkg, "TestOld", "unknown", "unknown", "grep"},
		{"head grep fails", pkg, "TestNew", "unknown", "unknown", "grep-head"},
		{"diff fails", pkg, "TestOld", "yes", "unknown", "diff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := failedTestFake{files: files, changed: changed, fail: tc.fail}
			in := []FailedTest{{Pkg: tc.pkg, Test: tc.test}}
			got, err := failedTestFacts(fake, "base", "head", in)
			want := []FailedTest{{Pkg: tc.pkg, Test: tc.test, OnBase: tc.onBase, FileChanged: tc.changed}}
			if (err != nil) != (tc.fail != "") || (err != nil && tc.fail != "nomodule" && !errors.Is(err, errFakeRead)) {
				t.Errorf("failedTestFacts() error = %v, fail %q", err, tc.fail)
			}
			if !slices.Equal(got, want) {
				t.Errorf("failedTestFacts() = %v, want %v", got, want)
			}
			if in[0].OnBase != "" || in[0].FileChanged != "" {
				t.Errorf("failedTestFacts() mutated its input: %v", in[0])
			}
		})
	}
}
