package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

// fakeCloudLedgerSource answers the heartbeat read only; a source that cannot
// list its apps says nothing about the release bot.
type fakeCloudLedgerSource struct {
	cloudledger.Source
	heartbeat time.Time
	err       error
}

func (f fakeCloudLedgerSource) Heartbeat(context.Context) (time.Time, error) {
	return f.heartbeat, f.err
}

// fakeReleaseLedgerSource adds the release bot's rows: the apps it lists and
// each app's newest row, an absent app being one with no row.
type fakeReleaseLedgerSource struct {
	fakeCloudLedgerSource
	apps    []string
	appsErr error
	last    map[string]cloudledger.Release
	lastErr map[string]error
}

func (f fakeReleaseLedgerSource) Apps(context.Context) ([]string, error) {
	return f.apps, f.appsErr
}

func (f fakeReleaseLedgerSource) LastRelease(_ context.Context, app string) (cloudledger.Release, error) {
	if err := f.lastErr[app]; err != nil {
		return cloudledger.Release{}, err
	}
	rel, ok := f.last[app]
	if !ok {
		return cloudledger.Release{}, cloudledger.ErrNoRelease
	}
	return rel, nil
}

func TestCloudLedgerStale(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	readErr := errors.New("connection refused")
	fresh := fakeCloudLedgerSource{heartbeat: now.Add(-10 * time.Minute)}
	tests := []struct {
		name      string
		source    cloudledger.Source
		wantStale bool
		wantLine  string
		wantErr   error
	}{
		{"old heartbeat is stale", fakeCloudLedgerSource{heartbeat: now.Add(-2 * time.Hour)}, true, "2h0m0s old", nil},
		{"no heartbeat is stale", fakeCloudLedgerSource{err: cloudledger.ErrNoHeartbeat}, true, "no patrol heartbeat", nil},
		{"fresh heartbeat is not stale", fresh, false, "", nil},
		{"failed read returns its error", fakeCloudLedgerSource{err: readErr}, false, "", readErr},
		{"not configured returns its error", fakeCloudLedgerSource{err: cloudledger.ErrNotConfigured}, false, "", cloudledger.ErrNotConfigured},
		{"old newest release is stale", fakeReleaseLedgerSource{fakeCloudLedgerSource: fresh, apps: []string{"alpha", "beta"},
			last: map[string]cloudledger.Release{"alpha": {At: now.Add(-3 * time.Hour)}, "beta": {At: now.Add(-4 * time.Hour)}}}, true, "newest release bot row is 3h0m0s old", nil},
		{"no release is stale", fakeReleaseLedgerSource{fakeCloudLedgerSource: fresh, apps: []string{"alpha", "beta"}}, true, "no release bot row", nil},
		{"one fresh app among old ones is not stale", fakeReleaseLedgerSource{fakeCloudLedgerSource: fresh, apps: []string{"alpha", "beta", "gamma"},
			last: map[string]cloudledger.Release{"alpha": {At: now.Add(-3 * time.Hour)}, "gamma": {At: now.Add(-10 * time.Minute)}}}, false, "", nil},
		{"failed app list returns its error", fakeReleaseLedgerSource{fakeCloudLedgerSource: fresh, appsErr: readErr}, false, "", readErr},
		{"failed release read returns its error", fakeReleaseLedgerSource{fakeCloudLedgerSource: fresh, apps: []string{"alpha"}, lastErr: map[string]error{"alpha": readErr}}, false, "", readErr},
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
