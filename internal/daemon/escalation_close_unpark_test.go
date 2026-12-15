package daemon

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

func TestEscalationCloseUnparksADeferredBead(t *testing.T) {
	t.Parallel()
	line := func(s string) string { return "escalation_close: gastown/capable: hq-esc1 " + s }
	settle := line("settled without a nudge: seat no longer holds related bead gt-work1")
	tests := []struct {
		name     string
		seam     bool
		released bool
		err      error
		want     escalationOutcome
		wantLogs []string
	}{
		{"released returns the bead and settles", true, true, nil, escalationSettled, []string{line("returned bead gt-work1 from deferred to open"), settle}},
		{"not released settles with no returned line", true, false, nil, escalationSettled, []string{settle}},
		{"error keeps the close pending", true, false, errors.New("boom"), escalationPending, []string{line("cannot return bead gt-work1 from deferred to open, will retry: boom")}},
		{"no unpark seam calls nothing", false, false, nil, escalationSettled, []string{settle}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logs := &recordingLogger{}
			seams := escalationCloseSeams{holding: func(string, string) (string, error) { return "", nil }, logf: logs.Printf}
			if tt.seam {
				seams.unpark = func(bead, holder string) (bool, error) {
					if bead != closeTestBead || holder != closeTestSeat {
						t.Errorf("unpark(%q, %q), want (%q, %q)", bead, holder, closeTestBead, closeTestSeat)
					}
					return tt.released, tt.err
				}
			}
			esc := patrolscan.Escalation{ID: closeTestEscID, EscalatedBy: closeTestSeat, RelatedBead: closeTestBead}
			got := judgeEscalationClose(seams, "gastown", esc, &escalationSendBudget{}, false, nil)
			if got != tt.want || !slices.Equal(logs.lines, tt.wantLogs) {
				t.Errorf("outcome %v, log %q; want %v, %q", got, logs.lines, tt.want, tt.wantLogs)
			}
		})
	}
}
