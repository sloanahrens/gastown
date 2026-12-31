package attention

import (
	"testing"
	"time"
)

// TestHostMacTestsTables pins the judge's kind, rule, flags and owner.
func TestHostMacTestsTables(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindHostMacTests
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindHostMacTests)
	}
	if got := RuleFor(Item{Kind: KindHostMacTests}); got != RuleHostMacTests {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostMacTests, got, RuleHostMacTests)
	}
	if f, ok := Flags(RuleHostMacTests); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostMacTests, f, ok)
	}
	if got := RuleOwner(RuleHostMacTests); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostMacTests, got, OwnerOverseer)
	}
}

// TestMacTestsItems is the red-cause and commit-freshness arithmetic.
func TestMacTestsItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	const own = "abcdef1234567890"
	for _, tc := range []struct {
		name      string
		failure   string
		run       MacTestsRun
		own       string // "" uses own
		startedAt time.Time
		want      string // "" wants no item
	}{
		{"publisher error", "exit 1", MacTestsRun{}, "", now, "Mac test run failed: exit 1"},
		{"failed", "", MacTestsRun{Commit: own, Failed: []string{"pkg TestFail"}}, "", now, "Mac tests red: failed: pkg TestFail"},
		{"skipped", "", MacTestsRun{Commit: own, Skipped: []string{"pkg TestSkip"}}, "", now, "Mac tests red: skipped: pkg TestSkip"},
		{"missing", "", MacTestsRun{Commit: own, Missing: []string{"pkg TestMiss"}}, "", now, "Mac tests red: missing: pkg TestMiss"},
		{"all three lists", "", MacTestsRun{Commit: own, Failed: []string{"a A"}, Skipped: []string{"b B"}, Missing: []string{"c C"}}, "", now, "Mac tests red: failed: a A; skipped: b B; missing: c C"},
		{"six failed names name five", "", MacTestsRun{Commit: own, Failed: []string{"a1", "a2", "a3", "a4", "a5", "a6"}}, "", now, "Mac tests red: failed: a1, a2, a3, a4, a5 (+1 more)"},
		{"six names across lists name five", "", MacTestsRun{Commit: own, Failed: []string{"a1", "a2", "a3"}, Skipped: []string{"b1", "b2", "b3"}}, "", now, "Mac tests red: failed: a1, a2, a3; skipped: b1, b2 (+1 more)"},
		{"green for the running commit", "", MacTestsRun{Commit: own}, "", now.Add(-time.Hour), ""},
		{"green for an abbreviated run commit", "", MacTestsRun{Commit: "abcdef12"}, "", now.Add(-time.Hour), ""},
		{"green for an abbreviated build commit", "", MacTestsRun{Commit: own}, "abcdef12", now.Add(-time.Hour), ""},
		{"older commit at 1 hour", "", MacTestsRun{Commit: "111111111111"}, "", now.Add(-time.Hour), ""},
		{"older commit at 3 hours", "", MacTestsRun{Commit: "111111111111"}, "", now.Add(-3 * time.Hour), `Mac test result is for commit "111111111111", not "abcdef1234567890" (daemon up 3h0m0s)`},
		{"no result at 1 hour", "", MacTestsRun{}, "", now.Add(-time.Hour), ""},
		{"no result at 3 hours", "", MacTestsRun{}, "", now.Add(-3 * time.Hour), `no Mac test result for commit "abcdef1234567890" (daemon up 3h0m0s)`},
		{"older commit at exactly 2 hours", "", MacTestsRun{Commit: "111111111111"}, "", now.Add(-2 * time.Hour), ""},
		{"red and older commit are one item", "", MacTestsRun{Commit: "111111111111", Failed: []string{"pkg TestFail"}}, "", now.Add(-3 * time.Hour), `Mac tests red: failed: pkg TestFail; Mac test result is for commit "111111111111", not "abcdef1234567890" (daemon up 3h0m0s)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ownCommit := tc.own
			if ownCommit == "" {
				ownCommit = own
			}
			items := MacTestsItems(tc.failure, tc.run, ownCommit, tc.startedAt, now)
			if tc.want == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			it := items[0]
			if it.Kind != KindHostMacTests || it.Severity != SeverityLow || it.Key != RuleHostMacTests {
				t.Errorf("item = %+v, want a low %q item keyed %q", it, KindHostMacTests, RuleHostMacTests)
			}
			if it.Summary != tc.want {
				t.Errorf("Summary = %q, want %q", it.Summary, tc.want)
			}
		})
	}
}
