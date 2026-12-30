package directives

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// dir is the repo's directives/ directory, read from this package's place in
// the checkout: go test runs in the package directory, two levels down.
const dir = "../../directives"

// formulaPath is mol-polecat-work, read from this package's place in the
// checkout: internal/directives is a sibling of internal/formula.
const formulaPath = "../formula/formulas/mol-polecat-work.formula.toml"

// changelogLine is one entry of a directive's changelog: a date, a bead id and
// what changed (gt-dabdh).
var changelogLine = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} [a-z]+-[a-z0-9.]+: \S`)

// ruleHeading matches "## N. Title" for a numbered rule.
var ruleHeading = regexp.MustCompile(`^## (\d+)\. \S`)

// numberedCheck matches a numbered checklist line, "1. ...".
var numberedCheck = regexp.MustCompile(`^\d+\. \S`)

func readDirective(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// changelogEntries returns the lines of the changelog block that opens the
// file, or fails when the file does not open with one.
func changelogEntries(t *testing.T, name, text string) []string {
	t.Helper()
	lines := strings.Split(text, "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i == len(lines) || strings.TrimSpace(lines[i]) != "## Changelog" {
		t.Fatalf("%s does not open with a ## Changelog block", name)
	}
	var entries []string
	for _, l := range lines[i+1:] {
		if strings.TrimSpace(l) == "" {
			if len(entries) > 0 {
				break
			}
			continue
		}
		if !strings.HasPrefix(l, "- ") {
			break
		}
		entries = append(entries, l)
	}
	return entries
}

// Every directive file opens with a changelog whose lines each name a date, a
// bead id and a change (gt-dabdh).
func TestDirectiveFilesOpenWithACitedChangelog(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no directive files under %s", dir)
	}
	for _, f := range files {
		name := filepath.Base(f)
		entries := changelogEntries(t, name, readDirective(t, name))
		if len(entries) == 0 {
			t.Errorf("%s has an empty changelog", name)
		}
		for _, e := range entries {
			if !changelogLine.MatchString(e) {
				t.Errorf("%s changelog line lacks a date and a bead id: %q", name, e)
			}
		}
	}
}

// TestFindingInsteadOfCreate pins gt-wguxe: a failing test the diff does not
// touch is a defect met outside the task, so the polecat reports it with
// gt done --finding and the town files the Found bead in the owning rig. The
// polecat files nothing itself, so the directive names the finder and not a
// create.
func TestFindingInsteadOfCreate(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "_common.md")
	t.Run("names gt done --finding", func(t *testing.T) {
		t.Parallel()
		const report = "`gt done --status DEFERRED --finding"
		if !strings.Contains(text, report) {
			t.Errorf("_common.md does not tell a polecat to report the failing test with %s...", report)
		}
	})
	t.Run("drops the Found bead create", func(t *testing.T) {
		t.Parallel()
		// Every wording the removed rule used, plus the command that files
		// the bead, so a rephrase that keeps the create still fails.
		for _, create := range []string{"`Found:` bead", "File a P1", "gt bead create"} {
			if strings.Contains(text, create) {
				t.Errorf("_common.md still tells a polecat to file a Found bead: %q", create)
			}
		}
	})
}

// ruleCountWords spells a rule count, so a test can hold the "What om rejects"
// intro's word to the rule headings it counts. Extend it before the directive
// outgrows it.
var ruleCountWords = []string{"", "One", "Two", "Three", "Four", "Five", "Six",
	"Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve", "Thirteen", "Fourteen",
	"Fifteen", "Sixteen", "Seventeen", "Eighteen", "Nineteen", "Twenty"}

// polecat.md carries the "What om rejects" rules, numbered from 1 in order and
// each once, an intro stating their count, rule 9's quoted findings, and no
// probe line. The changelog in polecat.md records how the set grew (gt-o87rv,
// gt-pccx7, gt-2iro9).
func TestPolecatDirectiveRuleHeadings(t *testing.T) {
	t.Parallel()
	const rules = 17
	text := readDirective(t, "polecat.md")
	var got []string
	for _, line := range strings.Split(text, "\n") {
		if m := ruleHeading.FindStringSubmatch(line); m != nil {
			got = append(got, m[1])
		}
	}
	var want []string
	for n := 1; n <= rules; n++ {
		want = append(want, fmt.Sprint(n))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("polecat.md rule headings = %v, want 1 to %d in order", got, rules)
	}
	intro := regexp.MustCompile(`(?m)^Read before you write code\. (\w+) rules\. `).FindStringSubmatch(text)
	if intro == nil || intro[1] != ruleCountWords[rules] {
		t.Errorf("polecat.md's intro does not open with %q rules; it carries %d numbered rule headings", ruleCountWords[rules], len(got))
	}
	for _, quoted := range []string{
		`"existing test fixture edited to fit new behaviour"`,
		`"exported API signature changed without recording it"`,
	} {
		if !strings.Contains(text, quoted) {
			t.Errorf("polecat.md no longer quotes the finding %q", quoted)
		}
	}
	if strings.Contains(text, "Probe word") {
		t.Error("polecat.md still carries the probe line")
	}
}

// TestPolecatDirectiveRule3NamesTheArtifactTest pins gt-vunczd: rule 3 tells a
// seat to test a YAML, CEL, regex or Dockerfile guard by running it, never a Go
// copy of its logic. It reads rule 3's own section, so the same sentence in
// another rule does not satisfy it.
func TestPolecatDirectiveRule3NamesTheArtifactTest(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	const heading = "\n## 3. Test the branch that refuses, not only the happy path\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("polecat.md has no rule 3 titled \"Test the branch that refuses, not only the happy path\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n## ")
	if end < 0 {
		t.Fatal("rule 3 has no following `## ` heading")
	}
	rule := body[:end]
	const sentence = "A YAML, CEL, regex or Dockerfile guard is tested by running it, never a Go copy of its logic (gt-dsyh4t)."
	if !strings.Contains(rule, sentence) {
		t.Errorf("rule 3 lacks the sentence %q", sentence)
	}
	if strings.Contains(rule, "a guard no test turns red is the most common reason a head is rejected") {
		t.Error("rule 3 still carries the guard-mutation rejection tail")
	}
}

// TestPolecatDirectiveRules5To8AreShort pins gt-4ggmwj: rules 5, 6 and 8 each
// hold their one-line body exactly, so a rewrite that drops a quoted om phrase,
// which internal/metrics classifies a rejection by, fails here.
func TestPolecatDirectiveRules5To8AreShort(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	rules := []struct {
		n     int
		title string
		body  string
	}{
		{5, "An author cannot review or rebut their own work", `om flags: "self-rebut its own findings". A rebuttal counts only from a reviewer or the overseer.`},
		{6, "Verification claims show their output", `Name the test that proves a claim; a seat never writes that a command passed. om flags: "no shown output".`},
		{8, "Do not add a shell or Python script", `The Tests section is the rule. om flags: "shell script".`},
	}
	for _, r := range rules {
		heading := fmt.Sprintf("\n## %d. %s\n", r.n, r.title)
		start := strings.Index(text, heading)
		if start < 0 {
			t.Errorf("polecat.md has no rule %d titled %q", r.n, r.title)
			continue
		}
		body := text[start+len(heading):]
		end := strings.Index(body, "\n## ")
		if end < 0 {
			t.Errorf("rule %d has no following `## ` heading", r.n)
			continue
		}
		if got := strings.TrimSpace(body[:end]); got != r.body {
			t.Errorf("rule %d body = %q, want %q", r.n, got, r.body)
		}
	}
}

// TestPolecatDirectiveRule15IsShort pins gt-4gny4c: rule 15 keeps its heading
// and states the rework paragraph with no om flags bullet, so restoring the
// bullet fails here.
func TestPolecatDirectiveRule15IsShort(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	const heading = "\n## 15. Rework: answer every open finding\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("polecat.md has no rule 15 titled \"Rework: answer every open finding\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n## ")
	if end < 0 {
		t.Fatal("rule 15 has no following `## ` heading")
	}
	rule := body[:end]
	if strings.Contains(rule, "om flags") {
		t.Error("rule 15 still carries an om flags clause")
	}
	for _, clause := range []string{
		"Rework adds new defects",
		"If a finding is wrong, say why on the bead with evidence.",
	} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 15 lacks the clause %q", clause)
		}
	}
}

// TestPolecatDirectiveRule16HasItsBody pins gt-2iro9's review findings: the
// heading count passes with rule 16 empty or cut to a fragment, so this test
// reads the rule's own section and requires each clause the rule rests on, and
// the bulleted om flags line that names its findings.
func TestPolecatDirectiveRule16HasItsBody(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	const heading = "\n## 16. One workspace per answer\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("polecat.md has no rule 16 titled \"One workspace per answer\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n# Before gt done")
	if end < 0 {
		t.Fatal("polecat.md has no \"# Before gt done\" checklist after rule 16")
	}
	rule := body[:end]
	for _, clause := range []string{
		"checks that every record it reads names that workspace",
		"and tests a record from another workspace and an empty id",
		"A missing registry or prefix is an error",
		"\n- om flags: ",
	} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 16 lacks the clause %q", clause)
		}
	}
}

// TestPolecatDirectiveRule17HasItsBody holds rule 17 to its body, as rule 16's
// test does: the heading count passes with the rule cut to a fragment, so this
// reads the rule's own section and requires the clauses it rests on, and the
// om flags line that names its findings.
func TestPolecatDirectiveRule17HasItsBody(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	const heading = "\n## 17. Run the tier the gate skips\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("polecat.md has no rule 17 titled \"Run the tier the gate skips\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n# Before gt done")
	if end < 0 {
		t.Fatal("polecat.md has no \"# Before gt done\" checklist after rule 17")
	}
	rule := body[:end]
	for _, clause := range []string{
		"tagged `//go:build integration`",
		"in your package or a caller's",
		"-tags integration",
		"\"not run: <reason>\"",
		"\n- om flags: ",
	} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 17 lacks the clause %q", clause)
		}
	}
}

// TestTownRunRulesAreConditional pins gt-s7e29s: the bullet states the condition and rule 17 points at it.
func TestTownRunRulesAreConditional(t *testing.T) {
	t.Parallel()
	t.Run("the While you work bullet states the condition", func(t *testing.T) {
		t.Parallel()
		const bullet = "\n- Unless your rig's directive says the gate runs the code, "
		if !strings.Contains(readDirective(t, "_common.md"), bullet) {
			t.Errorf("_common.md has no While you work bullet opening with %q", bullet)
		}
	})
	t.Run("rule 17 points at the condition", func(t *testing.T) {
		t.Parallel()
		text := readDirective(t, "polecat.md")
		_, rule, ok := strings.Cut(text, "\n## 17. Run the tier the gate skips\n")
		if !ok {
			t.Fatal("polecat.md has no rule 17")
		}
		rule, _, _ = strings.Cut(rule, "\n# Before gt done")
		if !strings.Contains(rule, "If you run code (see Testing norms)") {
			t.Error("rule 17 lacks its pointer to the Testing norms condition")
		}
	})
}

// TestPolecatDirectiveLineLimitIsACap holds rule 9 to its line-limit bullet in
// rule 9's own section, so the same words in another rule fail it. A line limit
// is a cap, and a branch gt done returns for a split ends the seat's work
// (gt-yaf4rl).
func TestPolecatDirectiveLineLimitIsACap(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	start := strings.Index(text, "\n## 9. Stay in scope\n")
	end := strings.Index(text[start+1:], "\n## 10.")
	if start < 0 || end < 0 {
		t.Fatalf("polecat.md has no rule 9 section: heading at %d, rule 10 at %d", start, end)
	}
	rule := text[start : start+1+end]
	for _, clause := range []string{"A line limit is a cap", "goes back for a split", "do not run `gt done` again"} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 9 lacks the clause %q", clause)
		}
	}
	for _, old := range []string{"1.5 times", "await the overseer if refused"} {
		if strings.Contains(rule, old) {
			t.Errorf("rule 9 still says %q; a branch returned for a split ends the seat's work", old)
		}
	}
}

// TestPolecatDirectiveUSSpelling holds rule 14 to its US spelling bullet in
// rule 14's own section, so the same words in another rule fail it. A gastown
// seat builds and lints nothing, so misspell first runs in the landing gate,
// and the directive is the seat's only warning (gt-huq04b).
func TestPolecatDirectiveUSSpelling(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	start := strings.Index(text, "\n## 14. Docs and comments say what the code does\n")
	end := strings.Index(text[start+1:], "\n## 15.")
	if start < 0 || end < 0 {
		t.Fatalf("polecat.md has no rule 14 section: heading at %d, rule 15 at %d", start, end)
	}
	rule := text[start : start+1+end]
	for _, clause := range []string{"Write US spelling in code, comments and strings", "the gate's lint"} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 14 lacks the US spelling clause %q", clause)
		}
	}
}

// TestPolecatDirectiveNoBeadIDsInComments holds rule 14 to its no-bead-ids
// bullet in rule 14's own section, so the same words in another rule fail it.
func TestPolecatDirectiveNoBeadIDsInComments(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	start := strings.Index(text, "\n## 14. Docs and comments say what the code does\n")
	end := strings.Index(text[start+1:], "\n## 15.")
	if start < 0 || end < 0 {
		t.Fatalf("polecat.md has no rule 14 section: heading at %d, rule 15 at %d", start, end)
	}
	rule := text[start : start+1+end]
	if !strings.Contains(rule, "No bead ids") {
		t.Error("rule 14 lacks the \"No bead ids\" clause")
	}
	if strings.Contains(rule, "which an id may name") {
		t.Error("rule 14 still says history stays in the bead, which an id may name")
	}
}

// TestPolecatDirectiveContradictionRule pins gt-hkllkj: rule 9 of the rendered
// polecat directive carries the formula's contradiction rule -- when an
// acceptance box and a Constraint cannot both hold, the seat escalates rather
// than adding an exemption, allowlist row or special case -- and names the
// formula's item 10 as authoritative so the two cannot drift. It renders the
// directive through config.LoadRoleDirective, so the Changelog's copy of the
// words does not satisfy it.
func TestPolecatDirectiveContradictionRule(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := filepath.Join(config.CentralDirectiveDir(town), "polecat.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(readDirective(t, "polecat.md")), 0o644); err != nil {
		t.Fatal(err)
	}
	text := config.LoadRoleDirective("polecat", town, "")

	const heading = "\n## 9. Stay in scope\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("the rendered polecat directive has no rule 9 titled \"Stay in scope\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n## 10.")
	if end < 0 {
		t.Fatal("the rendered polecat directive has no rule 10 after rule 9")
	}
	rule := body[:end]
	for _, clause := range []string{
		"cannot both hold",
		"gt escalate",
		"never add an exemption",
		"allowlist row",
		"special case",
		"mol-polecat-work",
		"is authoritative",
	} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 9 lacks the contradiction clause %q", clause)
		}
	}
}

// TestPolecatDirectivePrivateTempDir pins gt-r4cnk2: rule 7 of the rendered
// polecat directive sends a test that needs a private directory to
// testutil.PrivateTempDir(t), a t.TempDir() at 0700 (gt-aq8dej), so a seat does
// not chmod its own directory under a CI job's open umask. It renders the
// directive through config.LoadRoleDirective, so the Changelog's copy of the
// words does not satisfy it.
func TestPolecatDirectivePrivateTempDir(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := filepath.Join(config.CentralDirectiveDir(town), "polecat.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(readDirective(t, "polecat.md")), 0o644); err != nil {
		t.Fatal(err)
	}
	text := config.LoadRoleDirective("polecat", town, "")

	const heading = "\n## 7. Hermetic tests\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("the rendered polecat directive has no rule 7 titled \"Hermetic tests\"")
	}
	body := text[start+len(heading):]
	end := strings.Index(body, "\n## 8.")
	if end < 0 {
		t.Fatal("the rendered polecat directive has no rule 8 after rule 7")
	}
	rule := body[:end]
	for _, clause := range []string{"private directory", "t.TempDir()", "0700", "PrivateTempDir"} {
		if !strings.Contains(rule, clause) {
			t.Errorf("rule 7 lacks the clause %q", clause)
		}
	}
}

// TestCommonDirectiveHasNoHostHygiene pins gt-vg9sl3: the Host Hygiene section
// left the shared directive because it describes the operator's Mac and is false
// in a sandbox, and the Testing norms it sat above stay. It renders _common
// through config.LoadRoleDirective, so the changelog line that names the moved
// rule does not satisfy the absence check, and an empty render (the changelog
// strip swallowing the single-'#' Testing norms heading) fails the kept checks.
func TestCommonDirectiveHasNoHostHygiene(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := filepath.Join(config.CentralDirectiveDir(town), "_common.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(readDirective(t, "_common.md")), 0o644); err != nil {
		t.Fatal(err)
	}
	text := config.LoadRoleDirective("polecat", town, "")

	for _, gone := range []string{
		"Host Hygiene",
		"Never scan the filesystem from",
		"one such walk took host load from 19 to 100",
	} {
		if strings.Contains(text, gone) {
			t.Errorf("the rendered _common directive still carries the Host Hygiene section: %q", gone)
		}
	}
	for _, kept := range []string{
		"# Testing norms (rig directive)",
		"Applies to every agent working this rig, whatever formula is running.",
		"Changed behavior ships with tests",
		"A bug fix includes a test that fails before the fix and passes after.",
		"Run `gt done` last",
		"tap_guard_*.go",
	} {
		if !strings.Contains(text, kept) {
			t.Errorf("the rendered _common directive no longer holds the testing norm %q", kept)
		}
	}
}

// TestPolecatDirectiveChecklistPointsAtTheFormula pins gt-0covib: the "Before
// gt done" section is one line pointing at the formula's self-review step. A
// restored numbered check restates a check in the directive, and a pointer the
// formula does not define would send a seat nowhere.
func TestPolecatDirectiveChecklistPointsAtTheFormula(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	const heading = "\n# Before gt done\n"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("polecat.md has no \"# Before gt done\" section")
	}
	var lines []string
	for _, l := range strings.Split(text[start+len(heading):], "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	t.Run("is one unnumbered line naming the formula's self-review step", func(t *testing.T) {
		t.Parallel()
		if len(lines) != 1 {
			t.Fatalf("the \"# Before gt done\" section has %d non-blank lines, want 1: %q", len(lines), lines)
		}
		if numberedCheck.MatchString(lines[0]) {
			t.Errorf("the \"# Before gt done\" line is a numbered check: %q", lines[0])
		}
		if !strings.Contains(lines[0], "formula's self-review step") {
			t.Errorf("the \"# Before gt done\" line does not point at the formula's self-review step: %q", lines[0])
		}
	})
	t.Run("points at a step the formula defines", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile(formulaPath)
		if err != nil {
			t.Fatalf("read the mol-polecat-work formula: %v", err)
		}
		if _, ok := formulaStep(string(data), "self-review"); !ok {
			t.Error("the formula has no self-review step for the directive line to point at")
		}
	})
}

// formulaStep returns the [[steps]] block of a formula whose id is id, and
// false when the formula has none.
func formulaStep(content, id string) (string, bool) {
	for _, block := range strings.Split(content, "[[steps]]") {
		if strings.Contains(block, "\nid = \""+id+"\"\n") {
			return block, true
		}
	}
	return "", false
}

// TestPolecatDirectiveDropsLocalRound pins gt-dpl81b: the operator retired the
// local review round on 2026-11-14, so polecat.md no longer asks a polecat to
// run the preview before submitting or to answer its findings. A restored
// section, a restored ask, or the skipped-gate line fails here.
func TestPolecatDirectiveDropsLocalRound(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")
	for _, ask := range []string{
		"## Local review round before gt done",
		"gt review-preview",
		"LOCAL ROUND",
		"local-round gate skipped:",
	} {
		if strings.Contains(text, ask) {
			t.Errorf("polecat.md still asks a polecat to run the retired local round: %q", ask)
		}
	}
}
