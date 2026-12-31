package land

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

type failedTestRepo interface {
	GrepFilesAtRev(rev string, needles ...string) ([]string, error)
	ShowFileAtRev(ref, file string) (string, error)
	DiffNameOnly(base, head string) ([]string, error)
}

// failedTestFacts copies tests, filling OnBase and FileChanged from three reads; a failed read returns its error with what it could not judge unknown.
func failedTestFacts(repo failedTestRepo, base, head string, tests []FailedTest) ([]FailedTest, error) {
	out := slices.Clone(tests)
	for i := range out {
		out[i].OnBase, out[i].FileChanged = "unknown", "unknown"
	}
	gomod, err := repo.ShowFileAtRev(base, "go.mod")
	if err != nil {
		return out, fmt.Errorf("failed test facts: read go.mod at base: %w", err)
	}
	module := ""
	for _, line := range strings.Split(gomod, "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "module" {
			module = strings.Trim(f[1], "\"`")
			break
		}
	}
	if module == "" {
		return out, fmt.Errorf("failed test facts: go.mod has no module line")
	}
	declaring := make([]string, len(out))
	for i := range out {
		if dir, ok := packageDir(out[i].Pkg, module); ok && out[i].Test != "" {
			needle := "func " + out[i].Test + "("
			baseFiles, err := repo.GrepFilesAtRev(base, needle)
			if err != nil {
				return out, fmt.Errorf("failed test facts: grep %s at base: %w", out[i].Test, err)
			}
			if declaring[i] = declaringTestFile(baseFiles, dir); declaring[i] != "" {
				out[i].OnBase = "yes"
				continue
			}
			headFiles, err := repo.GrepFilesAtRev(head, needle)
			if err != nil {
				return out, fmt.Errorf("failed test facts: grep %s at head: %w", out[i].Test, err)
			}
			if declaring[i] = declaringTestFile(headFiles, dir); declaring[i] != "" {
				out[i].OnBase = "no"
			}
		}
	}
	changed, err := repo.DiffNameOnly(base, head)
	if err != nil {
		return out, fmt.Errorf("failed test facts: diff %s..%s: %w", base, head, err)
	}
	for i := range out {
		if declaring[i] != "" {
			out[i].FileChanged = "no"
			if slices.Contains(changed, declaring[i]) {
				out[i].FileChanged = "yes"
			}
		}
	}
	return out, nil
}
func packageDir(pkg, module string) (string, bool) {
	if pkg == module {
		return ".", true
	}
	rest, ok := strings.CutPrefix(pkg, module+"/")
	return rest, ok && rest != ""
}
func declaringTestFile(paths []string, dir string) string {
	slices.Sort(paths)
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") && path.Dir(p) == dir {
			return p
		}
	}
	return ""
}
