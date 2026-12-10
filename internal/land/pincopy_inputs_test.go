package land

import (
	"errors"
	"strings"
	"testing"
)

// pinDiff is a PinDiffer that returns fixed paths or a fixed error.
type pinDiff struct {
	paths []string
	err   error
}

func (d pinDiff) DiffNameOnly(_, _ string) ([]string, error) { return d.paths, d.err }

// TestPinInputsUntouched: a landing that changes no trust path passes; one that
// changes a file named exactly or under a trust directory (with or without a
// trailing slash) is refused naming that path, while a bare prefix and a
// different case pass; no trust paths and a diff failure are refused (gt-ol09pa).
func TestPinInputsUntouched(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		paths, trust []string
		err          error
		want         string
	}{
		{"no trust path changed", []string{"src/a.go"}, []string{"pin/main.go"}, nil, ""},
		{"exact trust path", []string{"pin/main.go"}, []string{"pin/main.go"}, nil, "pin/main.go"},
		{"under a trust directory", []string{"internal/git/git.go"}, []string{"internal/git"}, nil, "internal/git/git.go"},
		{"under a trust directory with a trailing slash", []string{"internal/git/git.go"}, []string{"internal/git/"}, nil, "internal/git/git.go"},
		{"string prefix only", []string{"pinx/main.go"}, []string{"pin"}, nil, ""},
		{"different case", []string{"pin/Main.go"}, []string{"pin/main.go"}, nil, ""},
		{"a test file under a trust directory passes", []string{"pkg/hostmanifest/values_test.go"}, []string{"pkg/hostmanifest/"}, nil, ""},
		{"a test file beside a changed source file is refused naming the source", []string{"pkg/hostmanifest/values_test.go", "pkg/hostmanifest/values.go"}, []string{"pkg/hostmanifest/"}, nil, "pkg/hostmanifest/values.go"},
		{"testdata under a trust directory is refused", []string{"pkg/hostmanifest/testdata/a.toml"}, []string{"pkg/hostmanifest/"}, nil, "pkg/hostmanifest/testdata/a.toml"},
		{"a name that only contains _test is refused", []string{"cmd/gt-host/my_test_helper.go"}, []string{"cmd/gt-host/"}, nil, "cmd/gt-host/my_test_helper.go"},
		{"empty trust paths", []string{"x"}, []string{}, nil, "no trust paths given"},
		{"nil trust paths", []string{"x"}, nil, nil, "no trust paths given"},
		{"diff failure", nil, []string{"pin/"}, errors.New("diff failed"), "diff failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &pinDiff{paths: tc.paths, err: tc.err}
			err := PinInputsUntouched(d, "base", "merged", tc.trust)
			if tc.want == "" && err != nil {
				t.Fatalf("PinInputsUntouched = %v, want nil", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("PinInputsUntouched = %v, want error naming %q", err, tc.want)
			}
		})
	}
}
