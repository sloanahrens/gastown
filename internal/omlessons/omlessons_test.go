package omlessons

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// day is a local instant on 2026-10-D.
func day(d, hour int) time.Time {
	return time.Date(2026, 10, d, hour, 0, 0, 0, time.Local)
}

// lessonFinding is one finding per class, written as om wrote it when the
// class last fired. The list is spelled out here rather than read from the
// table, so a class dropped from the table leaves its finding unclassified
// and fails the test below.
var lessonFinding = map[string]land.ReviewFindingText{
	"fail-open":            {Title: "unreadable main status suppresses escalation (fail-open gate)"},
	"silent-drop":          {Title: "the parser silently drops an unreadable line"},
	"missing-refusal-test": {Title: "the refusal branch has no test"},
	"no-red-when-removed":  {Title: "a test that passes with the logging call deleted"},
	"wall-clock-wait":      {Title: "the test sleeps waiting for the daemon"},
	"non-hermetic-test":    {Title: "the test reads the host's $SHELL", Claim: "not hermetic"},
	"doc-contradicts-code": {Title: "the package doc contradicts the code"},
	"comment-claim":        {Title: "the comment carries a line number"},
	"scope-widened":        {Title: "the change touches files outside the scope"},
	"secret-in-output":     {Title: "the error echoes captured command output"},
	"script-holds-logic":   {Title: "new parsing logic added to a shell script"},
	"unverified-claim":     {Title: "the verification claim has no shown output"},
	"reviewer-did-not-run": {Title: "Gate not run in this review"},
}

// pinnedKeywords spells out each row's keywords here rather than read them from
// the table, so a keyword removed from the table is missing from this list and
// fails TestPinnedKeywordsStayInTheirRow.
var pinnedKeywords = map[string]struct{ Title, Claim []string }{
	"fail-open": {
		Title: []string{"fail-open", "fail open", "reads as clean", "as clean", "reads as success", "as success", "as approval", "does not apply", "treated as absent", "as if it succeeded", "suppresses escalation"},
		Claim: []string{"fail-open", "fail open", "reads the error", "reads a failed", "treats the error", "cannot tell a failed", "suppresses the escalation"},
	},
	"silent-drop": {
		Title: []string{"silently", "swallows", "discards", "drops the input", "ignores the error", "no error is returned"},
		Claim: []string{"silently", "swallowed", "discarded", "no error is returned", "drops the"},
	},
	"missing-refusal-test": {
		Title: []string{"refusal branch", "failing branch", "no assertion", "lacks a test", "lacks tests", "untested", "error path has no"},
		Claim: []string{"no test drives", "only the success path", "is not tested", "no assertion", "the refusal branch"},
	},
	"no-red-when-removed": {
		Title: []string{"passes with the", "passed with the", "passes without", "would still pass", "goes red", "fails without the", "test always passes"},
		Claim: []string{"would still pass", "still passes", "went red", "goes red", "fails when removed", "would pass with"},
	},
	"wall-clock-wait": {
		Title: []string{"sleeps", "a sleep", "time.sleep", "sleeping", "wall clock", "wall-clock", "polls until", "busy-wait", "a wait of"},
		Claim: []string{"sleeps", "a sleep", "time.sleep", "sleeping", "wall clock", "wall-clock", "the real clock", "waits for the clock", "real time"},
	},
	"non-hermetic-test": {
		Title: []string{"non-hermetic", "not hermetic", "hermetic", "host's", "hosts", "environment variable", "package-level", "global state", "live town", "tempdir"},
		Claim: []string{"hermetic", "os.getenv", "the host's", "package-level", "global state", "developer's environment"},
	},
	"doc-contradicts-code": {
		Title: []string{"contradicts", "stale doc", "documentation says", "the doc says"},
		Claim: []string{"contradicts", "documentation says", "the doc says", "no longer true"},
	},
	"comment-claim": {
		Title: []string{"comment", "line number", "misleading", "misstates"},
		Claim: []string{"the comment", "comment says", "comment describes", "comment claims", "the code does not", "misstates", "line number"},
	},
	"scope-widened": {
		Title: []string{"outside the scope", "outside the stated scope", "outside the bead's", "unrelated", "unexplained"},
		Claim: []string{"unrelated", "outside the stated scope", "widens the", "not part of the bead"},
	},
	"secret-in-output": {
		Title: []string{"a secret", "a password", "a credential", "credential on", "credentials in", "token in the", "token printed", "token on the command line", "captured output", "captured command output", "echoes", "echoed"},
		Claim: []string{"a secret", "a password", "a credential", "credential on", "credentials in", "token in the", "token printed", "token on the command line", "captured output", "captured command output", "echoes", "echoed"},
	},
	"script-holds-logic": {
		Title: []string{"shell script", "new script", "python script", "bash script", ".sh file", ".py file"},
		Claim: []string{"shell script", "new script", "python script", "bash script", "adds a script"},
	},
	"unverified-claim": {
		Title: []string{"no shown output", "without output", "no output", "unfalsifiable", "verification claim", "says it passed"},
		Claim: []string{"no output", "not shown", "without showing", "did not show", "unfalsifiable"},
	},
	"reviewer-did-not-run": {
		Title: []string{"gate not run", "gate not executed", "gate commands not executed", "test not run here", "test-first order", "integration-tagged tests not checked", "red-first order", "red-before-fix", "gate commands not run", "integration-tagged tests in the package are not", "integration-tagged files in the package are not"},
		Claim: []string{"not run during this review", "not executed during this review", "not re-run here"},
	},
}

// TestClassTableClaimsItsFindings pins the table from the outside: every
// finding above joins its own class, every class has one, and a finding
// carrying nothing the table knows is unclassified.
func TestClassTableClaimsItsFindings(t *testing.T) {
	t.Parallel()
	for id, f := range lessonFinding {
		if got := Classify(f); got != id {
			t.Errorf("finding %q classified %q, want %q", f.Title, got, id)
		}
	}
	inTable := map[string]bool{}
	for _, c := range classes {
		inTable[c.ID] = true
		if _, ok := lessonFinding[c.ID]; !ok {
			t.Errorf("class %q has no finding here: add one so the class is pinned", c.ID)
		}
	}
	for id := range lessonFinding {
		if !inTable[id] {
			t.Errorf("class %q is missing from the table", id)
		}
	}
	if got := Classify(land.ReviewFindingText{Title: "a finding from a class not yet seeded", Claim: "nothing the table knows"}); got != Unclassified {
		t.Errorf("a finding matching no row classified %q, want %q", got, Unclassified)
	}
}

// TestClassifyWordsIgnoresClass: ClassifyWords matches by the words alone, so
// the finding's own Class neither changes the class its words name nor makes
// words no row has match one.
func TestClassifyWordsIgnoresClass(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"", "doc-contradicts-code", "fail-open", "a-class-not-in-the-table"} {
		for _, f := range []land.ReviewFindingText{
			{Title: "the package doc contradicts the code", Class: class},
			{Claim: "documentation says otherwise", Class: class},
		} {
			if got := ClassifyWords(f); got != "doc-contradicts-code" {
				t.Errorf("ClassifyWords(title %q, claim %q, class %q) = %q, want %q", f.Title, f.Claim, class, got, "doc-contradicts-code")
			}
		}
		unknown := land.ReviewFindingText{Title: "a finding from a class not yet seeded", Claim: "nothing the table knows", Class: class}
		if got := ClassifyWords(unknown); got != Unclassified {
			t.Errorf("ClassifyWords(class %q) of words no row has = %q, want %q", class, got, Unclassified)
		}
	}
}

// pinnedOmClasses spells out each row's om classes here rather than read them
// from the table, so a removed or added entry, or a row with an empty set,
// fails TestPinnedOmClassesStayInTheirRow.
var pinnedOmClasses = map[string][]string{
	"fail-open":            {land.FindingClassBehaviour, land.FindingClassDesign, land.FindingClassMissingTest},
	"silent-drop":          {land.FindingClassBehaviour, land.FindingClassDesign, land.FindingClassMissingTest},
	"missing-refusal-test": {land.FindingClassMissingTest, land.FindingClassBehaviour},
	"no-red-when-removed":  {land.FindingClassMissingTest, land.FindingClassTestStyle},
	"wall-clock-wait":      {land.FindingClassTestStyle, land.FindingClassMissingTest, land.FindingClassDesign, land.FindingClassBehaviour},
	"non-hermetic-test":    {land.FindingClassTestStyle, land.FindingClassMissingTest, land.FindingClassDesign, land.FindingClassBehaviour},
	"doc-contradicts-code": {land.FindingClassComment, land.FindingClassBehaviour},
	"comment-claim":        {land.FindingClassComment},
	"scope-widened":        {land.FindingClassProcess, land.FindingClassDesign, land.FindingClassBehaviour},
	"secret-in-output":     {land.FindingClassBehaviour, land.FindingClassDesign},
	"script-holds-logic":   {land.FindingClassBehaviour, land.FindingClassDesign},
	"unverified-claim":     {land.FindingClassProcess},
	"reviewer-did-not-run": {land.FindingClassProcess, land.FindingClassMissingTest},
}

// TestPinnedOmClassesStayInTheirRow: each row's om class set is what is pinned
// above, so a removed or added entry fails here, and a row with an empty set
// fails too.
func TestPinnedOmClassesStayInTheirRow(t *testing.T) {
	t.Parallel()
	rows := map[string]Class{}
	for _, c := range classes {
		rows[c.ID] = c
		if len(c.OmClasses) == 0 {
			t.Errorf("class %q has an empty om class set: it takes no finding", c.ID)
		}
		if _, ok := pinnedOmClasses[c.ID]; !ok {
			t.Errorf("class %q is in the table but not pinned here", c.ID)
		}
	}
	for id, want := range pinnedOmClasses {
		row, ok := rows[id]
		if !ok {
			t.Errorf("class %q is pinned but missing from the table", id)
			continue
		}
		got := slices.Clone(row.OmClasses)
		wantSorted := slices.Clone(want)
		slices.Sort(got)
		slices.Sort(wantSorted)
		if !slices.Equal(got, wantSorted) {
			t.Errorf("class %q om classes = %v, want %v", id, row.OmClasses, want)
		}
	}
}

// TestClassifyByOmClass: a "shell script" finding joins script-holds-logic
// only for an om class that row can carry; no class still matches by words
// alone.
func TestClassifyByOmClass(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"":                           "script-holds-logic",
		land.FindingClassBehaviour:   "script-holds-logic",
		land.FindingClassDesign:      "script-holds-logic",
		land.FindingClassTestStyle:   Unclassified,
		land.FindingClassProcess:     Unclassified,
		land.FindingClassComment:     Unclassified,
		land.FindingClassMissingTest: Unclassified,
	}
	for class, want := range tests {
		if got := Classify(land.ReviewFindingText{Title: "the new parsing lives in a shell script", Class: class}); got != want {
			t.Errorf("Classify(class %q) = %q, want %q", class, got, want)
		}
	}
}

// TestClassifyOmClassPassesOverARow: a word match on a row whose om class set
// excludes the finding's class is passed over, so a later row may take it.
func TestClassifyOmClassPassesOverARow(t *testing.T) {
	t.Parallel()
	f := land.ReviewFindingText{Title: "the parser silently changes what the comment says", Class: land.FindingClassComment}
	if got := Classify(f); got != "comment-claim" {
		t.Errorf("Classify(title %q, class %q) = %q, want %q", f.Title, f.Class, got, "comment-claim")
	}
}

// TestClassifyUnknownOmClassTakesNoRow: an om class that is none of the
// constants matches no row for any row's words, and is never read as empty.
func TestClassifyUnknownOmClassTakesNoRow(t *testing.T) {
	t.Parallel()
	for _, unknown := range []string{"a-class-not-in-the-table", land.FindingClassBehaviour + " ", "unknown"} {
		for id, f := range lessonFinding {
			f.Class = unknown
			if got := Classify(f); got != Unclassified {
				t.Errorf("class %q: finding %q classified %q, want %q (its words match row %q)", unknown, f.Title, got, Unclassified, id)
			}
		}
	}
}

// TestEveryKeywordClassifiesToItsRow: a finding carrying any keyword of a row
// joins that row, so a keyword moved to the wrong row fails here.
func TestEveryKeywordClassifiesToItsRow(t *testing.T) {
	t.Parallel()
	for _, c := range classes {
		for _, keyword := range c.Title {
			if got := Classify(land.ReviewFindingText{Title: "om wrote: " + keyword}); got != c.ID {
				t.Errorf("title %q classified %q, want %q", keyword, got, c.ID)
			}
		}
		for _, keyword := range c.Claim {
			if got := Classify(land.ReviewFindingText{Claim: "om wrote: " + keyword}); got != c.ID {
				t.Errorf("claim %q classified %q, want %q", keyword, got, c.ID)
			}
		}
	}
}

// notCommentClaim is the want of a row that may join any class but comment-claim.
const notCommentClaim = "not comment-claim"

// TestClassifyCommentClaimClaimNeedsAClaim: a claim that only says the word
// "comment" is not a claim about a wrong comment, so the finding joins no
// comment-claim row; a title that names a comment, or a claim that says the
// comment is wrong, still joins it.
func TestClassifyCommentClaimClaimNeedsAClaim(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		f    land.ReviewFindingText
		want string // the class it joins, or notCommentClaim for any other
	}{
		{"decoder finding that mentions a doc comment", land.ReviewFindingText{
			Title: "Token walk diverges from the Get decoding pattern",
			Claim: "That is stricter and is needed to catch duplicates and a null top level. The doc comment explains the choice, so this",
		}, notCommentClaim},
		{"rebuttal posted as a bead comment", land.ReviewFindingText{
			Title: "a finding from a class not yet seeded",
			Claim: "the author's rebuttal is posted as a bead comment",
		}, Unclassified},
		{"test title that names a comment", land.ReviewFindingText{
			Title: "Comment in TestMultiArmRunRecordFails describes the wrong code path",
		}, "comment-claim"},
		{"claim that says the comment is wrong", land.ReviewFindingText{
			Title: "Resource grant",
			Claim: "the role grants get on Secrets; the comment says names only",
		}, "comment-claim"},
		{"the comment carries a line number", land.ReviewFindingText{Title: "the comment carries a line number"}, "comment-claim"},
	}
	for _, tc := range cases {
		got := Classify(tc.f)
		if got == tc.want || (tc.want == notCommentClaim && got != "comment-claim") {
			continue
		}
		t.Errorf("%s: Classify(title %q, claim %q) = %q, want %q", tc.name, tc.f.Title, tc.f.Claim, got, tc.want)
	}
}

// TestClassifyScopeWidenedNeedsAWidening: a title that only names something
// left out of scope is not a finding that the change widened its scope, so it
// joins no row; a title that says the change reached outside its scope, is
// unrelated, or is unexplained still joins scope-widened.
func TestClassifyScopeWidenedNeedsAWidening(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		f    land.ReviewFindingText
		want string
	}{
		{"a follow-up merely left out of scope", land.ReviewFindingText{
			Title: "DOC_INVENTORY follow-up is out of scope and still open",
		}, Unclassified},
		{"unrelated churn in the walk", land.ReviewFindingText{
			Title: "Unrelated whitespace churn in the walk callback",
		}, "scope-widened"},
		{"the change touches files outside the scope", land.ReviewFindingText{
			Title: "the change touches files outside the scope",
		}, "scope-widened"},
		{"the change reaches outside the scope", land.ReviewFindingText{
			Title: "the change reaches outside the scope",
		}, "scope-widened"},
	}
	for _, tc := range cases {
		if got := Classify(tc.f); got != tc.want {
			t.Errorf("%s: Classify(title %q) = %q, want %q", tc.name, tc.f.Title, got, tc.want)
		}
	}
}

// TestClassifyWallClockNeedsASleep: a finding that says there is no sleep is
// praise for a clock-driven test, not a wait on the wall clock, so it joins no
// row; a finding that names a sleep or the wall clock still joins wall-clock-wait.
func TestClassifyWallClockNeedsASleep(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		f    land.ReviewFindingText
		want string
	}{
		{"praise for a fake clock and no sleep", land.ReviewFindingText{
			Title: "the test uses a fake clock and contains no sleep",
		}, Unclassified},
		{"praise for a wait driven by the injected clock", land.ReviewFindingText{
			Claim: "the wait is driven by the injected clock, so there is no sleep",
		}, Unclassified},
		{"a test that sleeps waiting for the daemon", land.ReviewFindingText{
			Title: "the test sleeps waiting for the daemon",
		}, "wall-clock-wait"},
		{"a sleep before the check", land.ReviewFindingText{
			Title: "a sleep before the check",
		}, "wall-clock-wait"},
		{"a loop that sleeps on the wall clock", land.ReviewFindingText{
			Title: "the loop sleeps on the wall clock",
		}, "wall-clock-wait"},
		{"a real wall-clock window", land.ReviewFindingText{
			Title: "Off-switch test relies on a real 100 ms wall-clock window, against the bead's no-sleep constraint",
		}, "wall-clock-wait"},
	}
	for _, tc := range cases {
		if got := Classify(tc.f); got != tc.want {
			t.Errorf("%s: Classify(title %q, claim %q) = %q, want %q", tc.name, tc.f.Title, tc.f.Claim, got, tc.want)
		}
	}
}

// notScriptHoldsLogic is the want of a row that may join any class but script-holds-logic.
const notScriptHoldsLogic = "not script-holds-logic"

// TestClassifyScriptNeedsAScript: a finding that only names a description or a
// scripts/ path is not a report that a script holds logic, so it joins any class
// but script-holds-logic; a finding that says a shell, bash or python script was
// added still joins it.
func TestClassifyScriptNeedsAScript(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		f    land.ReviewFindingText
		want string // the class it joins, or notScriptHoldsLogic for any other
	}{
		{"the word script inside description", land.ReviewFindingText{
			Title: "report's --date flag is not mentioned",
			Claim: "The README's one-sentence description of the run directory does not say this.",
		}, notScriptHoldsLogic},
		{"check scripts under scripts/", land.ReviewFindingText{
			Title: "Gate commands not executed in this review",
			Claim: "The bead's gate (go vet ./cmd/bd and two check scripts under the scripts directory: see scripts/check-versions.sh, see scripts/check-build-tags.sh) was not run during this review.",
		}, notScriptHoldsLogic},
		{"a scripts/ path in a commit message", land.ReviewFindingText{
			Title: "Pin sha not independently verified against origin/main",
			Claim: "The commit message says `./<scripts directory>/generate-cli-docs.sh --check` passed (see scripts/generate-cli-docs.sh) against it; that result is not re-run here.",
		}, notScriptHoldsLogic},
		{"a shell script holds the parser", land.ReviewFindingText{Title: "new parsing logic added to a shell script"}, "script-holds-logic"},
		{"a python script parses the log", land.ReviewFindingText{Title: "a new python script parses the log"}, "script-holds-logic"},
		{"the new script holds the parser", land.ReviewFindingText{Claim: "the new script holds the parser"}, "script-holds-logic"},
	}
	for _, tc := range cases {
		got := Classify(tc.f)
		if got == tc.want || (tc.want == notScriptHoldsLogic && got != "script-holds-logic") {
			continue
		}
		t.Errorf("%s: Classify(title %q, claim %q) = %q, want %q", tc.name, tc.f.Title, tc.f.Claim, got, tc.want)
	}
}

// notSecretInOutput is the want of a row that may join any class but secret-in-output.
const notSecretInOutput = "not secret-in-output"

// TestClassifySecretNeedsALeak: a finding that holds a secret, password,
// credential or token word only as a name or a quoted rule joins any class but
// secret-in-output; a finding that says a leak reached output, a log or a
// command line, or that the output echoes or echoed it, still joins the row.
func TestClassifySecretNeedsALeak(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, title, claim, want string
	}{
		// al-ar0 5c5c6b78abad: a decoder walks tokens.
		{"a decoder walks the tokens", "Token walk diverges from the Get decoding pattern", "walks the tokens instead, and dec.Token() returns io.EOF for an empty file", notSecretInOutput},
		// al-2ls 3b33cf444dbc: "secret" inside a quoted constraint.
		{"a quoted constraint names a secret", "Home-relative path remains outside the Settled values section", "The bead's constraint says 'No home path, secret or personal name in the text'.", notSecretInOutput},
		// al-vrf ea20388d3b9a: "credential" only as "no credential mounts".
		{"a claim that names no credential mounts", "ci-aux runner availability and parity are asserted, not checked in the repo", "ci-aux runs the same build image and cache mounts as ci-base with no credential mounts.", notSecretInOutput},
		// The propose fixture gt-o is matched by "echoed", so its golden's count stays.
		{"the token is echoed in the error", "the token is echoed in the error", "", "secret-in-output"},
		{"the error echoes captured command output", "the error echoes captured command output", "", "secret-in-output"},
		{"a password is printed in the failure message", "a password is printed in the failure message", "", "secret-in-output"},
		{"a token printed in the log", "", "a token printed in the log", "secret-in-output"},
	}
	for _, tc := range cases {
		got := Classify(land.ReviewFindingText{Title: tc.title, Claim: tc.claim})
		if got == tc.want || (tc.want == notSecretInOutput && got != "secret-in-output") {
			continue
		}
		t.Errorf("%s: Classify(title %q, claim %q) = %q, want %q", tc.name, tc.title, tc.claim, got, tc.want)
	}
}

// notReviewerDidNotRun is the want of a row that may join any class but
// reviewer-did-not-run.
const notReviewerDidNotRun = "not reviewer-did-not-run"

// TestClassifyReviewerDidNotRun: the spellings om wrote when it could not run
// the gate or judge test-first order join reviewer-did-not-run; a finding that
// only names a file or a missing test does not (gt-r9fpg6).
func TestClassifyReviewerDidNotRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		title, claim, want string // a want of notReviewerDidNotRun admits any other class
	}{
		{"Gate not run in this review", "", "reviewer-did-not-run"},
		{"Gate not executed in this review", "", "reviewer-did-not-run"},
		{"Gate not executed by this review", "", "reviewer-did-not-run"},
		{"Gate not executed during review", "", "reviewer-did-not-run"},
		// be-fuu5 fd6f00b8e7d4
		{"Gate commands not executed in this review", "", "reviewer-did-not-run"},
		// al-ydc 8561c9fbf989
		{"Gate and hygiene test not run here", "", "reviewer-did-not-run"},
		{"Test-first order is not visible in the commit history", "", "reviewer-did-not-run"},
		{"Test-first order not verifiable from the commit", "", "reviewer-did-not-run"},
		{"Test-first order cannot be confirmed from the commit", "", "reviewer-did-not-run"},
		{"Test-first order not visible in history", "", "reviewer-did-not-run"},
		{"Test-first order is not evidenced in the commit", "", "reviewer-did-not-run"},
		{"Integration-tagged tests not checked", "", "reviewer-did-not-run"},
		{"Red-first order is not visible in the commit history", "", "reviewer-did-not-run"},
		{"Red-before-fix claim not verified in this review", "", "reviewer-did-not-run"},
		{"Gate commands not run in this review", "", "reviewer-did-not-run"},
		{"Integration-tagged tests in the package are not run by the gate", "", "reviewer-did-not-run"},
		{"Integration-tagged files in the package are not run by the gate", "", "reviewer-did-not-run"},
		// be-c0kf f087c248e507: the claim says the gate result was not re-run.
		{"Pin sha not independently verified against origin/main", "that result is not re-run here", "reviewer-did-not-run"},
		// be-fuu5 8813d6032e1a: names a file, not a gate that was skipped.
		{"Remaining .githooks reader in CI fixture is piece 4's job", "", notReviewerDidNotRun},
		// be-ilif 164b590b2395: names a missing test, not a gate that was skipped.
		{"Parse-error path now returns an error without a test", "", notReviewerDidNotRun},
	}
	for _, tc := range cases {
		got := Classify(land.ReviewFindingText{Title: tc.title, Claim: tc.claim})
		if got == tc.want || (tc.want == notReviewerDidNotRun && got != "reviewer-did-not-run") {
			continue
		}
		t.Errorf("Classify(title %q, claim %q) = %q, want %q", tc.title, tc.claim, got, tc.want)
	}
}

// TestPinnedKeywordsStayInTheirRow: each keyword pinned above is still in its
// row and still joins that row, so a keyword removed from the table fails here
// instead of quietly shrinking the check above.
func TestPinnedKeywordsStayInTheirRow(t *testing.T) {
	t.Parallel()
	for id, want := range pinnedKeywords {
		var row *Class
		for i := range classes {
			if classes[i].ID == id {
				row = &classes[i]
			}
		}
		if row == nil {
			t.Errorf("class %q is pinned but missing from the table", id)
			continue
		}
		for _, keyword := range want.Title {
			if !slices.Contains(row.Title, keyword) {
				t.Errorf("class %q: title keyword %q is no longer in its row", id, keyword)
			}
			if got := Classify(land.ReviewFindingText{Title: "om wrote: " + keyword}); got != id {
				t.Errorf("title %q classified %q, want %q", keyword, got, id)
			}
		}
		for _, keyword := range want.Claim {
			if !slices.Contains(row.Claim, keyword) {
				t.Errorf("class %q: claim keyword %q is no longer in its row", id, keyword)
			}
			if got := Classify(land.ReviewFindingText{Claim: "om wrote: " + keyword}); got != id {
				t.Errorf("claim %q classified %q, want %q", keyword, got, id)
			}
		}
	}
}

// TestClassTableIsWellFormed keeps the table usable as the table: an id is
// what a reader matches a count to, and a keyword is a lowercase substring.
func TestClassTableIsWellFormed(t *testing.T) {
	t.Parallel()
	ids := map[string]bool{}
	for _, c := range classes {
		if c.ID == "" || c.Name == "" {
			t.Errorf("row %+v: want an id and a name", c)
		}
		if ids[c.ID] {
			t.Errorf("class %q appears twice", c.ID)
		}
		ids[c.ID] = true
		if c.Rule < 0 || c.Rule > 15 {
			t.Errorf("class %q carries rule %d, outside the directive's 15", c.ID, c.Rule)
		}
		if len(c.Title) == 0 || len(c.Claim) == 0 {
			t.Errorf("class %q: want keywords for the title and for the claim both", c.ID)
		}
		for _, keyword := range append(append([]string{}, c.Title...), c.Claim...) {
			if keyword == "" {
				t.Errorf("class %q: an empty keyword matches every finding", c.ID)
			}
			if keyword != strings.ToLower(keyword) {
				t.Errorf("class %q: keyword %q is not lowercase, so it never matches", c.ID, keyword)
			}
		}
	}
}

// TestWindowsEndTodayWithoutSince: a run with no --since counts the days
// ending today, and the window before it.
func TestWindowsEndTodayWithoutSince(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 9), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got := sp.Current.Start; !got.Equal(day(24, 0)) {
		t.Errorf("current start = %v, want the 24th", got)
	}
	if got := sp.Current.End; !got.Equal(day(31, 0)) {
		t.Errorf("current end = %v, want the 31st", got)
	}
	if got := sp.Prior.Start; !got.Equal(day(17, 0)) {
		t.Errorf("prior start = %v, want the 17th", got)
	}
	if got := sp.Prior.End; !got.Equal(day(24, 0)) {
		t.Errorf("prior end = %v, want the 24th", got)
	}
	if sp.Days != 7 {
		t.Errorf("days = %d, want 7", sp.Days)
	}
}

// TestWindowsStartOnSince: --since pins the first day, and the window runs its
// length from there, whether or not that day has passed.
func TestWindowsStartOnSince(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 9), day(20, 15), 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := sp.Current.Start; !got.Equal(day(20, 0)) {
		t.Errorf("current start = %v, want the 20th", got)
	}
	if got := sp.Current.End; !got.Equal(day(23, 0)) {
		t.Errorf("current end = %v, want the 23rd", got)
	}
	if got := sp.Prior.Start; !got.Equal(day(17, 0)) {
		t.Errorf("prior start = %v, want the 17th", got)
	}
	if got := sp.Prior.End; !got.Equal(day(20, 0)) {
		t.Errorf("prior end = %v, want the 20th", got)
	}
}

// TestWindowsRejectsAnEmptyWindow: a window of no days would count nothing,
// so a length below one is an error rather than an empty report.
func TestWindowsRejectsAnEmptyWindow(t *testing.T) {
	t.Parallel()
	for _, days := range []int{0, -1} {
		if _, err := Windows(day(30, 9), time.Time{}, days); err == nil {
			t.Errorf("days %d: no error", days)
		}
	}
}

// lessonFixture is the records every clustering case below reads.
func lessonFixture() ([]land.ReviewRecord, Span) {
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		panic(err)
	}
	recs := []land.ReviewRecord{
		// One bead through three rounds: a refusal test, then a test that
		// passes without what it covers, then a minor comment finding.
		{BeadID: "gt-a", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(25, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: "the refusal branch has no test"}}},
		{BeadID: "gt-a", Attempt: 2, Verdict: land.VerdictRequestChanges, At: day(26, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: "a test that passes with the logging call deleted"}}},
		{BeadID: "gt-a", Attempt: 3, Verdict: land.VerdictApprove, At: day(27, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "the comment carries a stale line number"}}},
		// A blocking finding on a bead whose first round is in neither window.
		{BeadID: "gt-f", Attempt: 2, Verdict: land.VerdictRequestChanges, At: day(28, 10),
			FindingText: []land.ReviewFindingText{{Severity: "critical", Title: "the gate reads a missing file as clean"}}},
		// Two findings of a class the table does not know.
		{BeadID: "gt-g", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(29, 10),
			FindingText: []land.ReviewFindingText{
				{Severity: "minor", Title: "a finding from a class not yet seeded"},
				{Severity: "minor", Title: "a finding from a class not yet seeded"},
			}},
		// The window before: a silent drop, a minor sleeping test, and a
		// record written before the log kept finding text.
		{BeadID: "gt-b", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(18, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: "the helper silently swallows the read error"}}},
		{BeadID: "gt-d", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(20, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "the test sleeps waiting for the daemon"}}},
		{BeadID: "gt-c", Attempt: 1, Verdict: land.VerdictApprove, At: day(19, 10)},
		{BeadID: "gt-h", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(21, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "a finding from a class not yet seeded"}}},
		// Before both windows: counted nowhere.
		{BeadID: "gt-e", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(10, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: "the refusal branch has no test"}}},
	}
	return recs, sp
}

// TestClusterCountsEachClassInBothWindows: findings, the beads they were on
// and the rounds burned, per class, for the window and the one before it.
func TestClusterCountsEachClassInBothWindows(t *testing.T) {
	t.Parallel()
	recs, sp := lessonFixture()
	rep := Cluster(recs, sp)
	want := map[string][2]ClassCounts{
		// gt-a's class blocked at attempts 1 and 2, and the bead reached
		// attempt 3: two rounds burned.
		"missing-refusal-test": {{Findings: 1, Majors: 1, Beads: 1, Rounds: 2}, {}},
		"no-red-when-removed":  {{Findings: 1, Majors: 1, Beads: 1, Rounds: 2}, {}},
		// A minor finding burns no round.
		"comment-claim": {{Findings: 1, Beads: 1}, {}},
		// gt-f's first round is older than both windows; its second is a
		// blocking finding here, so the round after the first is counted.
		"fail-open":       {{Findings: 1, Majors: 1, Beads: 1, Rounds: 1}, {}},
		"silent-drop":     {{}, {Findings: 1, Majors: 1, Beads: 1}},
		"wall-clock-wait": {{}, {Findings: 1, Beads: 1}},
	}
	if len(rep.Classes) != len(classes) {
		t.Fatalf("report has %d classes, want the table's %d", len(rep.Classes), len(classes))
	}
	for _, c := range rep.Classes {
		expected, ok := want[c.ID]
		if !ok {
			expected = [2]ClassCounts{}
		}
		if c.Current != expected[0] {
			t.Errorf("%s current = %+v, want %+v", c.ID, c.Current, expected[0])
		}
		if c.Prior != expected[1] {
			t.Errorf("%s prior = %+v, want %+v", c.ID, c.Prior, expected[1])
		}
	}
}

// TestClusterCountsMajorsAlongsideFindings: critical and major findings of a
// class are majors, while minor and info findings are findings only, and a
// row whose findings are all minor or info counts no majors.
func TestClusterCountsMajorsAlongsideFindings(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	const title = "the helper silently swallows the read error"
	const docTitle = "the doc says the retry limit is three"
	recs := []land.ReviewRecord{{BeadID: "gt-m", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(26, 10),
		FindingText: []land.ReviewFindingText{
			{Severity: "critical", Title: title},
			{Severity: "major", Title: title},
			{Severity: "minor", Title: title},
			{Severity: "info", Title: title},
			{Severity: "minor", Title: docTitle},
			{Severity: "info", Title: docTitle},
		}}}
	rep := Cluster(recs, sp)
	row := func(id string) ClassCounts {
		t.Helper()
		for _, c := range rep.Classes {
			if c.ID == id {
				return c.Current
			}
		}
		t.Fatalf("the report has no %s row", id)
		return ClassCounts{}
	}
	if got := row("silent-drop"); got.Findings != 4 || got.Majors != 2 {
		t.Errorf("silent-drop current = %+v, want 4 findings and 2 majors", got)
	}
	if got := row("doc-contradicts-code"); got.Findings != 2 || got.Majors != 0 {
		t.Errorf("doc-contradicts-code current = %+v, want 2 findings and no majors", got)
	}
}

// TestClusterNamesTheWindowsAndTheirVerdicts: each window says its days, how
// many verdicts it holds, and how many of them carried no finding text.
func TestClusterNamesTheWindowsAndTheirVerdicts(t *testing.T) {
	t.Parallel()
	recs, sp := lessonFixture()
	rep := Cluster(recs, sp)
	if rep.Days != 7 {
		t.Errorf("days = %d, want 7", rep.Days)
	}
	wantCurrent := Window{First: "2026-10-24", Last: "2026-10-30", Verdicts: 5}
	if rep.Window != wantCurrent {
		t.Errorf("window = %+v, want %+v", rep.Window, wantCurrent)
	}
	// The prior window's gt-c record was written before the log kept finding
	// text: it counts as a verdict, and as no finding.
	wantPrior := Window{First: "2026-10-17", Last: "2026-10-23", Verdicts: 4, NoFindingText: 1}
	if rep.Prior != wantPrior {
		t.Errorf("prior = %+v, want %+v", rep.Prior, wantPrior)
	}
}

// TestClusterListsUnclassifiedTitles: a finding no class matched is listed by
// title, with its count in each window, most frequent first.
func TestClusterListsUnclassifiedTitles(t *testing.T) {
	t.Parallel()
	recs, sp := lessonFixture()
	rep := Cluster(recs, sp)
	want := []UnclassifiedTitle{{Title: "a finding from a class not yet seeded", Current: 2, Prior: 1}}
	if len(rep.Unclassified) != len(want) {
		t.Fatalf("unclassified = %+v, want %+v", rep.Unclassified, want)
	}
	if rep.Unclassified[0] != want[0] {
		t.Errorf("unclassified = %+v, want %+v", rep.Unclassified, want)
	}
}

// TestClusterOrdersUnclassifiedTitlesByFrequency: the title om writes most is
// the one the reader sees first, and a tie falls to the title's text.
func TestClusterOrdersUnclassifiedTitlesByFrequency(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	recs := []land.ReviewRecord{
		{BeadID: "gt-a", Attempt: 1, At: day(25, 10), FindingText: []land.ReviewFindingText{
			{Title: "zebra, twice"}, {Title: "zebra, twice"}, {Title: "alpha"},
		}},
		{BeadID: "gt-b", Attempt: 1, At: day(26, 10), FindingText: []land.ReviewFindingText{
			{Title: "middle"}, {Title: "middle"},
		}},
	}
	rep := Cluster(recs, sp)
	want := []UnclassifiedTitle{
		{Title: "middle", Current: 2},
		{Title: "zebra, twice", Current: 2},
		{Title: "alpha", Current: 1},
	}
	if len(rep.Unclassified) != len(want) {
		t.Fatalf("unclassified = %+v, want %+v", rep.Unclassified, want)
	}
	for i := range want {
		if rep.Unclassified[i] != want[i] {
			t.Errorf("unclassified[%d] = %+v, want %+v", i, rep.Unclassified[i], want[i])
		}
	}
}

// TestClusterWindowsAreHalfOpen: a record at a window's first instant belongs
// to it, and one at the instant the next window starts does not.
func TestClusterWindowsAreHalfOpen(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	recs := []land.ReviewRecord{
		{BeadID: "gt-first", Attempt: 1, At: sp.Current.Start},
		{BeadID: "gt-after", Attempt: 1, At: sp.Current.End},
		{BeadID: "gt-before", Attempt: 1, At: sp.Prior.Start.Add(-time.Second)},
	}
	rep := Cluster(recs, sp)
	if rep.Window.Verdicts != 1 || rep.Prior.Verdicts != 0 {
		t.Errorf("verdicts = %d current, %d prior; want the first instant in the window and nothing else",
			rep.Window.Verdicts, rep.Prior.Verdicts)
	}
}

// TestClusterNamesTheFirstExampleBeads: a class names up to ExampleBeadLimit
// bead ids, the first in sorted order, from the current window only, and a
// class with no finding in the window names none.
func TestClusterNamesTheFirstExampleBeads(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	const drop = "the helper silently swallows the read error"
	var recs []land.ReviewRecord
	for _, bead := range []string{"gt-e", "gt-b", "gt-d", "gt-a", "gt-c"} {
		recs = append(recs, land.ReviewRecord{BeadID: bead, Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(26, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: drop}}})
	}
	// Sorts before every window bead, so naming it would show the prior
	// window leaking into the examples.
	recs = append(recs, land.ReviewRecord{BeadID: "gt-0", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(19, 10),
		FindingText: []land.ReviewFindingText{{Severity: "major", Title: drop}}})
	rep := Cluster(recs, sp)
	examples := func(id string) []string {
		t.Helper()
		for _, c := range rep.Classes {
			if c.ID == id {
				return c.ExampleBeads
			}
		}
		t.Fatalf("report has no class %q", id)
		return nil
	}
	if got, want := examples("silent-drop"), []string{"gt-a", "gt-b", "gt-c"}; !slices.Equal(got, want) {
		t.Errorf("silent-drop examples = %v, want %v", got, want)
	}
	if got := examples("wall-clock-wait"); len(got) != 0 {
		t.Errorf("wall-clock-wait examples = %v, want none", got)
	}
}

// TestClusterCountsUnmatchedFindingsUnderTheirOmClass: two findings of one om
// class that no row's words match on a bead at attempt 3, one of them major,
// get a row after the table's rows with findings 2, beads 1 and rounds 2, and
// no title in the unclassified list.
func TestClusterCountsUnmatchedFindingsUnderTheirOmClass(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	recs := []land.ReviewRecord{
		{BeadID: "gt-x", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(25, 10),
			FindingText: []land.ReviewFindingText{{Severity: "major", Title: "the parser rejects a valid row", Class: land.FindingClassBehaviour}}},
		{BeadID: "gt-x", Attempt: 3, Verdict: land.VerdictRequestChanges, At: day(27, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "the lookup reorders the columns", Class: land.FindingClassBehaviour}}},
	}
	rep := Cluster(recs, sp)
	if len(rep.Classes) != len(classes)+1 {
		t.Fatalf("report has %d classes, want the table's %d and one om class row", len(rep.Classes), len(classes))
	}
	row := rep.Classes[len(rep.Classes)-1]
	want := ClassRow{
		ID: "om-" + land.FindingClassBehaviour, Name: "om class " + land.FindingClassBehaviour + ", no row's words",
		NoRow: true, Current: ClassCounts{Findings: 2, Majors: 1, Beads: 1, Rounds: 2}, ExampleBeads: []string{"gt-x"},
	}
	if !reflect.DeepEqual(row, want) {
		t.Errorf("om class row = %+v, want %+v", row, want)
	}
	if len(rep.Unclassified) != 0 {
		t.Errorf("unclassified = %+v, want none", rep.Unclassified)
	}
}

// TestClusterOmClassRowFromPriorWindow: a row is appended for an om class seen
// only in the prior window, while a finding with no om class or one not of the
// six stays unclassified and adds no row.
func TestClusterOmClassRowFromPriorWindow(t *testing.T) {
	t.Parallel()
	sp, err := Windows(day(30, 12), time.Time{}, 7)
	if err != nil {
		t.Fatal(err)
	}
	recs := []land.ReviewRecord{
		{BeadID: "gt-p", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(18, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "the parser rejects a valid row", Class: land.FindingClassDesign}}},
		{BeadID: "gt-q", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(26, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "a finding with no om class"}}},
		{BeadID: "gt-r", Attempt: 1, Verdict: land.VerdictRequestChanges, At: day(27, 10),
			FindingText: []land.ReviewFindingText{{Severity: "minor", Title: "a finding from an unknown om class", Class: "a-class-not-in-om"}}},
	}
	rep := Cluster(recs, sp)
	if len(rep.Classes) != len(classes)+1 {
		t.Fatalf("report has %d classes, want the table's %d and one om class row", len(rep.Classes), len(classes))
	}
	row := rep.Classes[len(rep.Classes)-1]
	if row.ID != "om-"+land.FindingClassDesign || !row.NoRow || row.Prior != (ClassCounts{Findings: 1, Beads: 1}) {
		t.Errorf("prior om class row = %+v, want %q with prior findings 1 and beads 1", row, "om-"+land.FindingClassDesign)
	}
	want := []UnclassifiedTitle{{Title: "a finding from an unknown om class", Current: 1}, {Title: "a finding with no om class", Current: 1}}
	if !reflect.DeepEqual(rep.Unclassified, want) {
		t.Errorf("unclassified = %+v, want %+v", rep.Unclassified, want)
	}
}

// TestProposalsDraftNothingForARowNoTableRowTook: a row of five or more
// findings no table row took carries no coverage and drafts nothing.
func TestProposalsDraftNothingForARowNoTableRowTook(t *testing.T) {
	t.Parallel()
	report := Report{Classes: []ClassRow{{ID: "om-" + land.FindingClassBehaviour,
		Name: "om class " + land.FindingClassBehaviour + ", no row's words", NoRow: true,
		Current: ClassCounts{Findings: ProposeMinFindings}, ExampleBeads: []string{"gt-a"}}}}
	got := Proposals(report, map[string]bool{"1": true})
	if len(got) != 1 || !got[0].NoRow || got[0].Coverage != "" || got[0].Drafts() || got[0].TooFew ||
		got[0].Current.Findings != ProposeMinFindings || !reflect.DeepEqual(got[0].Examples, []string{"gt-a"}) {
		t.Errorf("no-row proposal = %+v, want NoRow, no coverage, no draft, counts and examples kept", got)
	}
}

// ClassNames offers every row of the table by id and name, and a caller that
// changes the map leaves the table as it was.
func TestClassNamesIsACopyOfTheTable(t *testing.T) {
	t.Parallel()
	names := ClassNames()
	if len(names) != len(classes) {
		t.Fatalf("ClassNames has %d entries, the table %d rows", len(names), len(classes))
	}
	for _, c := range classes {
		if names[c.ID] != c.Name {
			t.Errorf("ClassNames[%q] = %q, want %q", c.ID, names[c.ID], c.Name)
		}
	}
	names[classes[0].ID] = "changed by the caller"
	if ClassNames()[classes[0].ID] == "changed by the caller" {
		t.Error("a change to the returned map reached the table")
	}
}
