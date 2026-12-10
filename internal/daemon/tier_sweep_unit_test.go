package daemon

import (
	"strings"
	"testing"
)

func TestTierSweepUnitLabel(t *testing.T) {
	t.Parallel()
	const unit = "./internal/cmd"
	label := tierSweepUnitLabel("gastown", "race", unit)
	if got := tierSweepUnitLabel("gastown", "race", unit); got != label {
		t.Errorf("the same input twice = %q then %q, want one label", label, got)
	}
	for _, other := range []string{tierSweepUnitLabel("gastown", "race", "./internal/x"), tierSweepUnitLabel("gastown", "integration", unit), tierSweepUnitLabel("other", "race", unit)} {
		if other == label {
			t.Errorf("another unit, tier or rig shares the label %q", other)
		}
	}
	const prefix = "sweep-unit:integration:"
	for _, u := range []string{unit, "TestFoo/bar baz"} {
		got := tierSweepUnitLabel("gastown", "integration", u)
		hex, ok := strings.CutPrefix(got, prefix)
		if !ok || len(hex) != 10 || strings.Trim(hex, "0123456789abcdef") != "" || strings.ContainsAny(got, " /.") {
			t.Errorf("unit %q: label %q is not %q plus 10 lowercase hex with no space, slash or dot", u, got, prefix)
		}
	}
	if got, want := tierSweepUnitLabel("gastown", "race", unit), "sweep-unit:race:52f95e9913"; got != want {
		t.Errorf("label = %q, want %q", got, want)
	}
}
