package notify

import (
	"testing"
	"time"
)

// sameMarker compares markers by instant, so the location a time was built in does not count.
func sameMarker(a, b RedHoldMarker) bool {
	return a.Since.Equal(b.Since) && a.MailedAt.Equal(b.MailedAt)
}

// A 31 minute unacknowledged red hold owes nothing: the red hold is emailed,
// never texted (gt-b28tuz).
func TestRedHoldOwesNoTextBeforeTheEmail(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	owed, _ := RedHoldPushesOwed(now.Add(-31*time.Minute), false, RedHoldMarker{}, now)
	if owed != (RedHoldOwed{}) {
		t.Errorf("RedHoldPushesOwed at 31 minutes = %+v, want the zero RedHoldOwed", owed)
	}
}

// A red hold owes its email at 3 hours, once; a hold with a later Since is a new
// hold and owes it again (gt-s3rec.3).
func TestRedHoldPushesOwed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	cases := []struct {
		name       string
		since      time.Time
		acked      bool
		marker     RedHoldMarker
		want       RedHoldOwed
		wantMarker RedHoldMarker
	}{
		{"no hold: nothing owed, zero marker", time.Time{}, false, RedHoldMarker{}, RedHoldOwed{}, RedHoldMarker{}},
		{"under 3 hours: nothing owed", ago(31 * time.Minute), false, RedHoldMarker{},
			RedHoldOwed{}, RedHoldMarker{Since: ago(31 * time.Minute)}},
		{"at 3 hours: email owed", ago(3 * time.Hour), false, RedHoldMarker{},
			RedHoldOwed{Mail: true}, RedHoldMarker{Since: ago(3 * time.Hour), MailedAt: now}},
		{"email already sent: not owed again", ago(4 * time.Hour), false,
			RedHoldMarker{Since: ago(4 * time.Hour), MailedAt: ago(time.Hour)},
			RedHoldOwed{}, RedHoldMarker{Since: ago(4 * time.Hour), MailedAt: ago(time.Hour)}},
		{"acknowledged: nothing owed, marker kept", ago(4 * time.Hour), true,
			RedHoldMarker{Since: ago(4 * time.Hour), MailedAt: ago(3 * time.Hour)},
			RedHoldOwed{}, RedHoldMarker{Since: ago(4 * time.Hour), MailedAt: ago(3 * time.Hour)}},
		{"later Since after an earlier hold: email owed again", ago(3 * time.Hour), false,
			RedHoldMarker{Since: ago(5 * time.Hour), MailedAt: ago(4 * time.Hour)},
			RedHoldOwed{Mail: true}, RedHoldMarker{Since: ago(3 * time.Hour), MailedAt: now}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owed, got := RedHoldPushesOwed(tc.since, tc.acked, tc.marker, now)
			if owed != tc.want {
				t.Errorf("RedHoldPushesOwed owed = %+v, want %+v", owed, tc.want)
			}
			if !sameMarker(got, tc.wantMarker) {
				t.Errorf("RedHoldPushesOwed marker = %+v, want %+v", got, tc.wantMarker)
			}
		})
	}
}
