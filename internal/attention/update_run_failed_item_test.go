package attention

import "testing"

// TestUpdateRunFailedItem pins the item an update run that ended failed or
// aborted raises: one medium item keyed by the commit, naming the commit, the
// outcome, the step and the detail, and saying the next run clears it; an empty
// argument reads as unknown rather than hiding it (gt-7xuvfi).
func TestUpdateRunFailedItem(t *testing.T) {
	t.Parallel()

	const (
		sha     = "abc123def456"
		outcome = "failed"
		step    = "roll"
		detail  = "the roll Job exited 1 on the trackerd RBAC gap"
		clears  = "; the next run replaces this record and clears the item"
	)
	for _, tc := range []struct {
		name    string
		sha12   string
		outcome string
		step    string
		detail  string
		key     string
		summary string
	}{
		{
			"a failed run", sha, outcome, step, detail,
			"update-run-failed:" + sha,
			"gt update " + sha + " ended " + outcome + " at the " + step + " step: " + detail + clears,
		},
		{
			"an empty commit", "", outcome, step, detail,
			"update-run-failed:unknown",
			"gt update unknown ended " + outcome + " at the " + step + " step: " + detail + clears,
		},
		{
			"an empty outcome", sha, "", step, detail,
			"update-run-failed:" + sha,
			"gt update " + sha + " ended unknown at the " + step + " step: " + detail + clears,
		},
		{
			"an empty step", sha, outcome, "", detail,
			"update-run-failed:" + sha,
			"gt update " + sha + " ended " + outcome + " at the unknown step: " + detail + clears,
		},
		{
			"an empty detail", sha, outcome, step, "",
			"update-run-failed:" + sha,
			"gt update " + sha + " ended " + outcome + " at the " + step + " step: unknown" + clears,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			item := UpdateRunFailedItem(tc.sha12, tc.outcome, tc.step, tc.detail)
			if item.Key != tc.key {
				t.Errorf("Key = %q, want %q", item.Key, tc.key)
			}
			if item.Kind != KindUpdateRunFailed {
				t.Errorf("Kind = %q, want %q", item.Kind, KindUpdateRunFailed)
			}
			if item.Severity != SeverityMedium {
				t.Errorf("Severity = %q, want %q", item.Severity, SeverityMedium)
			}
			if got := RuleFor(item); got != RuleUpdateRunFailed {
				t.Errorf("RuleFor(item) = %q, want %q", got, RuleUpdateRunFailed)
			}
			if item.Summary != tc.summary {
				t.Errorf("Summary = %q, want %q", item.Summary, tc.summary)
			}
		})
	}
}
