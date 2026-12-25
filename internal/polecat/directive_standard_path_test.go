package polecat

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// unCopiedStandardPaths returns the test-engineering.md paths the directive names
// that no COPY in the Dockerfile lands at. A directive naming none is an error.
func unCopiedStandardPaths(directive, dockerfile string) ([]string, error) {
	named := regexp.MustCompile(`[\w./-]*test-engineering\.md`).FindAllString(directive, -1)
	if len(named) == 0 {
		return nil, errors.New("directive names no test-engineering.md path")
	}
	copied := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(dockerfile, "\\\n", " "), "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[0] == "COPY" {
			copied[f[len(f)-1]] = true
		}
	}
	var missing []string
	for _, p := range named {
		if !copied[p] {
			missing = append(missing, p)
		}
	}
	return missing, nil
}

// TestDirectiveStandardPathIsInTheImage fails when directives/polecat.md names a
// standard path that deploy/polecat/Dockerfile does not COPY to (gt-dut5f2).
func TestDirectiveStandardPathIsInTheImage(t *testing.T) {
	t.Parallel()
	directive, err := os.ReadFile("../../directives/polecat.md")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile, err := os.ReadFile("../../deploy/polecat/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	missing, err := unCopiedStandardPaths(string(directive), string(dockerfile))
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		t.Errorf("directive names %q but the image has no COPY to it: a seat cannot read the standard", missing)
	}
}

// TestUnCopiedStandardPaths drives each branch of the check.
func TestUnCopiedStandardPaths(t *testing.T) {
	t.Parallel()
	const dockerfile = "COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md\n"
	cases := []struct {
		name, directive string
		want            []string
		wantErr         bool
	}{
		{name: "uncopied path is reported", directive: "see docs/standards/test-engineering.md", want: []string{"docs/standards/test-engineering.md"}},
		{name: "copied path passes", directive: "see /etc/gt/test-engineering.md"},
		{name: "no standard path is refused", directive: "names none", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := unCopiedStandardPaths(tc.directive, dockerfile)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %t", err, tc.wantErr)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("missing = %q, want %q", got, tc.want)
			}
		})
	}
}
