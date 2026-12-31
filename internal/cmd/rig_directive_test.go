package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRigDirectiveNamesTheEngineInventory checks the committed gastown rig
// directive sends a change to a docker call site or its line text to
// docs/design/pod-engine.md, names the guard test, and asks for no Line cell or
// shifted lines.
func TestRigDirectiveNamesTheEngineInventory(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "_common.md"))
	if err != nil {
		t.Fatalf("read the gastown rig directive: %v", err)
	}
	body := string(data)
	for _, want := range []string{"docs/design/pod-engine.md", "TestEveryEngineSiteHasARowPerFunction"} {
		if !strings.Contains(body, want) {
			t.Errorf("rig directive does not name %q: a seat cannot learn the inventory must be updated", want)
		}
	}
	for _, deny := range []string{"shifts lines", "Line cell", "Line and Source"} {
		if strings.Contains(body, deny) {
			t.Errorf("rig directive asks for %q, which the engine inventory guard does not read", deny)
		}
	}
	if regexp.MustCompile(`\d|gt-[a-z0-9]`).MatchString(body) {
		t.Errorf("rig directive carries a line number or bead id, which go stale:\n%s", body)
	}
}

// TestRigPolecatDirectiveIsCommitted checks the gastown rig's polecat directive
// is committed in the repo and keeps the two rules a seat relies on: it runs
// nothing itself, and the post-land check runs the integration tests its landing
// added or changed.
func TestRigPolecatDirectiveIsCommitted(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "polecat.md"))
	if err != nil {
		t.Fatalf("read the gastown rig polecat directive: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"You never build, lint, vet, test or run anything",
		"runs the integration tests your landing added or changed",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rig polecat directive does not name %q", want)
		}
	}
}

// TestRigPolecatDirectiveCarriesTheSelfReview checks the gastown rig polecat
// directive carries the self-review checks a sandbox seat is told to run: the
// ten numbered checks, the item titles and every command the formula's
// self-review step names, and the two files naming each other as the source.
func TestRigPolecatDirectiveCarriesTheSelfReview(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "polecat.md"))
	if err != nil {
		t.Fatalf("read the gastown rig polecat directive: %v", err)
	}
	directive := string(data)
	const heading = "# Before gt done: self-review"
	start := strings.Index(directive, heading)
	if start < 0 {
		t.Fatalf("rig polecat directive has no %q heading", heading)
	}

	lines := strings.Split(directive[start:], "\n")
	next := 0
	for n := 1; n <= 10; n++ {
		want := fmt.Sprintf("%d. ", n)
		found := false
		for ; next < len(lines); next++ {
			if strings.HasPrefix(lines[next], want) {
				found = true
				next++
				break
			}
		}
		if !found {
			t.Fatalf("rig polecat directive has no line starting %q after the heading in order", want)
		}
	}

	formula, err := os.ReadFile(filepath.Join("..", "formula", "formulas", "mol-polecat-work.formula.toml"))
	if err != nil {
		t.Fatalf("read the mol-polecat-work formula: %v", err)
	}
	text := string(formula)
	stepAt := strings.Index(text, `id = "self-review"`)
	if stepAt < 0 {
		t.Fatal("the mol-polecat-work formula has no self-review step")
	}
	step := text[stepAt:]
	if end := strings.Index(step, "[[steps]]"); end >= 0 {
		step = step[:end]
	}

	const formulaPath = "internal/formula/formulas/mol-polecat-work.formula.toml"
	if !strings.Contains(directive, formulaPath) {
		t.Errorf("rig polecat directive does not name %q, the source of the checks", formulaPath)
	}
	const directivePath = ".gastown/directives/polecat.md"
	if !strings.Contains(step, directivePath) {
		t.Errorf("the formula's self-review step does not name %q, the copy of the checks", directivePath)
	}

	stepLines := strings.Split(step, "\n")
	for n := 1; n <= 10; n++ {
		prefix := fmt.Sprintf("%d. ", n)
		title := ""
		for _, line := range stepLines {
			if strings.HasPrefix(line, prefix) {
				if colon := strings.IndexByte(line, ':'); colon >= 0 {
					title = line[:colon+1]
				}
				break
			}
		}
		if title == "" {
			t.Fatalf("the formula's self-review step has no line starting %q with a ':'", prefix)
		}
		found := false
		for _, line := range lines {
			if strings.HasPrefix(line, title) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("rig polecat directive has no line beginning with formula item %d's title %q", n, title)
		}
	}

	spans := 0
	for i := 0; i < len(step); {
		open := strings.IndexByte(step[i:], '`')
		if open < 0 {
			break
		}
		open += i
		closeAt := strings.IndexByte(step[open+1:], '`')
		if closeAt < 0 {
			break
		}
		closeAt += open + 1
		span := step[open+1 : closeAt]
		i = closeAt + 1
		if !strings.HasPrefix(span, "D ") {
			continue
		}
		spans++
		if !strings.Contains(directive, "`"+span+"`") {
			t.Errorf("rig polecat directive does not carry the self-review command `%s`", span)
		}
	}
	if spans == 0 {
		t.Fatal("the formula's self-review step names no `D ` span for the directive to carry")
	}
}
