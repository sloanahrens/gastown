package presubmit

import (
	"fmt"
	"strings"
)

// hookTestRule is one hook change rule: a path prefix and the integration test its change requires.
type hookTestRule struct {
	prefix  string
	pkg     string
	pattern string
}

// hookTestRules are the hook test rules HookTestArgs selects from a branch's changed paths.
var hookTestRules = []hookTestRule{
	{prefix: ".githooks/", pkg: "./internal/makegate", pattern: "^TestIntegrationPrePush"},
}

// HookTestArgs returns the go arguments running each rule's integration test once when base...HEAD touches an A, M or D path under its prefix; an empty base, failed diff, unreadable line or quoted path is an error.
func HookTestArgs(run Runner, base string) ([][]string, error) {
	if base == "" {
		return nil, fmt.Errorf("hook tests: empty base")
	}
	revs := base + "...HEAD"
	out, err := run([]string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--name-status", "--no-renames", "--end-of-options", revs})
	if err != nil {
		return nil, fmt.Errorf("git diff --name-status %s: %w", revs, err)
	}
	touched := make([]bool, len(hookTestRules))
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		status, p, ok := strings.Cut(line, "\t")
		if !ok || len(status) != 1 {
			return nil, fmt.Errorf("unreadable name-status line")
		}
		if strings.HasPrefix(p, `"`) {
			return nil, fmt.Errorf("git quoted a changed path; its hook change cannot be named")
		}
		if status != "A" && status != "M" && status != "D" {
			continue
		}
		for i, r := range hookTestRules {
			if strings.HasPrefix(p, r.prefix) {
				touched[i] = true
			}
		}
	}
	var args [][]string
	for i, r := range hookTestRules {
		if touched[i] {
			args = append(args, []string{"test", "-tags", "integration", "-count=1", "-run", r.pattern, r.pkg})
		}
	}
	return args, nil
}
