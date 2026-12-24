package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/estop"
	"github.com/steveyegge/gastown/internal/jev"
)

// batteryAsker answers every question asked, so a pass logs its line without
// Jev.
type batteryAsker struct{}

func (batteryAsker) Ask(_ context.Context, _ any, qs map[string]jev.Question) (*jev.Answers, error) {
	out := &jev.Answers{
		Model:  "jev-1.13.0",
		Choice: map[string]jev.ChoiceAnswer{},
		Noul:   map[string]float64{},
		Score:  map[string]jev.ScoreAnswer{},
	}
	for id, q := range qs {
		switch q.Type {
		case "choice":
			out.Choice[id] = jev.ChoiceAnswer{Choice: "none", Confidence: 0.9}
		case "noul":
			out.Noul[id] = 0.5
		case "score":
			out.Score[id] = jev.ScoreAnswer{Score: 1, Confidence: 0.5}
		}
	}
	return out, nil
}

// estoppingAsker answers every question and raises the town E-stop during its
// first call, standing in for an operator hitting the switch while a pass is
// billing findings.
type estoppingAsker struct {
	t     *testing.T
	town  string
	calls int
}

func (a *estoppingAsker) Ask(ctx context.Context, state any, qs map[string]jev.Question) (*jev.Answers, error) {
	a.calls++
	if a.calls == 1 {
		if err := estop.Activate(a.town, estop.TriggerManual, "test E-stop mid-pass"); err != nil {
			a.t.Fatalf("raise the E-stop: %v", err)
		}
	}
	return (batteryAsker{}).Ask(ctx, state, qs)
}

// gateCountingAsker counts the calls that reach it.
type gateCountingAsker struct{ calls int }

func (a *gateCountingAsker) Ask(context.Context, any, map[string]jev.Question) (*jev.Answers, error) {
	a.calls++
	return &jev.Answers{}, nil
}

// Once the gate has seen the E-stop it refuses every later call, so a Run that
// ignores the cancelled context cannot bill again if the E-stop lifts mid-pass.
func TestEstopGateStaysStoppedWhenTheEstopLifts(t *testing.T) {
	t.Parallel()
	inner := &gateCountingAsker{}
	up := false
	cancelled := 0
	gate := &estopGatedAsker{
		inner:  inner,
		cancel: func() { cancelled++ },
		active: func() bool { return up },
	}

	if _, err := gate.Ask(context.Background(), nil, nil); err != nil {
		t.Fatalf("Ask with no E-stop: %v", err)
	}
	up = true
	if _, err := gate.Ask(context.Background(), nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Ask under the E-stop = %v, want context.Canceled", err)
	}
	up = false
	if _, err := gate.Ask(context.Background(), nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Ask after the E-stop lifted = %v, want context.Canceled", err)
	}
	if !gate.stopped {
		t.Error("gate.stopped = false after the E-stop")
	}
	if inner.calls != 1 || cancelled != 1 {
		t.Errorf("inner calls = %d, cancels = %d, want 1 and 1", inner.calls, cancelled)
	}
}
