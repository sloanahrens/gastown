package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// tierSweepWriteTestLog writes a tier log the sweep could have written and
// returns its path.
func tierSweepWriteTestLog(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "integration.log")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// tierSweepRaceBead shapes a race unit whose log holds report and the listed
// failures: "Name" is a cascade failure and "Name=assertion" has its own.
func tierSweepRaceBead(t *testing.T, report string, failures ...string) (string, string) {
	t.Helper()
	const unit, cascade = "./internal/pkg~integration-walk", "testing.go:1398: race detected during execution of test"
	var u, s strings.Builder
	u.WriteString(report)
	s.WriteString("tier-sweep: race " + unit + " ...\n")
	for _, f := range failures {
		name, assertion, ok := strings.Cut(f, "=")
		if !ok {
			assertion = cascade
		}
		fmt.Fprintf(&u, "--- FAIL: %s (0.01s)\n    %s\n", name, assertion)
		fmt.Fprintf(&s, "    --- FAIL: %s (0.01s)\n", name)
	}
	stageLog := tierSweepWriteTestLog(t, s.String())
	dir := filepath.Dir(stageLog)
	if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("race", unit)), []byte(u.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := tierSweepTierResult{Verdict: tierSweepRed, Passed: 1, Failed: 1, FailedNames: []string{unit}, Log: stageLog, LogDir: dir}
	return tierSweepBeadShape("race", unit, "abc1234", ts, specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"})
}

// lintTierSweepBead is the shape check `gt spec lint` runs: the built-in
// template's sections, the acceptance items and the Size. It is LintShape, the
// check the sweep itself asks: the target-path half needs a rig's repo, which
// the sweep's text is not written against here (gt-7t1im).
func lintTierSweepBead(opts beads.CreateOptions) specdispatch.LintVerdict {
	return lintTierSweepBeadAgainst(opts, tierSweepBuiltInTemplate)
}

// tierSweepBuiltInTemplate is the template the sweep lints against when the
// operator configures none.
var tierSweepBuiltInTemplate = specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"}

// tierSweepBeadSpec is the spec a bead's create options describe, the way
// `gt spec lint` reads a filed bead.
func tierSweepBeadSpec(opts beads.CreateOptions) specdispatch.Spec {
	return specdispatch.Spec{
		Title:       opts.Title,
		Labels:      opts.Labels,
		Description: opts.Description,
		Acceptance:  opts.Acceptance,
	}
}

// lintTierSweepBeadAgainst lints the bead against tmpl, the template the
// dispatcher would read for the operator's configured path. It stays LintShape:
// LintWith also checks the Constraints paths against the target branch, and a
// shell bead names the red script there, which needs a rig's repo the sweep's
// text is not written against here (gt-7t1im).
func lintTierSweepBeadAgainst(opts beads.CreateOptions, tmpl specdispatch.Template) specdispatch.LintVerdict {
	return specdispatch.LintShape(tierSweepBeadSpec(opts), tmpl)
}

// lintTierSweepBeadBudget is the dispatcher's lint with the change budget
// required (story_points.lint_budget_required), so a bead born without the
// line is held unslung (gt-t8dfrz). The ceiling,
// story_points.lint_budget_max_lines, is left off rather than copied here: a
// copy would go stale when the operator changes that setting. It is asked only
// where the bead's Constraints name no repo file, because LintWith checks those
// paths against an inventory the sweep's text is not written against
// (gt-7t1im).
func lintTierSweepBeadBudget(opts beads.CreateOptions) specdispatch.LintVerdict {
	return specdispatch.LintWith(tierSweepBeadSpec(opts), tierSweepBuiltInTemplate, specdispatch.LintOptions{BudgetRequired: true})
}

// tierSweepWriteTemplate writes a spec template with the given "## " sections
// and points the daemon's patrol block at it, the way an operator's
// patrols.spec_dispatch.template does. It returns the template's path.
func tierSweepWriteTemplate(t *testing.T, d *Daemon, sections ...string) string {
	t.Helper()
	var body strings.Builder
	body.WriteString("# Spec template\n\n")
	for _, s := range sections {
		body.WriteString("## " + s + "\n\nThe operator's text.\n\n")
	}
	path := filepath.Join(t.TempDir(), "spec-template.md")
	if err := os.WriteFile(path, []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SavePatrolConfig(d.config.TownRoot, &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		SpecDispatch: &SpecDispatchConfig{Template: path},
	}}); err != nil {
		t.Fatal(err)
	}
	return path
}

// The shape a sweep bead carries is the shape the dispatcher's configured
// template asks for: an operator who adds a section gets a bead that carries
// it, so the lint passes rather than holding the bead unshaped (gt-uzkic).
func TestTierSweepBeadShapeUsesTheConfiguredTemplate(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestCommandTreeWalkIsReadOnly (0.12s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	tmplPath := tierSweepWriteTemplate(t, d, "Goal", "Constraints", "Out of scope", "Gate", "Size", "Testing")

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	tmpl := specdispatch.LoadTemplate(tmplPath)
	if v := lintTierSweepBeadAgainst(opts, tmpl); !v.Clean() {
		t.Fatalf("the bead fails the configured template's lint: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	if !strings.Contains(opts.Description, "## Testing\n") {
		t.Errorf("description lacks the template's ## Testing section:\n%s", opts.Description)
	}
	// A section the sweep does not know still says what it covers, so it
	// reads as the bead's own text rather than a stock placeholder.
	testingBody := tierSweepSectionText(opts.Description, "Testing")
	if !strings.Contains(testingBody, "./internal/cmd") {
		t.Errorf("## Testing body = %q, want it to name the failing package", testingBody)
	}
}

// tierSweepSectionText returns the body under one "## " heading of desc.
func tierSweepSectionText(desc, heading string) string {
	return specdispatch.Sections(desc)[strings.ToLower(heading)]
}

// A configured template that cannot be read is no reason to hold the sweep:
// the bead falls back to the built-in five sections, and that shape still
// passes the built-in lint.
func TestTierSweepBeadShapeFallsBackWhenTheTemplateIsMissing(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestCommandTreeWalkIsReadOnly (0.12s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	if err := SavePatrolConfig(d.config.TownRoot, &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		SpecDispatch: &SpecDispatchConfig{Template: filepath.Join(t.TempDir(), "absent.md")},
	}}); err != nil {
		t.Fatal(err)
	}

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	if v := lintTierSweepBead(bd.created[0]); !v.Clean() {
		t.Fatalf("the fallback bead fails the built-in lint: %s\ndescription:\n%s", v.ShapeNote(), bd.created[0].Description)
	}
}

// A patrol block that does not parse is the other read that can fail. The
// tick stops on that block, so the sweep only has to file a bead that passes
// the built-in lint and does not panic or drop the filing (gt-uzkic).
func TestTierSweepBeadShapeFallsBackWhenThePatrolBlockIsUnreadable(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestCommandTreeWalkIsReadOnly (0.12s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	if err := os.WriteFile(PatrolConfigFile(d.config.TownRoot), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPatrolConfig(d.config.TownRoot); err == nil {
		t.Fatal("ReadPatrolConfig accepted the unparseable patrol block; the test does not reach the unreadable branch")
	}

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the bead fails the built-in lint: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	if got := specdispatch.Sections(opts.Description)["acceptance"]; got != opts.Acceptance {
		t.Errorf("acceptance field and description disagree:\nfield: %q\nsection: %q", opts.Acceptance, got)
	}
}

// A finding is read on its marker alone: the line slowcheck wrote is kept
// whole whatever its spelling, because the bead quotes it, while a -run filter
// is named only when the token after the marker is a test's name. A line that
// departs from the spelling the host log showed still reaches the bead, so a
// format this daemon cannot check against slowcheck's writer never costs the
// polecat the evidence; a token that is not a test name yields no filter, since
// a filter that matches nothing passes without running a test (gt-j6vlz).
func TestTierSweepSlowcheckFinding(t *testing.T) {
	t.Parallel()
	// The line hq-in8pg quotes from the host's sweep log.
	const pkgLine = "slowcheck: TestHostRehearsal 42.5s in gt.local/devops/tests/host-rehearsal is over the 30s integration cap and is not in internal/testpolicy/slow.txt: the test waits on a container"
	if got, ok := tierSweepFindingLine(pkgLine); !ok || got != pkgLine {
		t.Fatalf("finding line = (%q, %v), want the line whole", got, ok)
	}
	if name, ok := tierSweepFindingTest(pkgLine); !ok || name != "TestHostRehearsal" {
		t.Errorf("test = (%q, %v), want the test the line names", name, ok)
	}
	if name, ok := tierSweepFindingTest("slowcheck: TestHostRehearsal/sub 42.5s in gt.local/devops/tests/host-rehearsal: it waits"); !ok || name != "TestHostRehearsal" {
		t.Errorf("subtest test = (%q, %v), want the top-level test", name, ok)
	}
	// A line in another spelling is still a finding for this daemon: it is
	// quoted, and its test is named when the marker opens with one.
	for _, line := range []string{
		"slowcheck: TestHostRehearsal is over the cap",
		"slowcheck: TestHostRehearsal 2m5.5s some other tail",
		"  slowcheck: TestHostRehearsal built a container and gave up\n",
	} {
		if _, ok := tierSweepFindingLine(line); !ok {
			t.Errorf("%q is not read as a finding, want it kept", line)
		}
		if name, ok := tierSweepFindingTest(line); !ok || name != "TestHostRehearsal" {
			t.Errorf("%q test = (%q, %v), want the test", line, name, ok)
		}
	}
	// A marker line whose first token names no test yields no name, so no
	// filter is invented from it.
	for _, line := range []string{
		"slowcheck:",
		"slowcheck: 42.5s in gt.local/devops/tests/host-rehearsal over the cap",
		"slowcheck: TestMain 40s in gt.local/devops/tests/host-rehearsal",
		"slowcheck: TESThelper does nothing",
	} {
		if _, ok := tierSweepFindingTest(line); ok {
			t.Errorf("%q named a test, want no filter from a token that is no test name", line)
		}
	}
	// A line without the marker is no finding.
	for _, line := range []string{
		"--- FAIL: TestHostRehearsal (0.1s)",
		"",
		"go: downloading gt.local/devops",
	} {
		if got, ok := tierSweepFindingLine(line); ok {
			t.Errorf("%q read as a finding line (%q), want it ignored", line, got)
		}
	}
	// The unit log is the attribution: the script writes one unit's own output
	// per file, so every marker line in it is that unit's finding, whatever
	// package path it spells, and repeats are quoted once.
	log := pkgLine + "\n" + pkgLine + "\nslowcheck: TestOther 30s in some/other/pkg\n"
	if got := tierSweepSlowcheckFindings(log); len(got) != 2 {
		t.Errorf("findings = %v, want the two distinct lines of the log", got)
	}
	if got := tierSweepSlowcheckFindings(""); len(got) != 0 {
		t.Errorf("findings = %v, want none from an empty log", got)
	}
}

// A cap trip writes no FAIL line: slowcheck's finding in the unit's own log is
// the only record of it. The proof item names the test and the bead quotes the
// finding inline, so a polecat that cannot open the host's log still knows a
// cap trip from a real failure (gt-j6vlz).
func TestTierSweepBead_NamesASlowcheckOnlyRed(t *testing.T) {
	t.Parallel()
	const finding = "slowcheck: TestIntegrationX 42.5s in gt.local/devops/tests/host-rehearsal is over the 30s integration cap and is not in internal/testpolicy/slow.txt: it waits"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "integration-tests_host-rehearsal-aaf08642.log"), []byte(finding+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration ./tests/host-rehearsal ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{"./tests/host-rehearsal"}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the slowcheck bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	want := "- [ ] The diff fixes what the integration sweep saw red in ./tests/host-rehearsal: `TestIntegrationX`."
	if !strings.Contains(opts.Acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", opts.Acceptance, want)
	}
	if got := specdispatch.Sections(opts.Description)["acceptance"]; got != opts.Acceptance {
		t.Errorf("acceptance field and description disagree:\nfield: %q\nsection: %q", opts.Acceptance, got)
	}
	if !strings.Contains(opts.Description, finding) {
		t.Errorf("description does not quote the finding inline:\n%s", opts.Description)
	}
}

// The bead reads a finding on slowcheck's marker alone, so the line reaches it
// whatever spelling follows: each case below is quoted inline, and the proof
// item names the test the marker opens with. slowcheck's source is in no repo of
// this sandbox, so a line in a spelling the daemon has not seen must still reach
// the polecat. A line whose token is no test name is quoted with no name in the
// proof item, because a name that does not exist would ask for nothing (gt-j6vlz).
func TestTierSweepBead_QuotingDoesNotDependOnTheLineShape(t *testing.T) {
	t.Parallel()
	const pkg = "./tests/host-rehearsal"
	for _, tc := range []struct {
		name    string
		finding string
		named   bool
	}{
		{
			name:    "the line the host log showed",
			finding: "slowcheck: TestIntegrationX 42.5s in gt.local/devops/tests/host-rehearsal is over the 30s integration cap and is not in internal/testpolicy/slow.txt: it waits",
			named:   true,
		},
		{
			name:    "a shorter tail",
			finding: "slowcheck: TestIntegrationX over the cap at 42.5s",
			named:   true,
		},
		{
			name:    "a tail in another sentence",
			finding: "slowcheck: TestIntegrationX took too long, so the harness gave up",
			named:   true,
		},
		{
			name:    "no test name to read",
			finding: "slowcheck: the harness gave up before it named one",
			named:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "integration-tests_host-rehearsal-aaf08642.log"), []byte(tc.finding+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

			red := map[string]tierSweepTierResult{
				"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
			}
			d.tierSweepRecordBeads("gastown", "abc1234", red)

			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want one bead", bd.created)
			}
			opts := bd.created[0]
			if v := lintTierSweepBead(opts); !v.Clean() {
				t.Fatalf("the bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
			}
			if !strings.Contains(opts.Description, tc.finding) {
				t.Errorf("description does not quote the finding:\n%s", opts.Description)
			}
			if got := strings.Contains(opts.Acceptance, "`TestIntegrationX`"); got != tc.named {
				t.Errorf("acceptance names TestIntegrationX = %v, want %v: %q", got, tc.named, opts.Acceptance)
			}
			if !tc.named && !strings.Contains(opts.Acceptance, "The diff fixes what the integration sweep saw red in "+pkg+".") {
				t.Errorf("acceptance = %q, want the proof item for a finding that names no test", opts.Acceptance)
			}
		})
	}
}

// A unit can fail both ways: a FAIL line in the stage log and a slowcheck
// finding in its own log. The proof item names each test once, and a test only
// a finding names is added rather than the finding being dropped (gt-j6vlz).
func TestTierSweepBead_FailAndFindingNameEachOnce(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	dir := t.TempDir()
	unitLog := "" +
		"slowcheck: TestAlpha 31.0s in github.com/steveyegge/gastown/internal/cmd is over the 30s integration cap and is not in internal/testpolicy/slow.txt: the test builds a container\n" +
		"slowcheck: TestGamma 33.0s in github.com/steveyegge/gastown/internal/cmd is over the 30s integration cap and is not in internal/testpolicy/slow.txt: the test builds a container\n"
	if err := os.WriteFile(filepath.Join(dir, "integration-internal_cmd-9addf82b.log"), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration "+pkg+" ...\n"+
		"    --- FAIL: TestAlpha (0.12s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	acceptance := bd.created[0].Acceptance
	want := "- [ ] The diff fixes what the integration sweep saw red in " + pkg + ": `TestAlpha`, `TestGamma`."
	if !strings.Contains(acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", acceptance, want)
	}
	if got := strings.Count(acceptance, "TestAlpha"); got != 1 {
		t.Errorf("acceptance names TestAlpha %d times, want once: %q", got, acceptance)
	}
}

// Filing a bead never depends on the unit log still existing: a missing
// directory, a missing unit log and a log past the read limit all leave the
// proof item without a name, a bounded description and a shaped bead (gt-j6vlz).
func TestTierSweepBead_UnreadableUnitLogFallsBack(t *testing.T) {
	t.Parallel()
	const finding = "slowcheck: TestIntegrationX 42.5s in gt.local/devops/tests/host-rehearsal is over the 30s integration cap and is not in internal/testpolicy/slow.txt: the test waits on a container\n"
	oversized := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		pad := strings.Repeat("# filler\n", tierSweepLogReadLimit/len("# filler\n")+1)
		if err := os.WriteFile(filepath.Join(dir, "integration-internal_cmd-9addf82b.log"), []byte(pad+finding), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for _, tc := range []struct {
		name   string
		logDir string
	}{
		{name: "missing directory", logDir: filepath.Join(t.TempDir(), "gone")},
		{name: "missing unit log", logDir: t.TempDir()},
		{name: "unit log past the read limit", logDir: oversized(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration ./internal/cmd ...\n")
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

			red := map[string]tierSweepTierResult{
				"integration": {Verdict: tierSweepRed, Passed: 1, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: stageLog, LogDir: tc.logDir},
			}
			d.tierSweepRecordBeads("gastown", "abc1234", red)

			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want a bead filed with no readable unit log", bd.created)
			}
			opts := bd.created[0]
			if v := lintTierSweepBead(opts); !v.Clean() {
				t.Errorf("the fallback bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
			}
			if !strings.Contains(opts.Acceptance, "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd.") {
				t.Errorf("acceptance = %q, want the proof item", opts.Acceptance)
			}
			if strings.Contains(opts.Acceptance, "go test") {
				t.Errorf("acceptance = %q, want no invented command", opts.Acceptance)
			}
			if strings.Contains(opts.Description, "slowcheck:") {
				t.Errorf("description quotes a finding no readable log holds:\n%s", opts.Description)
			}
		})
	}
}

// A control character inside a finding leaves no residue when it is dropped: a
// run of spaces around it reads as one, and a line cut short never ends on a
// space before its "..." marker. The quoted line then reads as slowcheck's own
// text, with nothing of this daemon's quoting in it (gt-j6vlz).
func TestTierSweepBead_QuotedFindingLeavesNoResidue(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	long := "slowcheck: TestAlpha 31.0s in github.com/steveyegge/gastown/internal/cmd is over the cap: " + strings.Repeat("the test waits on a container that never starts. ", 6)
	dir := t.TempDir()
	unitLog := "slowcheck: TestAlpha 31.0s in github.com/steveyegge/gastown/internal/cmd \x01\x02 is over the cap\n" +
		"slowcheck: TestBeta 31.0s in github.com/steveyegge/gastown/internal/cmd is over the cap:  \x1b\n" +
		long + "\n"
	if err := os.WriteFile(filepath.Join(dir, "integration-internal_cmd-9addf82b.log"), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	var quoted int
	for _, line := range strings.Split(bd.created[0].Description, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, tierSweepSlowcheckPrefix) {
			continue
		}
		quoted++
		body := strings.TrimPrefix(line, tierSweepSlowcheckPrefix)
		if strings.Contains(body, "  ") {
			t.Errorf("a dropped control character left a double space: %q", line)
		}
		if strings.HasSuffix(body, " ...") {
			t.Errorf("a clipped finding ends on a space before its marker: %q", line)
		}
	}
	if quoted != 3 {
		t.Errorf("quoted %d findings, want 3: %q", quoted, bd.created[0].Description)
	}
}

// A bead quotes a bounded, sanitized sample of the findings: three lines at
// most, each cut to tierSweepFindingLineLen and marked, with control characters
// dropped and invalid UTF-8 replaced, because the text is slowcheck's account of
// someone else's test run and a polecat reads the bead (gt-j6vlz).
func TestTierSweepBead_QuotesFindingsBoundedAndSanitized(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	const tail = " is over the 30s integration cap and is not in internal/testpolicy/slow.txt: "
	finding := func(name, why string) string {
		return "slowcheck: " + name + " 31.0s in github.com/steveyegge/gastown/internal/cmd" + tail + why + "\n"
	}
	longWhy := strings.Repeat("the test waits on a container that never starts. ", 10)
	// An escape sequence and a stray invalid byte, the kind a test's own output
	// can leave in the log slowcheck writes.
	noisyWhy := "\x1b\xffab and terminal red"
	dir := t.TempDir()
	unitLog := finding("TestAlpha", longWhy) +
		finding("TestBeta", noisyWhy) +
		finding("TestGamma", "the test builds a container") +
		finding("TestDelta", "the test builds a container") +
		finding("TestEpsilon", "the test builds a container")
	if err := os.WriteFile(filepath.Join(dir, "integration-internal_cmd-9addf82b.log"), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	if !utf8.ValidString(opts.Description) {
		t.Errorf("description is not valid UTF-8:\n%q", opts.Description)
	}
	for _, r := range opts.Description {
		if unicode.IsControl(r) && r != '\n' {
			t.Errorf("description holds control character %q:\n%q", r, opts.Description)
			break
		}
	}
	if got := strings.Count(opts.Description, "slowcheck: "); got != tierSweepFindingLines {
		t.Errorf("description quotes %d findings, want %d:\n%s", got, tierSweepFindingLines, opts.Description)
	}
	for _, want := range []string{"TestAlpha", "TestBeta", "TestGamma"} {
		if !strings.Contains(opts.Description, "slowcheck: "+want+" ") {
			t.Errorf("description does not quote %s:\n%s", want, opts.Description)
		}
	}
	for _, unwanted := range []string{"TestDelta", "TestEpsilon"} {
		if strings.Contains(opts.Description, "slowcheck: "+unwanted+" ") {
			t.Errorf("description quotes %s past the cap:\n%s", unwanted, opts.Description)
		}
	}
	if strings.Contains(opts.Description, longWhy) {
		t.Errorf("description quotes the long reason whole, want it clipped:\n%s", opts.Description)
	}
	for _, line := range strings.Split(opts.Description, "\n") {
		quoted, ok := strings.CutPrefix(strings.TrimSpace(line), "slowcheck: ")
		if !ok {
			continue
		}
		if len(quoted) > tierSweepFindingLineLen+len("...") {
			t.Errorf("quoted finding is %d bytes, want at most %d: %q", len(quoted), tierSweepFindingLineLen+len("..."), quoted)
		}
	}
	// The escape sequence is gone and the invalid byte is a replacement
	// character, but the words around them stay readable.
	if strings.ContainsRune(opts.Description, 0x1b) {
		t.Errorf("description pastes an escape sequence into the bead:\n%q", opts.Description)
	}
	if !strings.Contains(opts.Description, "\uFFFDab") {
		t.Errorf("description does not keep the readable text of the noisy finding:\n%s", opts.Description)
	}
}

// A red-tier bead is born shaped: its description carries every section the
// dispatcher's lint reads, and the acceptance field holds the same items the
// description does, because gt done reads the field while the dispatcher lints
// the description (gt-1lzy1).
func TestTierSweepBead_BornShaped(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestCommandTreeWalkIsReadOnly (0.12s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc12345678", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead for the failing package", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the filed bead fails the spec lint: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	// The dispatcher requires a Change line, so a bead born without one is
	// held unslung (gt-t8dfrz).
	if v := lintTierSweepBeadBudget(opts); !v.Clean() {
		t.Fatalf("the filed bead fails the required-budget lint: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	// Without the line the bead is refused, and the refusal is the budget's
	// alone: asked without the requirement, the same bead lints clean, so the
	// guard cannot pass on some other complaint (gt-t8dfrz).
	oneWorker, _, _ := strings.Cut(tierSweepBeadSize, "\n")
	noBudget := opts
	noBudget.Description = strings.Replace(opts.Description, tierSweepBeadSize, oneWorker, 1)
	if noBudget.Description == opts.Description {
		t.Fatalf("the Size body %q carries no budget line to strip", tierSweepBeadSize)
	}
	if v := lintTierSweepBeadBudget(noBudget); v.Clean() {
		t.Errorf("the bead without its Change line passed the required-budget lint")
	}
	if v := lintTierSweepBead(noBudget); !v.Clean() {
		t.Errorf("the bead without its Change line fails the shape lint too, so the budget refusal is not what the test sees: %s", v.ShapeNote())
	}
	for _, heading := range []string{"## Goal", "## Constraints", "## Out of scope", "## Gate", "## Size", "## Acceptance"} {
		if !strings.Contains(opts.Description, heading+"\n") {
			t.Errorf("description lacks the %q section:\n%s", heading, opts.Description)
		}
	}
	// The one-line detail the sweep filed before the shape stays the first
	// paragraph, so the record still reads the way it did.
	if !strings.HasPrefix(opts.Description, "The daemon's tier sweep found this red on main (gt-vsct7.5). integration tier RED on main at abc12345 (32 passed, 1 failed). Log: "+logPath) {
		t.Errorf("description does not open with the one-line detail:\n%s", opts.Description)
	}
	// The field and the description carry the same items: the dispatcher lints
	// one and gt done reads the other.
	if got := specdispatch.Sections(opts.Description)["acceptance"]; got != opts.Acceptance {
		t.Errorf("acceptance field and description disagree:\nfield: %q\nsection: %q", opts.Acceptance, got)
	}
	if got := specdispatch.CountAcceptance(opts.Acceptance); got != 1 {
		t.Errorf("acceptance items = %d, want one check a polecat can tick", got)
	}
}

// The proof item names the failing tests the log records, each once, so the
// seat knows what the diff must fix.
func TestTierSweepBead_NamesTheFailingTests(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestAlpha (0.01s)\n"+
		"    --- FAIL: TestBeta/sub (0.02s)\n"+
		"    --- FAIL: TestAlpha (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 2, Failed: 2, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	want := "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd: `TestAlpha`, `TestBeta`."
	if !strings.Contains(bd.created[0].Acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", bd.created[0].Acceptance, want)
	}
	if got := strings.Count(bd.created[0].Acceptance, "TestAlpha"); got != 1 {
		t.Errorf("acceptance names TestAlpha %d times, want once: %q", got, bd.created[0].Acceptance)
	}
}

// A failing package's bead quotes that package's own failing tests, each with
// the first assertion line under it, and no other package's. The two logs are
// one verbose run, where a test's output comes before its --- FAIL line, and one
// non-verbose run, where it comes after, so both orders are read (gt-1comao).
func TestTierSweepBead_ListsEachFailingPackagesTests(t *testing.T) {
	t.Parallel()
	const (
		alpha    = "./internal/alpha"
		beta     = "./internal/beta"
		alphaLog = "=== RUN   TestAlphaOne\n" +
			"    alpha_test.go:11: want 2, got 3\n" +
			"--- FAIL: TestAlphaOne (0.00s)\n" +
			"=== RUN   TestAlphaTwo\n" +
			"=== RUN   TestAlphaTwo/sub\n" +
			"    alpha_test.go:27: sub: want \"a\", got \"b\"\n" +
			"    --- FAIL: TestAlphaTwo/sub (0.00s)\n" +
			"--- FAIL: TestAlphaTwo (0.00s)\n" +
			"FAIL\n" +
			"FAIL\texample.com/alpha\t0.021s\n"
		betaLog = "--- FAIL: TestBeta (0.00s)\n" +
			"    beta_test.go:5: nope\n" +
			"FAIL\n" +
			"FAIL\texample.com/beta\t0.004s\n"
	)
	dir := t.TempDir()
	for pkg, body := range map[string]string{alpha: alphaLog, beta: betaLog} {
		if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("integration", pkg)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stageLog := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration "+alpha+" ...\n"+
		"    --- FAIL: TestAlphaOne (0.00s)\n"+
		"    --- FAIL: TestAlphaTwo (0.00s)\n"+
		"tier-sweep: integration "+beta+" ...\n"+
		"    --- FAIL: TestBeta (0.00s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 2, FailedNames: []string{alpha, beta}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 2 {
		t.Fatalf("created = %+v, want one bead per failing package", bd.created)
	}
	byPkg := map[string]string{}
	for _, c := range bd.created {
		if v := lintTierSweepBead(c); !v.Clean() {
			t.Fatalf("the bead for %q fails the spec lint: %s\ndescription:\n%s", c.Title, v.ShapeNote(), c.Description)
		}
		for _, pkg := range []string{alpha, beta} {
			if strings.HasSuffix(c.Title, pkg) {
				byPkg[pkg] = c.Description
			}
		}
	}
	alphaDesc, betaDesc := byPkg[alpha], byPkg[beta]
	for _, pair := range []string{
		"  --- FAIL: TestAlphaOne\n      alpha_test.go:11: want 2, got 3",
		"  --- FAIL: TestAlphaTwo\n      alpha_test.go:27: sub: want \"a\", got \"b\"",
	} {
		if !strings.Contains(alphaDesc, pair) {
			t.Errorf("alpha's bead lacks %q:\n%s", pair, alphaDesc)
		}
	}
	if !strings.Contains(betaDesc, "  --- FAIL: TestBeta\n      beta_test.go:5: nope") {
		t.Errorf("beta's bead lacks its failing test and assertion:\n%s", betaDesc)
	}
	if strings.Contains(alphaDesc, "beta_test.go") || strings.Contains(betaDesc, "alpha_test.go") {
		t.Errorf("a bead quotes another package's failures:\nalpha:\n%s\nbeta:\n%s", alphaDesc, betaDesc)
	}
	if strings.Contains(alphaDesc, "excerpt cut") {
		t.Errorf("a package under the cap says the excerpt was cut:\n%s", alphaDesc)
	}
}

// A unit whose logs name no failing test says why, rather than leaving the bead
// without a reason. A unit whose log is not on disk says that instead. A unit a
// slowcheck finding explains names no test and needs no such line (gt-1comao).
// A unit that is the sweep's own reason, not a package or script, has no unit
// log, so an integration or race bead quotes it (gt-2oyrcq); the shell tier keeps its text.
func TestTierSweepBead_SaysWhyAUnitNamesNoTest(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/alpha"
	const reason = "no summary line (exit 2): sweep-run: boom"
	for _, tc := range []struct {
		name    string
		tier    string
		unit    string
		log     string
		missing bool
		want    string
		absent  string
	}{
		{
			name: "a log with no --- FAIL line",
			log:  "build failed: cannot find package\n",
			want: "no test names: runner produced no result",
		},
		{
			name:    "a log that is not on disk",
			missing: true,
			want:    "no test names: the unit's log could not be read",
		},
		{
			name: "a slowcheck finding in place of a test",
			log:  "slowcheck: the harness gave up before it named one\n",
			want: "",
		},
		{
			name:   "a reason instead of a unit",
			unit:   reason,
			want:   "no test names: the sweep named no failing unit; its reason is: " + reason,
			absent: "the unit's log could not be read",
		},
		{
			name:   "a reason on the race tier",
			tier:   "race",
			unit:   reason,
			want:   "no test names: the sweep named no failing unit; its reason is: " + reason,
			absent: "the unit's log could not be read",
		},
		{
			name: "a reason on the shell tier",
			tier: "shell",
			unit: reason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tier, unit := tc.tier, tc.unit
			if tier == "" {
				tier = "integration"
			}
			if unit == "" {
				unit = pkg
			}
			dir := t.TempDir()
			if !tc.missing {
				// The fixture log is keyed by pkg, the one unit these rows read a
				// log for; a reason row names no log, so its file is written and
				// never opened, whatever tier the row carries.
				if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("integration", pkg)), []byte(tc.log), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

			// A runner-written reason reaches FailedNames split on spaces, as the
			// sweep's record writes it (gt-q07xgn tracks collapsing it); a list
			// that opens with no unit reads as one reason whole.
			red := map[string]tierSweepTierResult{
				tier: {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: strings.Fields(unit), Log: stageLog, LogDir: dir},
			}
			d.tierSweepRecordBeads("gastown", "abc1234", red)

			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want one bead", bd.created)
			}
			opts := bd.created[0]
			if v := lintTierSweepBead(opts); !v.Clean() {
				t.Fatalf("the bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
			}
			if tc.want == "" {
				if strings.Contains(opts.Description, "no test names:") {
					t.Errorf("the bead says no test names:\n%s", opts.Description)
				}
				return
			}
			if !strings.Contains(opts.Description, tc.want) {
				t.Errorf("description lacks %q:\n%s", tc.want, opts.Description)
			}
			if tc.absent != "" && strings.Contains(opts.Description, tc.absent) {
				t.Errorf("description holds %q, want it left out:\n%s", tc.absent, opts.Description)
			}
		})
	}
}

// The failing-test excerpt of one package is capped at tierSweepFailureLines
// lines, and the bead says how many it cut, so a package that failed in bulk
// does not bury the rest of its bead (gt-1comao).
func TestTierSweepBead_FailureExcerptIsCapped(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/many"
	var log strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&log, "=== RUN   TestMany%02d\n    many_test.go:%d: failed %d\n--- FAIL: TestMany%02d (0.00s)\n", i, i, i, i)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("integration", pkg)), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 0, Failed: 30, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	desc := bd.created[0].Description
	if got := strings.Count(desc, "  --- FAIL: "); got != tierSweepFailureLines/2 {
		t.Errorf("excerpt quotes %d failing tests, want %d (the cap is %d lines):\n%s", got, tierSweepFailureLines/2, tierSweepFailureLines, desc)
	}
	// The acceptance command names every failing test (gt-k2lz3g), so the
	// excerpt is read by its own "--- FAIL:" lines, not by the bare name.
	if !strings.Contains(desc, "  --- FAIL: TestMany20\n") || strings.Contains(desc, "  --- FAIL: TestMany21") {
		t.Errorf("excerpt does not stop at the twentieth failing test:\n%s", desc)
	}
	if want := "excerpt cut at 40 lines: 20 more lines not shown"; !strings.Contains(desc, want) {
		t.Errorf("description does not say the excerpt was cut (%q):\n%s", want, desc)
	}
}

// testify prints a failed check as a bare "file.go:line: " header, with the
// message on the lines after it, so the bead quotes that header as the failing
// test's assertion (gt-bejn1a).
func TestTierSweepBead_QuotesATestifyAssertion(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/testify"
	unitLog := "=== RUN   TestTestify\n" +
		"    testify_test.go:14: \n" +
		"        \tError Trace:\t/src/testify_test.go:14\n" +
		"        \tError:      \tNot equal: \n" +
		"--- FAIL: TestTestify (0.00s)\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("integration", pkg)), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: integration "+pkg+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 0, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: dir},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	desc := bd.created[0].Description
	if want := "  --- FAIL: TestTestify\n      testify_test.go:14:"; !strings.Contains(desc, want) {
		t.Errorf("description lacks the testify assertion %q:\n%s", want, desc)
	}
}

// A failing test whose unit log is unreadable quotes no assertion, and the bead
// says the log could not be read, not that the log holds no assertion line
// (gt-bejn1a).
func TestTierSweepBead_UnreadLogNamesNoAssertionAsMissing(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	stageLog := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration "+pkg+" ...\n"+
		"    --- FAIL: TestAlpha (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 0, Failed: 1, FailedNames: []string{pkg}, Log: stageLog, LogDir: t.TempDir()},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	desc := bd.created[0].Description
	if want := "  --- FAIL: TestAlpha\n      the unit's log could not be read"; !strings.Contains(desc, want) {
		t.Errorf("description lacks %q:\n%s", want, desc)
	}
	if strings.Contains(desc, "no file:line assertion line") {
		t.Errorf("description says the log holds no assertion, though it was never read:\n%s", desc)
	}
}

// A unit the sweep ran both tagged and untagged names no test to re-run, since no
// one command runs both, and its bead says so instead of quoting either run's
// failures (gt-1comao).
func TestTierSweepBead_MixedTagsQuotesNoFailure(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/mix"
	stageLog := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration "+pkg+" ...\n"+
		"    --- FAIL: TestTagged (0.01s)\n"+
		"tier-sweep: integration-docker "+pkg+" ...\n"+
		"    --- FAIL: TestUntagged (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 2, FailedNames: []string{pkg}, Log: stageLog},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if !strings.Contains(opts.Description, "ran both tagged and untagged") {
		t.Errorf("description does not say the unit ran both ways:\n%s", opts.Description)
	}
	for _, name := range []string{"TestTagged", "TestUntagged"} {
		if strings.Contains(opts.Description, name) || strings.Contains(opts.Acceptance, name) {
			t.Errorf("bead names %s, which no one re-run covers:\ndescription:\n%s\nacceptance: %s", name, opts.Description, opts.Acceptance)
		}
	}
	// No one command re-runs both, so the box asks for no run at all.
	if strings.Contains(opts.Acceptance, "gt slot run") {
		t.Errorf("mixed unit got a re-run command, want none: %s", opts.Acceptance)
	}
}

// A readable unit log is named on its own line after the detail; the acceptance names no path (gt-ilshew).
func TestTierSweepBeadNamesTheUnitLog(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	dir := t.TempDir()
	logPath := filepath.Join(dir, tiersweep.LogName("integration", pkg))
	if err := os.WriteFile(logPath, []byte("--- FAIL: TestOne (0.00s)\n    one_test.go:4: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := tierSweepTierResult{Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: tierSweepWriteTestLog(t, ""), LogDir: dir}
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{"integration": ts})
	if len(bd.created) != 1 || !strings.Contains(bd.created[0].Description, "\nUnit log: "+logPath+"\n") {
		t.Fatalf("created = %+v, want one bead naming %q", bd.created, logPath)
	}
	if strings.Contains(bd.created[0].Acceptance, logPath) {
		t.Errorf("acceptance names the log path: %s", bd.created[0].Acceptance)
	}
}

// An unreadable unit log, or a unit that ran both tagged and untagged, names no unit log (gt-ilshew).
func TestTierSweepBeadNamesNoUnitLogWhenNoneIsRead(t *testing.T) {
	t.Parallel()
	const pkg, body = "./internal/cmd", "--- FAIL: TestOne (0.00s)\n    one_test.go:4: nope\n"
	cases := map[string]func(t *testing.T, dir string){
		"missing unit log": func(*testing.T, string) {},
		// A directory at the log's path opens but fails to read, unlike a missing log.
		"unreadable unit log": func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, tiersweep.LogName("integration", pkg)), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"mixed unit": func(t *testing.T, dir string) {
			for _, mtier := range []string{"integration", "integration-docker"} {
				if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName(mtier, pkg)), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			setup(t, dir)
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
			red := map[string]tierSweepTierResult{"integration": {Verdict: tierSweepRed, Passed: 9, Failed: 1, FailedNames: []string{pkg}, Log: tierSweepWriteTestLog(t, ""), LogDir: dir}}
			d.tierSweepRecordBeads("gastown", "abc1234", red)
			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want one bead", bd.created)
			}
			if opts := bd.created[0]; strings.Contains(opts.Description, "Unit log:") || !lintTierSweepBead(opts).Clean() {
				t.Errorf("bead names a unit log or is unshaped:\n%s", opts.Description)
			}
		})
	}
}

// The integration stage runs its tagged packages and its untagged docker ones
// under the one daemon log, and the race tier shares that log too. A bead names
// only the tests its own tier's run of its own unit failed, so a polecat
// re-runs the failure it was handed.
func TestTierSweepBead_ReadsOnlyItsOwnUnitsFailures(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestIntegrationOnly (0.01s)\n"+
		"tier-sweep: integration ./internal/other ...\n"+
		"    --- FAIL: TestOtherPackage (0.01s)\n"+
		"tier-sweep: race ./internal/cmd~integration-walk ...\n"+
		"    --- FAIL: TestRaceOnly (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Failed: 2, FailedNames: []string{"./internal/cmd", "./internal/other"}, Log: logPath},
		"race":        {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{"./internal/cmd~integration-walk"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	byTitle := map[string]string{}
	for _, c := range bd.created {
		byTitle[c.Title] = c.Acceptance
	}
	cases := map[string]string{
		"tier sweep (gastown): integration: ./internal/cmd":           "TestIntegrationOnly",
		"tier sweep (gastown): integration: ./internal/other":         "TestOtherPackage",
		"tier sweep (gastown): race: ./internal/cmd~integration-walk": "TestRaceOnly",
	}
	for title, want := range cases {
		acceptance, ok := byTitle[title]
		if !ok {
			t.Errorf("no bead titled %q; got %v", title, byTitle)
			continue
		}
		if !strings.Contains(acceptance, want) {
			t.Errorf("%q does not name %s: %q", title, want, acceptance)
		}
		// The failures of the other units and the other tier are not this
		// bead's.
		for _, other := range []string{"TestIntegrationOnly", "TestOtherPackage", "TestRaceOnly"} {
			if other == want {
				continue
			}
			if strings.Contains(acceptance, other) {
				t.Errorf("%q carries %s, which is not its own failure: %q", title, other, acceptance)
			}
		}
	}
	if got := byTitle["tier sweep (gastown): race: ./internal/cmd~integration-walk"]; !strings.Contains(got, "The diff fixes what the race sweep saw red in ./internal/cmd~integration-walk") {
		t.Errorf("the race tier's proof item does not name its unit: %q", got)
	}
}

// A race failure's unit carries the entry's label, so the daemon finds the log
// the sweep wrote under the labeled name and quotes the failing test from it
// (gt-lzqiin).
func TestTierSweepBead_ReadsTheLabelledRaceLog(t *testing.T) {
	t.Parallel()
	const unit = "./internal/cmd~integration-walk"
	dir := t.TempDir()
	unitLog := "--- FAIL: TestRaceOnly (0.01s)\n    walk_test.go:9: nope\n"
	if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("race", unit)), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: race "+unit+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{
		"race": {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{unit}, Log: stageLog, LogDir: dir},
	})
	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	if want := "  --- FAIL: TestRaceOnly\n      walk_test.go:9: nope"; !strings.Contains(bd.created[0].Description, want) {
		t.Errorf("description does not quote the labeled unit's log:\n%s", bd.created[0].Description)
	}
}

// A unit's race report or panic is quoted before its failing tests (gt-d0ncqe).
func TestTierSweepBead_QuotesTheFirstDataRace(t *testing.T) {
	t.Parallel()
	const unit = "./internal/cmd~integration-walk"
	const header = "First data race and first panic"
	const failingHeader = "Failing tests in this unit's log"
	const failing = "--- FAIL: TestRaceOnly (0.01s)\n    walk_test.go:9: nope\n"
	const race = "WARNING: DATA RACE\nWrite at 0x00c0 by goroutine 7:\n==================\n"
	const panicked = "panic: runtime error: index out of range [3] with length 2\n\ngoroutine 5 [running]:\n--- FAIL: TestRaceOnly (0.00s)\n"
	shape := func(logDir string) string {
		d, _ := tierSweepBeadShape("race", unit, "abc1234", tierSweepTierResult{Verdict: tierSweepRed, Failed: 1, FailedNames: []string{unit}, LogDir: logDir}, specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"})
		return d
	}
	for _, tt := range []struct {
		name, logBody string
		quoted        []string
	}{
		{"race report", race + failing, []string{"  WARNING: DATA RACE", "  Write at 0x00c0 by goroutine 7:"}},
		{"panic without a race", panicked, []string{"  panic: runtime error: index out of range [3] with length 2"}},
		{"no report", failing, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("race", unit)), []byte(tt.logBody), 0o600); err != nil {
				t.Fatal(err)
			}
			got := shape(dir)
			if len(tt.quoted) == 0 {
				if strings.Contains(got, header) {
					t.Errorf("description quotes a report the log does not hold:\n%s", got)
				}
				return
			}
			// A line the failing excerpt also holds sits after the failing header,
			// so each quoted line must occur between the two headers.
			h, f := strings.Index(got, header), strings.Index(got, failingHeader)
			if h < 0 || f <= h {
				t.Fatalf("description lacks the report header before the failing tests:\n%s", got)
			}
			for _, line := range tt.quoted {
				if !strings.Contains(got[h:f], line) {
					t.Errorf("description does not quote %q between the report header and the failing tests:\n%s", line, got)
				}
			}
		})
	}
	t.Run("unreadable log", func(t *testing.T) {
		t.Parallel()
		// A directory at the log's path opens but fails to read, unlike a missing log.
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, tiersweep.LogName("race", unit)), 0o700); err != nil {
			t.Fatal(err)
		}
		if got, want := shape(dir), shape(t.TempDir()); got != want {
			t.Errorf("unreadable log changed the bead text:\ngot:\n%s\nwant:\n%s", got, want)
		}
	})
}

// A unit with two logs quotes the first data race and the first panic, once each (gt-d0ncqe).
func TestTierSweepBead_QuotesOneReportOfEachKind(t *testing.T) {
	t.Parallel()
	const unit = "./internal/cmd~integration-walk"
	dir := t.TempDir()
	logs := map[string]string{
		"integration":        "--- FAIL: TestRaceOnly (0.01s)\n    walk_test.go:9: nope\nWARNING: DATA RACE\nRace one by goroutine 7:\n==================\n",
		"integration-docker": "WARNING: DATA RACE\nRace two by goroutine 9:\n==================\npanic: second panic\n\ngoroutine 5 [running]:\n",
	}
	for mtier, body := range logs {
		if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName(mtier, unit)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := tierSweepBeadShape("integration", unit, "abc1234", tierSweepTierResult{Verdict: tierSweepRed, Failed: 1, FailedNames: []string{unit}, LogDir: dir}, specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"})
	for _, want := range []string{"  Race one by goroutine 7:", "  panic: second panic"} {
		if !strings.Contains(d, want) {
			t.Errorf("description does not quote %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "Race two") {
		t.Errorf("description quotes the second data race:\n%s", d)
	}
}

// TestTierSweepFirstReports keeps one data race and one panic across a unit's logs (gt-d0ncqe).
func TestTierSweepFirstReports(t *testing.T) {
	t.Parallel()
	const race1, race2 = "WARNING: DATA RACE\nfirst race", "WARNING: DATA RACE\nsecond race"
	const panic1, panic2 = "panic: first", "panic: second"
	for _, tt := range []struct {
		name       string
		have, more []string
		want       []string
	}{
		{"nothing held, race and panic offered", nil, []string{panic1, race1}, []string{race1, panic1}},
		{"race held, race and panic offered", []string{race1}, []string{race2, panic1}, []string{race1, panic1}},
		{"race and panic held", []string{race1, panic1}, []string{race2, panic2}, []string{race1, panic1}},
		{"nothing offered", nil, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepFirstReports(tt.have, tt.more); !slices.Equal(got, tt.want) {
				t.Errorf("tierSweepFirstReports(%q, %q) = %q, want %q", tt.have, tt.more, got, tt.want)
			}
		})
	}
}

// A race unit's name carries its entry's label, and the proof item names the
// unit as the sweep reported it, so a seat reading the bead knows which entry
// is red (gt-od1bx9, gt-1u0qww).
func TestTierSweepLabeledUnitAsksForProof(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: race ./internal/x~all-packages ...\n"+
		"    --- FAIL: TestX (0.01s)\n"+
		"tier-sweep: race ./internal/cmd~integration-walk ...\n"+
		"    --- FAIL: TestX (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{
		"race": {Verdict: tierSweepRed, Failed: 2, FailedNames: []string{"./internal/x~all-packages", "./internal/cmd~integration-walk"}, Log: logPath},
	})
	want := map[string]string{
		"tier sweep (gastown): race: ./internal/x~all-packages":       "- [ ] The diff fixes what the race sweep saw red in ./internal/x~all-packages: `TestX`.",
		"tier sweep (gastown): race: ./internal/cmd~integration-walk": "- [ ] The diff fixes what the race sweep saw red in ./internal/cmd~integration-walk: `TestX`.",
	}
	if len(bd.created) != len(want) {
		t.Fatalf("created = %+v, want %d beads", bd.created, len(want))
	}
	for _, opts := range bd.created {
		wantItem, ok := want[opts.Title]
		if !ok {
			t.Errorf("unexpected bead title %q", opts.Title)
			continue
		}
		if !strings.Contains(opts.Acceptance, wantItem) {
			t.Errorf("%q acceptance = %q, want it to carry %q", opts.Title, opts.Acceptance, wantItem)
		}
	}
}

// A runner's stage log holds summary lines alone, so a race red's failing tests
// are named only in the unit's own log. The proof item names them from there
// instead of leaving the box with no test to fix (gt-k2lz3g).
func TestTierSweepUnitLogNamesTheProofItem(t *testing.T) {
	t.Parallel()
	const unit = "./internal/cmd~integration-walk"
	dir := t.TempDir()
	unitLog := "--- FAIL: TestRaceOnly (0.01s)\n    walk_test.go:9: nope\n--- FAIL: TestRaceTwo (0.01s)\n"
	if err := os.WriteFile(filepath.Join(dir, tiersweep.LogName("race", unit)), []byte(unitLog), 0o600); err != nil {
		t.Fatal(err)
	}
	stageLog := tierSweepWriteTestLog(t, "tier-sweep: race "+unit+" ...\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{
		"race": {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{unit}, Log: stageLog, LogDir: dir},
	})
	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	want := "- [ ] The diff fixes what the race sweep saw red in " + unit + ": `TestRaceOnly`, `TestRaceTwo`."
	if !strings.Contains(bd.created[0].Acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", bd.created[0].Acceptance, want)
	}
	if strings.Contains(bd.created[0].Acceptance, "gt slot run") {
		t.Errorf("acceptance = %q, want no run named", bd.created[0].Acceptance)
	}
}

// A unit the sweep ran under the docker marker gets the proof item like any
// other plain package: the box names its failing test and asks for no run.
func TestTierSweepBead_UntaggedUnitAsksForProof(t *testing.T) {
	t.Parallel()
	logPath := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration-docker ./internal/docker ...\n"+
		"    --- FAIL: TestDockerRun (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{"./internal/docker"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	acceptance := bd.created[0].Acceptance
	if want := "- [ ] The diff fixes what the integration sweep saw red in ./internal/docker: `TestDockerRun`."; !strings.Contains(acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", acceptance, want)
	}
}

// A plain package gets the proof item: whether or not the sweep captured a
// failing name, the box names no run and no log path (gt-1u0qww).
func TestTierSweepBeadForAPlainPackageAsksForProof(t *testing.T) {
	t.Parallel()
	named := tierSweepWriteTestLog(t, ""+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestAlpha (0.01s)\n")
	missing := filepath.Join(t.TempDir(), "gone.log")
	for _, tc := range []struct{ name, log, want string }{
		{
			name: "the sweep captured a failing case",
			log:  named,
			want: "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd: `TestAlpha`.",
		},
		{
			name: "the sweep named no failing case",
			log:  missing,
			want: "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

			red := map[string]tierSweepTierResult{
				"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: tc.log},
			}
			d.tierSweepRecordBeads("gastown", "abc1234", red)

			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want one bead", bd.created)
			}
			item := bd.created[0].Acceptance
			for _, unwanted := range []string{"gt slot run", "go test", "Read the tier log", tc.log} {
				if strings.Contains(item, unwanted) {
					t.Errorf("acceptance = %q, want no run or log path (%q)", item, unwanted)
				}
			}
			if !strings.Contains(item, tc.want) {
				t.Errorf("acceptance = %q, want the proof item %q", item, tc.want)
			}
		})
	}
}

// The sections ask for no run, and the bead lints clean (gt-ul7nw3).
func TestTierSweepBeadSectionsAskForNoRun(t *testing.T) {
	t.Parallel()
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
	logPath := tierSweepWriteTestLog(t, "tier-sweep: integration ./internal/cmd ...\n    --- FAIL: TestAlpha (0.01s)\n")
	d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Passed: 32, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	})
	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	constraints := tierSweepSectionText(opts.Description, "Constraints")
	gate := tierSweepSectionText(opts.Description, "Gate")
	for _, section := range []string{constraints, gate} {
		for _, unwanted := range []string{"narrow filter", "owed by the overseer"} {
			if strings.Contains(section, unwanted) {
				t.Errorf("section = %q, want no %q", section, unwanted)
			}
		}
	}
	wantConstraints := "- Fix the failure in ./internal/cmd; the sweep closes this bead by itself once the tier is green.\n" +
		"- Leave cmd/tier-sweep, its TIER_SWEEP_SKIP list and the sweep's schedule alone."
	if constraints != wantConstraints {
		t.Errorf("Constraints = %q, want %q", constraints, wantConstraints)
	}
	if want := "gt done; the landing runs the gate. The next sweep is the proof of the red tier."; gate != want {
		t.Errorf("Gate = %q, want %q", gate, want)
	}
}

// A missing or unreadable log still files a shaped bead: the proof item names
// the unit without a test, and the shape is what the dispatcher needs. Filing
// must not depend on the log surviving.
func TestTierSweepBead_MissingLogFallsBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, log string }{
		{name: "missing file", log: filepath.Join(t.TempDir(), "gone.log")},
		{name: "no log path", log: ""},
		// A fail line with no unit marker above it belongs to no unit: the
		// old whole-log read handed it to every bead, and the -run filter then
		// matched nothing in that package and passed without running a test.
		{name: "no unit markers", log: tierSweepWriteTestLog(t, "    --- FAIL: TestOrphan (0.01s)\n")},
		// Another unit's marker opened the failure; this unit has none.
		{name: "failure belongs to another unit", log: tierSweepWriteTestLog(t, ""+
			"tier-sweep: integration ./internal/other ...\n"+
			"    --- FAIL: TestOtherPackage (0.01s)\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
			d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

			red := map[string]tierSweepTierResult{
				"integration": {Verdict: tierSweepRed, Passed: 1, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: tc.log},
			}
			d.tierSweepRecordBeads("gastown", "abc1234", red)

			if len(bd.created) != 1 {
				t.Fatalf("created = %+v, want a bead filed with no readable log", bd.created)
			}
			opts := bd.created[0]
			if v := lintTierSweepBead(opts); !v.Clean() {
				t.Errorf("the fallback bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
			}
			if !strings.Contains(opts.Acceptance, "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd.") {
				t.Errorf("acceptance = %q, want the proof item", opts.Acceptance)
			}
			// The proof item mentions no test command at all.
			if strings.Contains(opts.Acceptance, "go test") {
				t.Errorf("acceptance = %q, want no invented command", opts.Acceptance)
			}
			if strings.Contains(opts.Acceptance, "TestOtherPackage") {
				t.Errorf("acceptance = %q, want no other unit's test", opts.Acceptance)
			}
		})
	}
}

// A red shell unit files the proof item: the box names the unit the sweep saw
// red and carries no command, since a seat cannot run the shell suite here.
func TestTierSweepBead_ShellTierFilesTheProofItem(t *testing.T) {
	t.Parallel()
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"shell": {Verdict: tierSweepRed, Passed: 5, Failed: 1, FailedNames: []string{"scripts/test-makefile.sh"}, Command: tierSweepStages("gastown")[0].command()},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the shell bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	if want := "- [ ] The diff fixes what the shell sweep saw red in scripts/test-makefile.sh."; !strings.Contains(opts.Acceptance, want) {
		t.Errorf("acceptance = %q, want it to carry %q", opts.Acceptance, want)
	}
	for _, command := range []string{"go run", "GT_TEST_DOCKER=", "gt slot run"} {
		if strings.Contains(opts.Acceptance, command) {
			t.Errorf("acceptance = %q, want no command (%q) in the proof item", opts.Acceptance, command)
		}
	}
}

// The proof item quotes the failing names the sweep saw, bounded by the names
// cap: no names, two names, and names over the cap, each with its exact text.
func TestTierSweepProofItem(t *testing.T) {
	t.Parallel()
	const tail = " The commit body names the cause and the change that fixes it. No run is asked of the seat: the next integration sweep is the check, and it closes this bead when the tier is green and files it again when it is red. When neither this bead nor the code shows the cause, escalate."
	const head = "- [ ] The diff fixes what the integration sweep saw red in ./internal/cmd"
	overCap := make([]string, 600)
	for i := range overCap {
		overCap[i] = fmt.Sprintf("TestName%04d", i)
	}
	// 512 names of 12 bytes joined by "`, `" (4 bytes) fill 8188 of the 8192 bytes;
	// a 513th would need 8204.
	kept := strings.Join(overCap[:512], "`, `")
	tests := []struct {
		name string
		red  tierSweepUnitRed
		want string
	}{
		{
			name: "no names",
			red:  tierSweepUnitRed{},
			want: head + "." + tail,
		},
		{
			name: "two names",
			red:  tierSweepUnitRed{Names: []string{"TestAlpha", "TestBeta"}},
			want: head + ": `TestAlpha`, `TestBeta`." + tail,
		},
		{
			name: "names over the byte cap",
			red:  tierSweepUnitRed{Names: overCap},
			want: head + ": `" + kept + "`. The check names the first 512 of 600 failing tests." + tail,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepProofItem("integration", "./internal/cmd", tc.red); got != tc.want {
				t.Errorf("proof item = %q, want %q", got, tc.want)
			}
		})
	}
}

// A failing name and a finding's test token are quoted into the proof item, so
// a backtick or a semicolon in either never reaches it: only an identifier does,
// and the item names the one real test (gt-ep59oq).
func TestTierSweepProofItemNamesAreIdentifiers(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/cmd"
	const good = "TestGood"
	stage := "tier-sweep: integration " + pkg + " ...\n" +
		"    --- FAIL: " + good + " (0.01s)\n" +
		"    --- FAIL: TestBacktick`Name (0.01s)\n" +
		"    --- FAIL: TestSemicolon;Name (0.01s)\n"
	tests := []struct {
		name    string
		finding string
	}{
		{name: "fail lines"},
		{name: "a finding line", finding: "slowcheck: TestFinding`Name 42.5s in " + pkg + " is over the 30s cap\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := tierSweepTierResult{Log: tierSweepWriteTestLog(t, stage)}
			if tc.finding != "" {
				ts.LogDir = t.TempDir()
				path := tierSweepUnitLogPath(ts.LogDir, "integration", pkg)
				if err := os.WriteFile(path, []byte(tc.finding), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			red := tierSweepReadUnitRed(ts, "integration", pkg)
			if tc.finding != "" && len(red.Findings) != 1 {
				t.Fatalf("findings = %+v, want the hostile finding read", red.Findings)
			}
			item := tierSweepProofItem("integration", pkg, red)
			if !strings.Contains(item, "`"+good+"`") {
				t.Errorf("proof item = %q, want it to name %q", item, good)
			}
			if got := strings.Count(item, "`"); got != 2 {
				t.Errorf("proof item = %q holds %d backticks, want exactly the two around %q", item, got, good)
			}
			for _, name := range []string{"TestBacktick", "TestSemicolon", "TestFinding"} {
				if strings.Contains(item, name) {
					t.Errorf("proof item = %q names the hostile test %q", item, name)
				}
			}
		})
	}
}

// When the sweep could not name a unit it files the reason instead ("no
// verdict line (exit 1)"). That reason is its own explanation, not a package
// or a script, so the bead's prose names the tier: a polecat reading "Fix the
// failure in no verdict line (exit 1)" learns nothing it can act on. The
// failing-tests block quotes it once as the sweep's reason; the prose on either
// side of that quote still names the tier (gt-2oyrcq).
func TestTierSweepBead_StandInUnitNamesTheTier(t *testing.T) {
	t.Parallel()
	for _, unit := range []string{tierSweepNoName, "no verdict line (exit 1)", "no verdict line", "timeout"} {
		t.Run(unit, func(t *testing.T) {
			t.Parallel()
			description, acceptance := tierSweepBeadShape("integration", unit, "abc1234",
				tierSweepTierResult{Verdict: tierSweepRed, Passed: 0, Failed: 1, Log: "/tmp/integration.log"},
				specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"})
			opts := beads.CreateOptions{
				Title:       "tier sweep (gastown): integration: " + unit,
				Labels:      []string{tierSweepRedLabel},
				Description: description,
				Acceptance:  acceptance,
			}
			if v := lintTierSweepBead(opts); !v.Clean() {
				t.Fatalf("the stand-in bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), description)
			}
			// The failing-tests block quotes the stand-in once, as the sweep's
			// reason; the prose on either side of that one quote must name the
			// tier instead of reading the reason as a unit (gt-2oyrcq). Cutting
			// at the quote is what lets the check fail: a subject that leaked the
			// stand-in into the sections sits after it.
			reason := "no test names: the sweep named no failing unit; its reason is: " + unit
			before, after, _ := strings.Cut(description, reason)
			if strings.Contains(before, unit) || strings.Contains(after, unit) {
				t.Errorf("the bead's prose quotes the stand-in %q as a unit:\n%s", unit, description)
			}
			if !strings.Contains(description, "the integration tier") {
				t.Errorf("description does not name the tier in place of the stand-in:\n%s", description)
			}
			if !strings.Contains(acceptance, "the integration tier") {
				t.Errorf("acceptance = %q, want it to name the tier", acceptance)
			}
			if strings.Contains(acceptance, "go test") {
				t.Errorf("acceptance = %q, want no invented command for a stand-in", acceptance)
			}
		})
	}
}

// The shape reads a bounded prefix of the log: a file that has grown past the
// limit names nothing beyond it and the bead falls back, rather than the
// daemon reading an unbounded file to learn the same.
func TestTierSweepBead_LogReadIsBounded(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("# filler\n", tierSweepLogReadLimit/len("# filler\n")+1)
	logPath := tierSweepWriteTestLog(t, pad+
		"tier-sweep: integration ./internal/cmd ...\n"+
		"    --- FAIL: TestPastTheLimit (0.01s)\n")
	d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }

	red := map[string]tierSweepTierResult{
		"integration": {Verdict: tierSweepRed, Failed: 1, FailedNames: []string{"./internal/cmd"}, Log: logPath},
	}
	d.tierSweepRecordBeads("gastown", "abc1234", red)

	if len(bd.created) != 1 {
		t.Fatalf("created = %+v, want one bead", bd.created)
	}
	opts := bd.created[0]
	if v := lintTierSweepBead(opts); !v.Clean() {
		t.Fatalf("the bounded-read bead is unshaped: %s\ndescription:\n%s", v.ShapeNote(), opts.Description)
	}
	if strings.Contains(opts.Acceptance, "go test") {
		t.Errorf("acceptance = %q, want the fallback for a failure past the read limit", opts.Acceptance)
	}
}

// A read limit that lands mid fail line must not keep the half it read: a
// filter naming a truncated test matches nothing and passes without running
// anything, which is the failure the unit attribution exists to prevent.
func TestTierSweepBead_BoundedReadKeepsNoPartialLine(t *testing.T) {
	t.Parallel()
	const prefix = "tier-sweep: integration ./internal/cmd ...\n"
	const failLine = "    --- FAIL: TestStraddlesTheLimit (0.01s)\n"
	// Cut the fail line well past its marker, so the piece the limit keeps
	// reads as a complete FAIL line for a name cut short.
	pad := strings.Repeat("#", tierSweepLogReadLimit-len(prefix)-len(failLine)/2-7)
	logPath := tierSweepWriteTestLog(t, prefix+pad+"\n"+failLine)

	red := tierSweepReadUnitRed(tierSweepTierResult{Log: logPath}, "integration", "./internal/cmd")
	if len(red.Names) != 0 || red.BuildTag != "" {
		t.Fatalf("failures = %v (tag %q), want none from a read cut mid fail line", red.Names, red.BuildTag)
	}
}

// A tab or other whitespace control in a quoted finding separates words as it
// did, so it reads as a space; any other control character is dropped.
func TestTierSweepClipReadsWhitespaceControlsAsSpaces(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, in, want string
	}{
		{"a tab", "TestSlow\ttook\t12s", "TestSlow took 12s"},
		{"a newline and a carriage return", "a\r\nb", "a b"},
		{"an escape sequence is dropped", "a\x1b[31mb", "a[31mb"},
		{"a run of mixed whitespace collapses", "a \t \n b", "a b"},
	} {
		if got := tierSweepClip(tc.in, 200); got != tc.want {
			t.Errorf("%s: tierSweepClip(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// The summary's failed group is split on spaces, so a reason arrives as its
// words: a sentence files one bead, not one per word, while the packages beside
// it keep their own and the following words are one more reason (gt-d6zc1s).
func TestTierSweepFailedWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failed string
		want         []string
	}{
		{"a reason and no unit", "no summary line (exit 1): boom", []string{"no summary line (exit 1): boom"}},
		{"two packages then a reason", "./internal/alpha, ./internal/beta, output truncated: 5 bytes", []string{"./internal/alpha", "./internal/beta", "output truncated: 5 bytes"}},
		{"a labelled package keeps its label", "untagged:./internal/beads, no result", []string{"untagged:./internal/beads", "no result"}},
		{"a long reason is cut once", strings.Repeat("word ", 40), []string{strings.TrimRight(strings.Repeat("word ", 24), " ") + "..."}},
		{"an empty list keeps the stand-in", "", []string{tierSweepNoName}},
	} {
		d, _, bd, _ := newTierSweepDaemon(t, atHour(time.Now(), 15), "gastown")
		d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return bd }
		d.tierSweepRecordBeads("gastown", "abc1234", map[string]tierSweepTierResult{
			"integration": {Verdict: tierSweepRed, Failed: len(tc.want), FailedNames: strings.Fields(tc.failed), Log: tierSweepWriteTestLog(t, "")},
		})
		var got []string
		for _, c := range bd.created {
			got = append(got, strings.TrimPrefix(c.Title, tierSweepBeadPrefix("gastown", "integration")))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: beads filed = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestTierSweepLogReports keeps the first race report and the first panic block,
// race first. A race report is capped by tierSweepCapRace (gt-2ycdo5) and a panic
// block at tierSweepReportLines lines (gt-b80cdw).
func TestTierSweepLogReports(t *testing.T) {
	t.Parallel()
	race := "WARNING: DATA RACE\nRead at 0x01\n  a.go:3\n=================="
	panicBlock := "panic: boom\n\ngoroutine 7 [running]:\n  b.go:9"
	for _, tc := range []struct {
		name, log string
		want      []string
	}{
		{"one race report", "=== RUN   TestA\n" + race + "\n--- FAIL: TestA (0.00s)\nFAIL", []string{race}},
		{"two race reports keep the first", race + "\nWARNING: DATA RACE\nRead at 0x02\n==================", []string{race}},
		{"a race then a panic", race + "\n" + panicBlock + "\n--- FAIL: TestB (0.00s)\nFAIL\n", []string{race, panicBlock}},
		{"a panic stops at --- FAIL", "panic: boom\nframe\n--- FAIL: TestB (0.00s)\nFAIL", []string{"panic: boom\nframe"}},
		{"a race with no closing line runs to the end", "WARNING: DATA RACE\nRead at 0x01\n  a.go:3\n", []string{"WARNING: DATA RACE\nRead at 0x01\n  a.go:3"}},
		{"a race block over 80 lines with no Previous line is cut at 80", "WARNING: DATA RACE\n" + strings.Repeat("line\n", 90) + "==================", []string{"WARNING: DATA RACE\n" + strings.Repeat("line\n", 78) + "  ... block cut at 80 lines"}},
		{"a race block of 80 lines or fewer is whole", "WARNING: DATA RACE\n" + strings.Repeat("line\n", 30) + "Previous write at 0x01\n" + strings.Repeat("line\n", 20) + "==================", []string{"WARNING: DATA RACE\n" + strings.Repeat("line\n", 30) + "Previous write at 0x01\n" + strings.Repeat("line\n", 20) + "=================="}},
		{"a race block with a long first side keeps its cut first side and the Previous side", "WARNING: DATA RACE\n" + strings.Repeat("line\n", 60) + "Previous write at 0x01\n" + strings.Repeat("line\n", 30) + "==================", []string{"WARNING: DATA RACE\n" + strings.Repeat("line\n", 38) + "  ... first side cut at 40 lines\nPrevious write at 0x01\n" + strings.Repeat("line\n", 30) + "=================="}},
		{"a race block with a long Previous side keeps its cut Previous side", "WARNING: DATA RACE\n" + strings.Repeat("line\n", 20) + "Previous write at 0x01\n" + strings.Repeat("line\n", 70) + "==================", []string{"WARNING: DATA RACE\n" + strings.Repeat("line\n", 20) + "Previous write at 0x01\n" + strings.Repeat("line\n", 38) + "  ... previous side cut at 40 lines"}},
		{"a race block with both sides long keeps both cut sides", "WARNING: DATA RACE\n" + strings.Repeat("line\n", 60) + "Previous write at 0x01\n" + strings.Repeat("line\n", 70) + "==================", []string{"WARNING: DATA RACE\n" + strings.Repeat("line\n", 38) + "  ... first side cut at 40 lines\nPrevious write at 0x01\n" + strings.Repeat("line\n", 38) + "  ... previous side cut at 40 lines"}},
		{"a panic block over 40 lines is still cut at 40", "panic: boom\n" + strings.Repeat("line\n", 50), []string{"panic: boom\n" + strings.Repeat("line\n", 38) + "  ... block cut at 40 lines"}},
		{"neither gives nil", "=== RUN   TestA\nok  \tgt\t0.1s\n", nil},
		{"an empty log gives nil", "", nil},
	} {
		if got := tierSweepLogReports(tc.log); !slices.Equal(got, tc.want) {
			t.Errorf("%s: tierSweepLogReports = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The failing-name list obeys the byte cap and its sentence, and one name over
// the cap leaves the proof item with no name list (gt-r1vex4).
func TestTierSweepBead_BoundsTheNamesAndALongName(t *testing.T) {
	t.Parallel()
	names := make([]string, 2000)
	for i := range names {
		names[i] = fmt.Sprintf("TestFailure%04d", i)
	}
	item := tierSweepAcceptanceItem("integration", "./internal/cmd",
		tierSweepUnitRed{Names: names})
	_, listed, ok := strings.Cut(item, "saw red in ./internal/cmd: `")
	if !ok {
		t.Fatalf("acceptance = %q, want the failing names listed", item)
	}
	listed, _, ok = strings.Cut(listed, "`.")
	if !ok {
		t.Fatalf("acceptance = %q, want the failing names closed", item)
	}
	got := strings.Split(listed, "`, `")
	need := fmt.Sprintf("The check names the first %d of %d failing tests.", len(got), len(names))
	if len(listed) > tierSweepAcceptanceNamesBytes || got[0] != names[0] || !strings.Contains(item, need) {
		t.Errorf("acceptance = %q, want at most %d bytes starting at %s and %q", item, tierSweepAcceptanceNamesBytes, names[0], need)
	}
	long := "Test" + strings.Repeat("X", tierSweepAcceptanceNamesBytes)
	over := tierSweepUnitRed{Names: []string{long}}
	if got := tierSweepAcceptanceItem("integration", "./internal/cmd", over); strings.Contains(got, long) || !strings.Contains(got, "The diff fixes what the integration sweep saw red in ./internal/cmd.") {
		t.Errorf("over-cap item = %q, want the proof item with no name list", got)
	}
}

// A list that fits carries every name and no left-out sentence (gt-r1vex4, gt-k2lz3g).
func TestTierSweepBead_FitsNamesEveryTest(t *testing.T) {
	t.Parallel()
	item := tierSweepAcceptanceItem("integration", "./internal/cmd",
		tierSweepUnitRed{Names: []string{"TestAlpha", "TestBeta"}})
	if !strings.Contains(item, "in ./internal/cmd: `TestAlpha`, `TestBeta`.") {
		t.Errorf("acceptance = %q, want every failing test named", item)
	}
	if strings.Contains(item, "The check names the first") {
		t.Errorf("acceptance = %q, want no left-out sentence for a list that fits", item)
	}
}

// A held data race report names its two tests and counts the cascade line's
// failures instead of listing them (gt-dgp4bz).
func TestTierSweepRaceCascadeIsCountedNotListed(t *testing.T) {
	t.Parallel()
	const report = "WARNING: DATA RACE\n  example.com/pkg.TestRaceAlpha()\n  example.com/pkg.TestRaceBeta.func1()\n==================\n"
	failures := []string{"TestRaceAlpha", "TestRaceBeta"}
	for i := 1; i <= 10; i++ {
		failures = append(failures, fmt.Sprintf("TestCascade%d", i))
	}
	desc, acc := tierSweepRaceBead(t, report, failures...)
	const count = "10 failed only from the race and are not listed"
	_, block, _ := strings.Cut(desc, "Failing tests in this unit's log")
	block, _, _ = strings.Cut(block, "\n\n## ")
	if !strings.Contains(block, count) || !strings.Contains(block, "  --- FAIL: TestRaceAlpha\n") || !strings.Contains(block, "  --- FAIL: TestRaceBeta\n") || strings.Contains(block, "TestCascade") {
		t.Errorf("failures block is wrong:\n%s", block)
	}
	if want := ": `TestRaceAlpha`, `TestRaceBeta`. " + count + "."; !strings.Contains(acc, want) {
		t.Errorf("acceptance = %q, want it to carry %q", acc, want)
	}
}

// A test failing with its own assertion stays beside a race report, a second
// race is counted not named, and without a race report every name is listed
// as before (gt-dgp4bz).
func TestTierSweepRaceCascadeKeepsOwnAssertionAndListsWithoutRace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, report string
		dropped      bool
		absent       string
	}{
		{"own assertion beside a race report", "WARNING: DATA RACE\n  example.com/pkg.TestRaceAlpha()\n==================\n", true, "TestCascadeA"},
		{"no report", "", false, ""},
		{"panic report only", "panic: boom\n\ngoroutine 1 [running]:\n", false, ""},
		{"second race counted not named", "WARNING: DATA RACE\n  example.com/pkg.TestRaceAlpha()\n==================\nWARNING: DATA RACE\n  example.com/pkg.TestSecondRace()\n==================\n", true, "TestSecondRace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			desc, acc := tierSweepRaceBead(t, tc.report, "TestRaceAlpha", "TestCascadeA", "TestSecondRace", "TestOwn=own_test.go:7: want 2, got 3")
			for _, got := range []string{desc, acc} {
				if !strings.Contains(got, "TestRaceAlpha") || !strings.Contains(got, "TestOwn") {
					t.Errorf("text lacks a kept test:\n%s", got)
				}
				if tc.dropped && (strings.Contains(got, tc.absent) || !strings.Contains(got, "2 failed only from the race")) {
					t.Errorf("dropped case is wrong:\n%s", got)
				}
				if !tc.dropped && (!strings.Contains(got, "TestCascadeA") || !strings.Contains(got, "TestSecondRace") || strings.Contains(got, "failed only from the race")) {
					t.Errorf("unchanged case is wrong:\n%s", got)
				}
			}
		})
	}
}

// A race report that names none of the failing tests still leaves the first
// five names, so the bead has tests to name (gt-dgp4bz).
func TestTierSweepRaceCascadeKeepsFiveWhenReportNamesNone(t *testing.T) {
	t.Parallel()
	var failures []string
	for i := 1; i <= 8; i++ {
		failures = append(failures, fmt.Sprintf("TestCascade%d", i))
	}
	desc, acc := tierSweepRaceBead(t, "WARNING: DATA RACE\n  example.com/pkg.TestOther()\n==================\n", failures...)
	for _, got := range []string{desc, acc} {
		for i, name := range failures {
			if listed := strings.Contains(got, name); listed != (i < 5) {
				t.Errorf("%s listed = %v:\n%s", name, listed, got)
			}
		}
		if !strings.Contains(got, "3 failed only from the race and are not listed") {
			t.Errorf("text lacks the count:\n%s", got)
		}
	}
}

// A failing subtest is named by its top-level test in the logs, so a race
// report naming that test keeps it listed while another test is counted as
// cascade (gt-dgp4bz).
func TestTierSweepRaceCascadeKeepsARacingSubtest(t *testing.T) {
	t.Parallel()
	const report = "WARNING: DATA RACE\n  example.com/pkg.TestRaceAlpha()\n==================\n"
	desc, acc := tierSweepRaceBead(t, report, "TestRaceAlpha/case", "TestCascade")
	const count = "1 failed only from the race and are not listed"
	if !strings.Contains(desc, "  --- FAIL: TestRaceAlpha\n") || strings.Contains(desc, "TestCascade") || !strings.Contains(desc, count) {
		t.Errorf("failures block is wrong:\n%s", desc)
	}
	if !strings.Contains(acc, ": `TestRaceAlpha`. "+count+".") || strings.Contains(acc, "TestCascade") {
		t.Errorf("acceptance is wrong:\n%s", acc)
	}
}

// A racing test named only in race report lines the cap cuts stays listed, while
// the quoted report is still cut (gt-85smt9).
func TestTierSweepRaceCascadeKeepsANameTheCapCut(t *testing.T) {
	t.Parallel()
	const report = "WARNING: DATA RACE\n  example.com/pkg.TestRaceAlpha()\n" +
		strings.Repeat("  frame line\n", 90) + "  example.com/pkg.TestRaceCut()\n==================\n"
	desc, acc := tierSweepRaceBead(t, report, "TestRaceAlpha", "TestRaceCut", "TestCascade")
	const count = "1 failed only from the race and are not listed"
	for _, got := range []string{desc, acc} {
		if !strings.Contains(got, "TestRaceAlpha") || !strings.Contains(got, "TestRaceCut") {
			t.Errorf("racing tests are not both listed:\n%s", got)
		}
		if strings.Contains(got, "TestCascade") || !strings.Contains(got, count) {
			t.Errorf("cascade test is not counted alone:\n%s", got)
		}
	}
	_, rest, _ := strings.Cut(desc, "First data race and first panic")
	quoted, _, _ := strings.Cut(rest, "Failing tests in this unit's log")
	if strings.Contains(quoted, "TestRaceCut") || !strings.Contains(quoted, "... block cut at 80 lines") {
		t.Errorf("the quoted race report is not capped:\n%s", quoted)
	}
}
