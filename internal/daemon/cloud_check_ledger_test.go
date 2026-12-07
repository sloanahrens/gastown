package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

// fakeCloudLedgerSource answers the heartbeat read only; the check makes no other.
type fakeCloudLedgerSource struct {
	cloudledger.Source
	heartbeat time.Time
	err       error
}

func (f fakeCloudLedgerSource) Heartbeat(context.Context) (time.Time, error) {
	return f.heartbeat, f.err
}

func TestCloudLedgerStale(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	readErr := errors.New("connection refused")
	tests := []struct {
		name      string
		source    fakeCloudLedgerSource
		wantStale bool
		wantLine  string
		wantErr   error
	}{
		{"old heartbeat is stale", fakeCloudLedgerSource{heartbeat: now.Add(-2 * time.Hour)}, true, "2h0m0s old", nil},
		{"no heartbeat is stale", fakeCloudLedgerSource{err: cloudledger.ErrNoHeartbeat}, true, "no patrol heartbeat", nil},
		{"fresh heartbeat is not stale", fakeCloudLedgerSource{heartbeat: now.Add(-10 * time.Minute)}, false, "", nil},
		{"failed read returns its error", fakeCloudLedgerSource{err: readErr}, false, "", readErr},
		{"not configured returns its error", fakeCloudLedgerSource{err: cloudledger.ErrNotConfigured}, false, "", cloudledger.ErrNotConfigured},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			line, stale, err := cloudLedgerStale(t.Context(), tt.source, now)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if stale != tt.wantStale || !strings.Contains(line, tt.wantLine) || (!stale && line != "") {
				t.Errorf("stale = %v line = %q, want stale %v with line containing %q", stale, line, tt.wantStale, tt.wantLine)
			}
		})
	}
}
