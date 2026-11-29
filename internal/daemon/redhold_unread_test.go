package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/stretchr/testify/require"
)

// TestRedHoldKeepUnread pins which previous reasons survive an unreadable sweep
// record: the unread rig's sweep reasons, a town-scope one only when gastown's
// record is unread, and images-failed; a readable rig's reason and the kinds read
// by other sources are dropped, and a reason next holds is left as next has it
// (gt-26daaj).
func TestRedHoldKeepUnread(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	reason := func(kind, rig string) dispatch.RedHoldReason {
		return dispatch.RedHoldReason{Kind: kind, Rig: rig, Since: since, Detail: kind + " " + rig}
	}
	rec := func(reasons ...dispatch.RedHoldReason) dispatch.RedHoldRecord {
		return dispatch.RedHoldRecord{Reasons: reasons}
	}
	tests := []struct {
		name    string
		next    dispatch.RedHoldRecord
		prev    dispatch.RedHoldRecord
		unknown []string
		want    dispatch.RedHoldRecord
	}{
		{"no unread rig returns next unchanged", rec(reason(dispatch.RedHoldSweepRed, "alpha")), rec(reason(dispatch.RedHoldSweepRed, "beta")), nil, rec(reason(dispatch.RedHoldSweepRed, "alpha"))},
		{"an unread rig's sweep reasons are carried", rec(), rec(
			reason(dispatch.RedHoldSweepRed, "alpha"),
			reason(dispatch.RedHoldSweepNoResult, "alpha"),
			reason(dispatch.RedHoldGreenStale, "alpha"),
		), []string{"alpha"}, rec(
			reason(dispatch.RedHoldGreenStale, "alpha"),
			reason(dispatch.RedHoldSweepNoResult, "alpha"),
			reason(dispatch.RedHoldSweepRed, "alpha"),
		)},
		{"images-failed is carried when another rig is unread", rec(), rec(reason(dispatch.RedHoldImagesFailed, "")), []string{"alpha"}, rec(reason(dispatch.RedHoldImagesFailed, ""))},
		{"a town-scope sweep reason is carried when gastown is unread", rec(), rec(reason(dispatch.RedHoldSweepRed, ""), reason(dispatch.RedHoldGreenStale, "")), []string{rebuildGTSourceRig}, rec(reason(dispatch.RedHoldGreenStale, ""), reason(dispatch.RedHoldSweepRed, ""))},
		{"a town-scope sweep reason is not carried when only another rig is unread", rec(), rec(reason(dispatch.RedHoldSweepRed, "")), []string{"alpha"}, rec()},
		{"a readable rig's reason is not carried", rec(), rec(reason(dispatch.RedHoldSweepRed, "beta")), []string{"alpha"}, rec()},
		{"behind-main and main-red are never carried", rec(), rec(reason(dispatch.RedHoldBehindMain, ""), reason(dispatch.RedHoldMainRed, "")), []string{"alpha"}, rec()},
		{"a reason next already holds is left as next has it", rec(reason(dispatch.RedHoldSweepRed, "alpha")), rec(dispatch.RedHoldReason{Kind: dispatch.RedHoldSweepRed, Rig: "alpha", Since: since.Add(-time.Hour), Detail: "previous"}), []string{"alpha"}, rec(reason(dispatch.RedHoldSweepRed, "alpha"))},
		{"carried reasons merge into next in kind then rig order", rec(reason(dispatch.RedHoldSweepRed, "beta")), rec(reason(dispatch.RedHoldGreenStale, "alpha"), reason(dispatch.RedHoldSweepRed, "alpha")), []string{"alpha"}, rec(reason(dispatch.RedHoldGreenStale, "alpha"), reason(dispatch.RedHoldSweepRed, "alpha"), reason(dispatch.RedHoldSweepRed, "beta"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, redHoldKeepUnread(tt.next, tt.prev, tt.unknown))
		})
	}
}
