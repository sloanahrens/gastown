package specdispatch

import (
	"strings"
	"testing"
)

// A negation introducing a make target quoted as code (backticks, double or single quotes) is not refused (gt-7oru66).
func TestBoxCheckNegatedQuotedAllowed(t *testing.T) {
	t.Parallel()
	for _, item := range []string{
		"a seat does not run `make lint`", `a seat does not run "make lint"`, "a seat does not run 'make lint'", "a seat is not to run `make gate`", `a seat is not to run "make test"`,
		"a seat is not to run 'make test'", "a seat will never run `make lint`", `a seat will never run "make gate"`, "a seat will never run 'make test'", "a seat does not run `make lint` and will never run `make test`",
	} {
		t.Run(item, func(t *testing.T) {
			t.Parallel()
			if v := lintAcceptance("- [ ] " + item); !v.Clean() {
				t.Fatalf("%q refused: %s", item, v.Line("gt-good"))
			}
		})
	}
}

// A quoted make target with no negation, with another word between the negation and it, or after a negated first command, is refused (gt-7oru66).
func TestBoxCheckNegatedQuotedRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ item, phrase string }{
		{"a seat runs `make lint`", "make lint"}, {`the seat runs "make test"`, "make test"},
		{"a seat does not run the `make lint` target", "make lint"}, {"a seat does not run `make lint`, and `make test` passes", "make test"},
	} {
		t.Run(tc.item, func(t *testing.T) {
			t.Parallel()
			v := lintAcceptance("- [ ] " + tc.item)
			if v.Route != RouteRefuse || v.Field != acceptanceBoxField || !strings.Contains(v.Reason, `"`+tc.phrase+`"`) || !strings.HasSuffix(v.Reason, makeTargetHint) {
				t.Errorf("Lint = %+v, want a refusal on %s naming %q and ending with the hint", v, acceptanceBoxField, tc.phrase)
			}
		})
	}
}
