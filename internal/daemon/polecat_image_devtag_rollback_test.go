package daemon

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/update"
)

// devTagRolledBack is the state of a run whose install failed its check and was
// rolled back, having set out to install target.
func devTagRolledBack(target string) update.State {
	return update.State{RunID: "run-rolled-back", Target: update.Target{SHA: target}, Outcome: update.OutcomeFailed, Rollback: &update.RollbackRecord{Check: "pair check"}}
}

// TestPolecatImageDevTagRolledBackTarget: a dev tag at a descendant of the running
// commit moves back only when it is the target of a rolled-back run. Every other
// state leaves it alone with no PUT, and the step logs why.
func TestPolecatImageDevTagRolledBackTarget(t *testing.T) {
	t.Parallel()
	other := update.Target{SHA: devTagOtherCommit}
	rows := []struct {
		name     string
		state    update.State
		corrupt  bool // the state file does not parse
		wantMove bool
		wantLog  string
	}{
		{name: "rolled-back target is the dev label", state: devTagRolledBack(devTagOtherCommit), wantMove: true, wantLog: "the target of rolled-back update run"},
		{name: "running run with a rollback", state: update.State{Target: other, Outcome: update.OutcomeRunning, Rollback: &update.RollbackRecord{Check: "pair check"}}},
		{name: "finished run with no rollback", state: update.State{Target: other, Outcome: update.OutcomeOK}},
		{name: "rolled-back target not the dev label", state: devTagRolledBack(devTagOldCommit)},
		{name: "state that does not parse", corrupt: true, wantLog: "the update state cannot be read"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := newDevTagRegistry()
			reg.addImage("dev", devTagOtherCommit)
			reg.addImage(devTagRevision, devTagRunningCommit)
			before, want := reg.tagBytes("dev"), reg.tagBytes(devTagRevision)
			d, _, logs := devTagDaemon(t, reg)
			d.polecatDevTagSeams.ancestor = func(ancestor, desc string) (bool, error) {
				return ancestor == devTagRunningCommit && desc == devTagOtherCommit, nil
			}
			store := &update.Store{Dir: update.Dir(d.config.TownRoot)}
			if err := store.Write(tc.state); err != nil {
				t.Fatalf("write update state: %v", err)
			}
			if tc.corrupt {
				if err := os.WriteFile(store.Path(), []byte("{not json"), 0o600); err != nil {
					t.Fatalf("corrupt update state: %v", err)
				}
			}

			d.publishPolecatDevTag()

			_, puts := reg.requests()
			if !tc.wantMove {
				want = before
			}
			if got := reg.tagBytes("dev"); !bytes.Equal(got, want) {
				t.Fatalf("dev tag moved = %v, want %v; PUTs = %v", !bytes.Equal(got, before), tc.wantMove, puts)
			}
			if moved := len(puts) == 1; moved != tc.wantMove {
				t.Fatalf("PUTs = %v, want a move = %v", puts, tc.wantMove)
			}
			logged := logs.String()
			if !strings.Contains(logged, tc.wantLog) || (!tc.wantMove && !strings.Contains(logged, "left alone")) {
				t.Fatalf("log = %q, want the line %q and, unless dev moves, the descendant left alone", logged, tc.wantLog)
			}
		})
	}
}

// devTagRepublish is a daemon whose dev tag sits at a descendant of the running
// commit, as a rolled-back run leaves it. The channel gets a value per PUT.
func devTagRepublish(t *testing.T) (*Daemon, *devTagRegistry, <-chan struct{}) {
	t.Helper()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOtherCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	d, _, _ := devTagDaemon(t, reg)
	d.polecatDevTagSeams.ancestor = func(a, desc string) (bool, error) {
		return a == devTagRunningCommit && desc == devTagOtherCommit, nil
	}
	put := make(chan struct{}, 4)
	d.polecatDevTagSeams.http = &http.Client{Transport: devTagTransport(func(w http.ResponseWriter, r *http.Request) {
		reg.serve(w, r)
		if r.Method == http.MethodPut {
			put <- struct{}{}
		}
	})}
	return d, reg, put
}

// awaitDevTagPut waits, bounded, for a PUT of dev.
func awaitDevTagPut(t *testing.T, put <-chan struct{}) {
	t.Helper()
	bounded, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	select {
	case <-put:
	case <-bounded.Done():
		t.Fatal("the dev tag step never PUT dev")
	}
}

// TestPolecatImageDevTagRepublishAfterRollback: no state starts nothing; a
// rolled-back run starts the step once, and dev moves back.
func TestPolecatImageDevTagRepublishAfterRollback(t *testing.T) {
	t.Parallel()
	d, reg, put := devTagRepublish(t)
	if d.republishDevTagAfterRollback() {
		t.Fatal("republish with no update state = true, want false")
	}
	if err := (&update.Store{Dir: update.Dir(d.config.TownRoot)}).Write(devTagRolledBack(devTagOtherCommit)); err != nil {
		t.Fatalf("write update state: %v", err)
	}
	if !d.republishDevTagAfterRollback() {
		t.Fatal("republish for a rolled-back run = false, want true")
	}
	awaitDevTagPut(t, put)
	if !bytes.Equal(reg.tagBytes("dev"), reg.tagBytes(devTagRevision)) {
		t.Fatal("dev tag was not moved to the running commit's tag")
	}
	if d.republishDevTagAfterRollback() {
		t.Fatal("second republish for the same run = true, want false")
	}
	if _, puts := reg.requests(); len(puts) != 1 {
		t.Fatalf("PUTs = %v, want one for the run", puts)
	}
}

// TestPolecatImageDevTagHeartbeatRepublishes: the update-alerts heartbeat step
// moves dev back after a rolled-back run.
func TestPolecatImageDevTagHeartbeatRepublishes(t *testing.T) {
	t.Parallel()
	d, reg, put := devTagRepublish(t)
	if err := (&update.Store{Dir: update.Dir(d.config.TownRoot)}).Write(devTagRolledBack(devTagOtherCommit)); err != nil {
		t.Fatalf("write update state: %v", err)
	}
	for _, step := range heartbeatSteps {
		if step.name == "update-alerts" {
			step.run(d)
		}
	}
	awaitDevTagPut(t, put)
	if !bytes.Equal(reg.tagBytes("dev"), reg.tagBytes(devTagRevision)) {
		t.Fatal("dev tag was not moved to the running commit's tag")
	}
}
