package directives

import (
	"strings"
	"testing"
)

// TestPolecatDirectiveHoldsTownRules pins gt-otlzxe: the Secrets, Names and
// timeout rules under "Town rules that always apply" and rule 15's TASK.md sentence.
func TestPolecatDirectiveHoldsTownRules(t *testing.T) {
	t.Parallel()
	text := readDirective(t, "polecat.md")

	t.Run("Town rules that always apply carry secrets, names and timeout", func(t *testing.T) {
		t.Parallel()
		section := directiveSection(t, text, "\n## Town rules that always apply\n")
		for _, want := range []string{
			`**Secrets.** Never print, copy or commit a secret, key or token, in code, a fixture, a log, a bead or a report.`,
			`**Names.** Sign as your seat. Never write a person's name or email into a commit, comment, bead, doc or fixture; write "the operator".`,
			"**A timeout or kill is a defect.** If a command or tool times out or is killed, do not raise the limit or retry it later: say which command, how long and what it waited on in `gt done --finding`.",
		} {
			if !strings.Contains(section, want) {
				t.Errorf("the Town rules section lacks %q", want)
			}
		}
	})

	t.Run("rule 15 carries the TASK.md Comments sentence", func(t *testing.T) {
		t.Parallel()
		rule := directiveSection(t, text, "\n## 15. Rework: answer every open finding\n")
		const sentence = "Read the Comments section of TASK.md too: a REWORK FIX comment there is the bead author's answer and overrides."
		if !strings.Contains(rule, "Fix every finding in it. "+sentence) {
			t.Errorf("rule 15 does not carry %q after \"Fix every finding in it.\"", sentence)
		}
	})
}

func directiveSection(t *testing.T, text, heading string) string {
	t.Helper()
	_, after, ok := strings.Cut(text, heading)
	if !ok {
		t.Fatalf("polecat.md has no %q section", strings.TrimSpace(heading))
	}
	end := strings.Index(after, "\n## ")
	if end < 0 {
		t.Fatalf("the %q section has no following `## ` heading", strings.TrimSpace(heading))
	}
	return after[:end]
}
