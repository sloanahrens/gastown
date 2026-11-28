package cloudledger_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

// noApps is a Source that cannot name its apps, so OffApps refuses it before any method runs.
type noApps struct{ cloudledger.Source }

// fakeSource names its apps and answers each one's last release line.
type fakeSource struct {
	noApps
	apps    []string
	appsErr error
	last    map[string]cloudledger.Release
	lastErr map[string]error
}

func (f fakeSource) Apps(context.Context) ([]string, error) { return f.apps, f.appsErr }
func (f fakeSource) LastRelease(_ context.Context, app string) (cloudledger.Release, error) {
	return f.last[app], f.lastErr[app]
}

func TestOffApps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-30 * time.Minute)
	cases := []struct {
		name string
		apps []string
		last map[string]cloudledger.Release
		want []string
	}{
		{"fresh skip app_off", []string{"app"}, map[string]cloudledger.Release{"app": {At: fresh, Action: "skip", Reason: "app_off"}}, []string{"app"}},
		{"other reason", []string{"app"}, map[string]cloudledger.Release{"app": {At: fresh, Action: "skip", Reason: "green"}}, nil},
		{"other action", []string{"app"}, map[string]cloudledger.Release{"app": {At: fresh, Action: "deploy", Reason: "app_off"}}, nil},
		{"older than OffMaxAge", []string{"app"}, map[string]cloudledger.Release{"app": {At: now.Add(-cloudledger.OffMaxAge - time.Minute), Action: "skip", Reason: "app_off"}}, nil},
		{"exactly OffMaxAge", []string{"app"}, map[string]cloudledger.Release{"app": {At: now.Add(-cloudledger.OffMaxAge), Action: "skip", Reason: "app_off"}}, []string{"app"}},
		{"zero time", []string{"app"}, map[string]cloudledger.Release{"app": {Action: "skip", Reason: "app_off"}}, nil},
		{"name order", []string{"zeta", "alpha"}, map[string]cloudledger.Release{"zeta": {At: fresh, Action: "skip", Reason: "app_off"}, "alpha": {At: fresh, Action: "skip", Reason: "app_off"}}, []string{"alpha", "zeta"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := cloudledger.OffApps(context.Background(), fakeSource{apps: tc.apps, last: tc.last}, now)
			if err != nil {
				t.Fatalf("OffApps: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("off apps = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOffAppsReadFailures(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	off := cloudledger.Release{At: now.Add(-time.Minute), Action: "skip", Reason: "app_off"}
	boom := errors.New("boom")
	if got, err := cloudledger.OffApps(context.Background(), fakeSource{appsErr: boom}, now); got != nil || !errors.Is(err, boom) {
		t.Errorf("lister error = %v, %v; want no apps and the error", got, err)
	}
	if got, err := cloudledger.OffApps(context.Background(), noApps{}, now); got != nil || err == nil {
		t.Errorf("a source that cannot list = %v, %v; want no apps and an error", got, err)
	}
	oneErr := fakeSource{apps: []string{"bad", "good"}, last: map[string]cloudledger.Release{"good": off}, lastErr: map[string]error{"bad": boom}}
	if got, err := cloudledger.OffApps(context.Background(), oneErr, now); !slices.Equal(got, []string{"good"}) || !errors.Is(err, boom) {
		t.Errorf("one read error = %v, %v; want good beside the error", got, err)
	}
	noRel := fakeSource{apps: []string{"gone", "good"}, last: map[string]cloudledger.Release{"good": off}, lastErr: map[string]error{"gone": cloudledger.ErrNoRelease}}
	if got, err := cloudledger.OffApps(context.Background(), noRel, now); !slices.Equal(got, []string{"good"}) || err != nil {
		t.Errorf("ErrNoRelease = %v, %v; want good and no error", got, err)
	}
}
