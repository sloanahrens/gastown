package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// attentionTimingEpoch is where every case's fake clock starts, so a case's
// durations do not depend on when it runs.
var attentionTimingEpoch = time.Date(2026, 11, 27, 14, 45, 0, 0, time.UTC)

// TestAttentionTimingNamesTheSlowest runs the wrapped collectors a case names,
// then renders the summary. A kind absent from runs is a collector the tick
// never started.
func TestAttentionTimingNamesTheSlowest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		kinds []attention.Kind
		runs  map[attention.Kind]time.Duration
		want  string
	}{
		{
			name:  "three slowest of five, longest first",
			kinds: []attention.Kind{"a", "b", "c", "d", "e"},
			runs:  map[attention.Kind]time.Duration{"a": 4 * time.Second, "b": time.Second, "c": 9 * time.Second, "d": 3 * time.Second, "e": 6 * time.Second},
			want:  "c 9s, e 6s, a 4s",
		},
		{
			name:  "a collector that never ran is not named",
			kinds: []attention.Kind{"a", "b", "c"},
			runs:  map[attention.Kind]time.Duration{"a": time.Second, "c": 2 * time.Second},
			want:  "c 2s, a 1s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := clockwork.NewFakeClockAt(attentionTimingEpoch)
			collectors := make([]attentionCollector, len(tt.kinds))
			for i, kind := range tt.kinds {
				took := tt.runs[kind]
				collectors[i] = attentionCollector{
					kind: kind,
					collect: func(context.Context) ([]attention.Item, error) {
						clk.Advance(took)
						return nil, nil
					},
				}
			}
			wrapped, summary := timeAttentionCollectors(collectors, clk)
			for i, kind := range tt.kinds {
				if _, ran := tt.runs[kind]; !ran {
					continue
				}
				if _, err := wrapped[i].collect(context.Background()); err != nil {
					t.Fatalf("collector %s: %v", kind, err)
				}
			}
			if got := summary(); got != tt.want {
				t.Errorf("summary = %q, want %q", got, tt.want)
			}
		})
	}

	// The wrap keeps each collector's kind and owns and returns its items and
	// error unchanged.
	t.Run("items, error, kind and owns pass through", func(t *testing.T) {
		t.Parallel()
		clk := clockwork.NewFakeClockAt(attentionTimingEpoch)
		wantItems := []attention.Item{{Key: "red-main:gastown", Kind: attention.KindRedMain}}
		wantErr := errors.New("bd read failed")
		owns := func(it attention.Item) bool { return it.Key == "red-main:gastown" }
		collectors := []attentionCollector{
			{kind: attention.KindRedMain, collect: func(context.Context) ([]attention.Item, error) { return wantItems, nil }, owns: owns},
			{kind: attention.KindEscalation, collect: func(context.Context) ([]attention.Item, error) { return nil, wantErr }, owns: owns},
		}

		wrapped, _ := timeAttentionCollectors(collectors, clk)

		if wrapped[0].kind != attention.KindRedMain || wrapped[1].kind != attention.KindEscalation {
			t.Errorf("kinds = %q, %q; want %q, %q", wrapped[0].kind, wrapped[1].kind, attention.KindRedMain, attention.KindEscalation)
		}
		for i := range wrapped {
			if wrapped[i].owns == nil || !wrapped[i].owns(attention.Item{Key: "red-main:gastown"}) || wrapped[i].owns(attention.Item{Key: "other"}) {
				t.Errorf("collector %d: owns did not pass through", i)
			}
		}
		items, err := wrapped[0].collect(context.Background())
		if err != nil || !reflect.DeepEqual(items, wantItems) {
			t.Errorf("red-main = %+v, %v; want %+v, nil", items, err, wantItems)
		}
		items, err = wrapped[1].collect(context.Background())
		if !errors.Is(err, wantErr) || items != nil {
			t.Errorf("escalation = %+v, %v; want nil, %v", items, err, wantErr)
		}
	})
}

// TestAttentionTimingAuditLine renders the line that reports how long the
// tick's resolved-FAIL risk audit took: a tick past its budget names the
// duration, a tick inside it renders nothing (gt-g8yqiq).
func TestAttentionTimingAuditLine(t *testing.T) {
	t.Parallel()
	done, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name   string
		ctxErr error
		took   time.Duration
		want   string
	}{
		{"a done context renders the duration", done.Err(), 3 * time.Second, "attention: risk audit took 3s"},
		{"a deadline renders a sub-second duration", context.DeadlineExceeded, 1500 * time.Millisecond, "attention: risk audit took 1.5s"},
		{"a live context renders nothing", nil, time.Second, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := attentionAuditLine(tt.ctxErr, tt.took); got != tt.want {
				t.Errorf("attentionAuditLine(%v, %v) = %q, want %q", tt.ctxErr, tt.took, got, tt.want)
			}
		})
	}
}

// TestAttentionTimingTickLogsTheSlowest drives one tick on the fixture under a
// budget context: the red-main, escalation and rejected-twice sources advance
// its fake clock by 4s, 9s and 2s, and the past-budget row cancels the tick
// from the rejected-twice run, since a real deadline that expires would need a
// sleep. A tick whose context is done afterwards names the three slowest runs;
// a tick inside its budget logs no such line (gt-y5g5rt).
func TestAttentionTimingTickLogsTheSlowest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pastBudget bool
		want       string // the one slowest line, or "" for none
	}{
		{
			name:       "a tick past its deadline names the three slowest",
			pastBudget: true,
			want:       "attention: slowest collectors: escalation 9s, red-main 4s, rejected-twice 2s",
		},
		{
			name: "a tick inside its budget logs nothing",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, attentionTimingEpoch)
			clk := f.d.clk().(*clockwork.FakeClock)
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) {
				clk.Advance(4 * time.Second)
				return nil, nil
			}
			f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
				clk.Advance(9 * time.Second)
				return nil, nil
			}
			f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
				clk.Advance(2 * time.Second)
				if tt.pastBudget {
					cancel()
				}
				return nil, nil
			}

			f.d.attentionTick(ctx, f.src, attention.State{}, attention.Acks{}, attentionTimingEpoch)

			var got []string
			for _, line := range strings.Split(f.logs.String(), "\n") {
				if strings.HasPrefix(line, "attention: slowest collectors:") {
					got = append(got, line)
				}
			}
			if tt.want == "" {
				if len(got) != 0 {
					t.Errorf("slowest lines = %q, want none on a tick inside its budget", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tt.want {
				t.Errorf("slowest lines = %q, want one line %q", got, tt.want)
			}
		})
	}
}

// TestAttentionTimingReportsTheAudit drives one writeAttentionWith tick whose
// resolved-FAIL audit advances the fake clock by 3s. A tick whose context is
// done by the time its collectors return logs how long the audit took, whether
// the audit wrote its lines or failed; a tick inside its budget logs none
// (gt-254it3).
func TestAttentionTimingReportsTheAudit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pastBudget bool
		auditFails bool
	}{
		{name: "a tick past its deadline logs the audit's duration", pastBudget: true},
		{name: "a tick past its deadline logs the duration of an audit that failed", pastBudget: true, auditFails: true},
		{name: "a tick inside its budget logs nothing"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, attentionTimingEpoch)
			clk := f.d.clk().(*clockwork.FakeClock)
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			f.d.ctx = ctx
			// The audit only runs with both of its accesses wired. Its one
			// landing read advances the clock, so its measured duration is the
			// fake 3s and not however long the tick really took.
			f.src.findingIssue = func(context.Context, string) (*beads.Issue, error) { return nil, nil }
			f.src.riskAppend = func(context.Context, string, string, string) error { return nil }
			f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
				clk.Advance(3 * time.Second)
				if tt.auditFails {
					return nil, errors.New("bd list failed")
				}
				return nil, nil
			}
			// The last collector ends the tick's context, since a real deadline
			// that expires would need a sleep.
			f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
				if tt.pastBudget {
					cancel()
				}
				return nil, nil
			}

			f.d.writeAttentionWith(time.Hour, func(time.Time) *attentionSources { return f.src })

			var got []string
			for _, line := range strings.Split(f.logs.String(), "\n") {
				if strings.HasPrefix(line, "attention: risk audit took") {
					got = append(got, line)
				}
			}
			if !tt.pastBudget {
				if len(got) != 0 {
					t.Errorf("audit lines = %q, want none on a tick inside its budget", got)
				}
				return
			}
			want := "attention: risk audit took 3s"
			if len(got) != 1 || got[0] != want {
				t.Errorf("audit lines = %q, want one line %q", got, want)
			}
		})
	}
}
