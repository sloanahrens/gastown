package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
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
