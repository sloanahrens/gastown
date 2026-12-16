package specdispatch

import (
	"strings"
	"testing"
)

const gateCommandHint = `the landing gate runs the Gate command after the seat submits, so it is not a box; tick the named tests, or write "(read it from the diff; the landing gate runs it)"`

// A box saying the Gate command exits 0, passes, succeeds or is green is refused on acceptance, nested or not, with the hint (gt-gft3s0).
func TestBoxCheckGateCommandRefused(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"- [ ] the gate command exits 0",
		"- [ ] The Gate command passes",
		"- [ ] the gate command succeeds",
		"- [ ] the gate command is green",
		"- [ ] the gate command exits 0 (it runs part 1's test too) and no file changed",
		"- [ ] a named test passes\n  - [ ] the gate command exits 0 (it runs part 1's test too) and no file changed",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			v := lintAcceptance(text)
			if v.Route != RouteRefuse || v.Field != acceptanceBoxField || !strings.Contains(v.Reason, `"gate command"`) || !strings.HasSuffix(v.Reason, gateCommandHint) {
				t.Errorf("Lint = %+v, want a refusal on %s naming %q and ending with the hint", v, acceptanceBoxField, "gate command")
			}
		})
	}
}

// A named test, the diff, the Gate section or a narrow go vet is not refused, and a make-target refusal keeps its reason with no new hint (gt-gft3s0).
func TestBoxCheckGateCommandAllowed(t *testing.T) {
	t.Parallel()
	for _, item := range []string{"a named test passes", "(read it from the diff; the landing gate runs it)", "the Gate section names the test", "go vet ./internal/specdispatch passes"} {
		t.Run(item, func(t *testing.T) {
			t.Parallel()
			if v := lintAcceptance("- [ ] " + item); !v.Clean() {
				t.Fatalf("%q refused: %s", item, v.Line("gt-good"))
			}
		})
	}
	t.Run("make target keeps its reason", func(t *testing.T) {
		t.Parallel()
		want := `item "make gate passes" names "make gate", a step a polecat cannot run; the overseer-run steps belong in the Gate, as owed by the overseer; ` + makeTargetHint
		if got := lintAcceptance("- [ ] make gate passes").Reason; got != want {
			t.Errorf("reason = %q, want %q", got, want)
		}
	})
}
