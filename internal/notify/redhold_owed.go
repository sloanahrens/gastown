package notify

import "time"

// How long a red hold may stand unacknowledged before its email is owed.
const RedHoldMailAfter = 3 * time.Hour

// RedHoldMarker records what was emailed for one red hold. Since is when the
// hold first stood; MailedAt is zero until its email is made.
type RedHoldMarker struct {
	Since    time.Time
	MailedAt time.Time
}

// RedHoldOwed says which pushes are owed for a red hold right now.
type RedHoldOwed struct {
	Mail bool
}

// RedHoldPushesOwed says whether the red-hold email is owed, given when the hold
// first stood, whether it is acknowledged, the marker of what was pushed, and
// now. An acknowledged hold owes nothing. A marker whose Since differs is an
// earlier hold, so the new one starts empty. The returned marker stamps an owed
// email with now: the caller records it only after the email is made, never when
// it fails. Its callers are the red-hold marker file and PushRedHold, which sends
// the email.
func RedHoldPushesOwed(since time.Time, acked bool, m RedHoldMarker, now time.Time) (RedHoldOwed, RedHoldMarker) {
	if since.IsZero() {
		return RedHoldOwed{}, RedHoldMarker{}
	}
	if !m.Since.Equal(since) {
		m = RedHoldMarker{Since: since}
	}
	if acked {
		return RedHoldOwed{}, m
	}
	owed := RedHoldOwed{
		Mail: m.MailedAt.IsZero() && now.Sub(since) >= RedHoldMailAfter,
	}
	if owed.Mail {
		m.MailedAt = now
	}
	return owed, m
}
