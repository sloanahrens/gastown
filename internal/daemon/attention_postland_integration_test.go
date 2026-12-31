//go:build !integration

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

type postLandIntegrationAttnTestWant struct{ key, prefix, contains string }

func postLandIntegrationAttnTestStore(t *testing.T, state landworker.MainState) landworker.MainStateStore {
	t.Helper()
	s := &landworker.MemoryMainState{}
	if err := s.Save(state); err != nil {
		t.Fatalf("seeding the store: %v", err)
	}
	return s
}

// postLandIntegrationAttnTestRunner registers the rig's landed-integration runner over store, with a status reader so status mode is on.
func postLandIntegrationAttnTestRunner(f *attentionFixture, store landworker.MainStateStore) *landworker.PostLandRunner {
	r := &landworker.PostLandRunner{Rig: attentionRig, State: store, Timeout: 30 * time.Minute, Logf: func(string, ...any) {},
		StatusContext: func() string { return "ci / post-land-integration (push)" },
		Status:        func(context.Context, landworker.PostLand) (*forgejo.CombinedStatus, error) { return nil, nil }}
	f.d.postLandIntegrationRunners.set(attentionRig, r)
	return r
}

// TestPostLandIntegrationAttnTestItems: every landed-integration silence gives one item of the existing post-land kind and severity under the integration prefix; a healthy runner and a rig with no integration runner add none, and the post-land command's own key is unchanged.
func TestPostLandIntegrationAttnTestItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		wire func(t *testing.T, f *attentionFixture)
		want []postLandIntegrationAttnTestWant
	}{
		{"timed out", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{PostLandPending: []landworker.PendingPostLand{{Land: landworker.PostLand{Commit: "aaaa11112222"}, Context: "ci / post-land-integration (push)", Since: now.Add(-time.Hour), LastState: "pending"}}}))
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-unknown:" + attentionRig + ":aaaa11112222", "post-land-integration", "ci / post-land-integration (push)"}}},
		{"canceled run", func(t *testing.T, f *attentionFixture) {
			m := landworker.MainState{PostLandPending: []landworker.PendingPostLand{{Land: landworker.PostLand{Commit: "bbbb11112222"}, Context: "ci", Since: now.Add(-time.Minute)}}}
			m.PostLandPending[0].OrphanedAt, m.PostLandPending[0].OrphanRun = now.Add(-time.Minute), "11205 canceled"
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, m))
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-unknown:" + attentionRig + ":bbbb11112222", "post-land-integration", "11205 canceled"}}},
		{"dropped entries", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{PostLandDropped: &landworker.PostLandDropped{Count: 3, Oldest: "cccc11112222", At: now.Add(-time.Hour)}}))
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-dropped:" + attentionRig, "post-land-integration", "3 pending"}}},
		{"store failure", func(t *testing.T, f *attentionFixture) {
			s := &switchMainState{}
			s.failSave(errors.New("read-only store"))
			postLandIntegrationAttnTestRunner(f, s).Trigger(context.Background(), landworker.PostLand{Commit: "dddd11112222"})
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-store-failure:" + attentionRig, "post-land-integration", "read-only store"}}},
		{"unreadable store", func(t *testing.T, f *attentionFixture) {
			s := &switchMainState{}
			s.failLoad(errors.New("permission denied"))
			postLandIntegrationAttnTestRunner(f, s)
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-store-failure:" + attentionRig, "post-land-integration", "permission denied"}}},
		{"healthy runner", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{}))
		}, nil},
		{"unreadable settings file", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{}))
			rigPath := t.TempDir()
			if err := os.MkdirAll(filepath.Join(rigPath, "settings", "config.json"), 0o755); err != nil {
				t.Fatalf("making the settings file unreadable: %v", err)
			}
			f.d.postLandIntegrationRunners.setSettingsPath(attentionRig, rigPath)
		}, []postLandIntegrationAttnTestWant{{"post-land-integration-settings-unreadable:" + attentionRig, "post-land-integration", "check is off until it can be"}}},
		{"missing settings file", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{}))
			f.d.postLandIntegrationRunners.setSettingsPath(attentionRig, t.TempDir())
		}, nil},
		{"unset status", func(t *testing.T, f *attentionFixture) {
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{}))
			rigPath := t.TempDir()
			postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`)
			f.d.postLandIntegrationRunners.setSettingsPath(attentionRig, rigPath)
		}, nil},
		{"no integration runner keeps the post-land item", func(t *testing.T, f *attentionFixture) {
			postLandRunnerOver(f, postLandIntegrationAttnTestStore(t, landworker.MainState{PostLandPending: []landworker.PendingPostLand{{Land: landworker.PostLand{Commit: "eeee11112222"}, Context: "ci", Since: now.Add(-time.Hour)}}}), 30*time.Minute)
		}, []postLandIntegrationAttnTestWant{{"post-land-unknown:" + attentionRig + ":eeee11112222", "post-land verdict unknown", ""}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, now)
			tt.wire(t, f)
			items, err := f.src.collectPostLandUnknown(context.Background())
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			if len(items) != len(tt.want) {
				t.Fatalf("items = %+v, want %d", items, len(tt.want))
			}
			for i, w := range tt.want {
				it := items[i]
				if it.Key != w.key || it.Kind != attention.KindPostLandUnknown || it.Severity != attention.SeverityLow || it.Rig != attentionRig || !strings.HasPrefix(it.Summary, w.prefix) || !strings.Contains(it.Summary, w.contains) {
					t.Errorf("item = %+v, want key %q, kind %v, severity %v, rig %q, summary starting %q naming %q", it, w.key, attention.KindPostLandUnknown, attention.SeverityLow, attentionRig, w.prefix, w.contains)
				}
			}
		})
	}
}

// postLandScheduleAttnTestWant is one scheduled-run item: its key, and the summary text it must contain.
type postLandScheduleAttnTestWant struct{ key, contains string }

// TestPostLandScheduleAttentionItems: the scheduled-run watcher's snapshot gives one item for a red, canceled, unreadable or unfiled run state; a successful run, a watcher that has not polled and no watcher give none.
func TestPostLandScheduleAttentionItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	const url = "https://forgejo.test/gt/gastown/actions/runs/7"
	red := scheduleRun(7, forgejo.RunStatusFailure, "schedule")
	poll := func(api *scheduleTestAPI) func(*testing.T, *postLandSchedule, *scheduleBeads, *time.Time) {
		return func(_ *testing.T, j *postLandSchedule, _ *scheduleBeads, _ *time.Time) {
			j.poll(context.Background(), api)
		}
	}
	tests := []struct {
		name      string
		noWatcher bool
		poll      func(t *testing.T, j *postLandSchedule, bd *scheduleBeads, clock *time.Time)
		want      []postLandScheduleAttnTestWant
	}{
		{name: "failed run", poll: poll(&scheduleTestAPI{runs: []forgejo.ActionRun{red}, log: scheduleRedLog}), want: []postLandScheduleAttnTestWant{{"post-land-integration-schedule-red:" + attentionRig + ":7", "scheduled run " + url + " of gastown failed at c0ffee"}}},
		{name: "canceled run", poll: poll(&scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(7, forgejo.RunStatusCancelled, "schedule")}}), want: []postLandScheduleAttnTestWant{{"post-land-integration-schedule-canceled:" + attentionRig + ":7", "scheduled run " + url + " of gastown was canceled at c0ffee"}}},
		{name: "successful run", poll: poll(&scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(7, forgejo.RunStatusSuccess, "schedule")}})},
		{name: "not yet polled"},
		{name: "no watcher", noWatcher: true, poll: poll(&scheduleTestAPI{runs: []forgejo.ActionRun{red}, log: scheduleRedLog})},
		{name: "read error", poll: poll(&scheduleTestAPI{listErr: errors.New("forgejo unreachable")}), want: []postLandScheduleAttnTestWant{{"post-land-integration-schedule-unreadable:" + attentionRig, "forgejo unreachable"}}},
		{name: "corrupt state file", poll: func(t *testing.T, j *postLandSchedule, _ *scheduleBeads, _ *time.Time) {
			if err := os.WriteFile(j.path, []byte("{not json"), 0o644); err != nil {
				t.Fatalf("corrupting the state file: %v", err)
			}
			j.poll(context.Background(), &scheduleTestAPI{})
		}, want: []postLandScheduleAttnTestWant{{"post-land-integration-schedule-unreadable:" + attentionRig, "reading the state: parsing"}}},
		{name: "file error over a successful run", poll: func(_ *testing.T, j *postLandSchedule, bd *scheduleBeads, clock *time.Time) {
			j.poll(context.Background(), &scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(6, forgejo.RunStatusSuccess, "schedule")}})
			*clock = clock.Add(postLandScheduleInterval)
			bd.failCreate = -1
			j.poll(context.Background(), &scheduleTestAPI{runs: []forgejo.ActionRun{red}, log: scheduleRedLog})
		}, want: []postLandScheduleAttnTestWant{{"post-land-integration-schedule-unfiled:" + attentionRig, "run 7 (" + url + ")"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, now)
			postLandIntegrationAttnTestRunner(f, postLandIntegrationAttnTestStore(t, landworker.MainState{}))
			clock := now
			bd := &scheduleBeads{Fake: beadsfake.New()}
			j := scheduleTestJudge(t, bd, &clock)
			if !tt.noWatcher {
				f.d.postLandIntegrationRunners.setSchedule(attentionRig, j)
			}
			if tt.poll != nil {
				tt.poll(t, j, bd, &clock)
			}
			items, err := f.src.collectPostLandUnknown(context.Background())
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			if len(items) != len(tt.want) {
				t.Fatalf("items = %+v, want %d", items, len(tt.want))
			}
			for i, w := range tt.want {
				if it := items[i]; it.Key != w.key || it.Kind != attention.KindPostLandUnknown || it.Severity != attention.SeverityLow || it.Rig != attentionRig || !strings.Contains(it.Summary, w.contains) {
					t.Errorf("item = %+v, want key %q, kind %v, severity %v, rig %q, summary naming %q", it, w.key, attention.KindPostLandUnknown, attention.SeverityLow, attentionRig, w.contains)
				}
			}
		})
	}
}
