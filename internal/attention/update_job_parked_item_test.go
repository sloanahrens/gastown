package attention

import "testing"

// TestUpdateJobParkedItem pins the item a parked update Job launch raises: one
// medium item keyed by the commit, naming the commit, the failure and the
// three events that un-park it, and an item that reads an empty commit or
// failure as unknown rather than hiding it (gt-we2wrr).
func TestUpdateJobParkedItem(t *testing.T) {
	t.Parallel()

	const (
		sha     = "abc123def456"
		failure = "the cluster refused the Job create"
		unparks = "; it un-parks on a newer pair-ready commit, a hand-launched update Job, or a daemon restart"
	)
	for _, tc := range []struct {
		name    string
		sha12   string
		why     string
		key     string
		summary string
	}{
		{
			"a parked launch", sha, failure,
			"update-job-parked:" + sha,
			"update Job launch for commit " + sha + " is parked: " + failure + unparks,
		},
		{
			"an empty commit", "", failure,
			"update-job-parked:unknown",
			"update Job launch for commit unknown is parked: " + failure + unparks,
		},
		{
			"an empty failure", sha, "",
			"update-job-parked:" + sha,
			"update Job launch for commit " + sha + " is parked: unknown" + unparks,
		},
		{
			"both empty", "", "",
			"update-job-parked:unknown",
			"update Job launch for commit unknown is parked: unknown" + unparks,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			item := UpdateJobParkedItem(tc.sha12, tc.why)
			if item.Key != tc.key {
				t.Errorf("Key = %q, want %q", item.Key, tc.key)
			}
			if item.Kind != KindUpdateJobParked {
				t.Errorf("Kind = %q, want %q", item.Kind, KindUpdateJobParked)
			}
			if item.Severity != SeverityMedium {
				t.Errorf("Severity = %q, want %q", item.Severity, SeverityMedium)
			}
			if got := RuleFor(item); got != RuleUpdateJobParked {
				t.Errorf("RuleFor(item) = %q, want %q", got, RuleUpdateJobParked)
			}
			if item.Summary != tc.summary {
				t.Errorf("Summary = %q, want %q", item.Summary, tc.summary)
			}
		})
	}
}
