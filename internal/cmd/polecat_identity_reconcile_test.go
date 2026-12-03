package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

const garnetID = "gt-gastown-polecat-garnet"

// reconcileTown is a town with a "gastown" rig routed via routes.jsonl, and
// the town database reconcile reads and deletes from (never the rig one).
type reconcileTown struct {
	townRoot string
	town     *reconcileDB
}

type reconcileDB struct {
	rows    map[string]*beads.AgentFields
	readErr error
	deleted []string
}

// GetAgentBeadInStoreOnly returns the row this database physically holds and
// nil for an ID it does not, never routing to the rig database (gt-1361).
func (d *reconcileDB) GetAgentBeadInStoreOnly(id string) (*beads.Issue, *beads.AgentFields, error) {
	if d.readErr != nil {
		return nil, nil, d.readErr
	}
	fields, ok := d.rows[id]
	if !ok {
		return nil, nil, nil
	}
	return &beads.Issue{ID: id}, fields, nil
}

// DeleteLegacyAgentBead refuses an absent ID, never rerouting (gt-1361).
func (d *reconcileDB) DeleteLegacyAgentBead(id string) error {
	if _, ok := d.rows[id]; !ok {
		return errors.New("refusing to delete " + id + ": not present in this database")
	}
	delete(d.rows, id)
	d.deleted = append(d.deleted, id)
	return nil
}

func setupReconcileTown(t *testing.T, rows map[string]*beads.AgentFields) *reconcileTown {
	t.Helper()
	townRoot := t.TempDir()
	beadsDir := beads.GetTownBeadsPath(townRoot)
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("mkdir %s: %v", beadsDir, err)
	}
	route := `{"prefix":"gt-","path":"gastown/mayor/rig"}` + "\n"
	if err := os.WriteFile(filepath.Join(beadsDir, beads.RoutesFileName), []byte(route), 0644); err != nil {
		t.Fatalf("write routes: %v", err)
	}
	return &reconcileTown{townRoot: townRoot, town: &reconcileDB{rows: rows}}
}

func (w *reconcileTown) stores() reconcileStores {
	return reconcileStores{local: func(string) reconcileStore { return w.town }}
}

// reconcileCase drives one runReconcile call against the town fake. Every
// error must name the ID; wantErr names the deciding field or phrase.
type reconcileCase struct {
	name        string
	id          string
	row         *beads.AgentFields
	readErr     error
	apply       bool
	deleteOnly  bool
	wantErr     string
	wantOut     string
	wantNoOut   string
	wantDeleted bool
}

func runReconcileCases(t *testing.T, cases []reconcileCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := map[string]*beads.AgentFields{}
			if tc.row != nil {
				rows[tc.id] = tc.row
			}
			w := setupReconcileTown(t, rows)
			w.town.readErr = tc.readErr
			var out bytes.Buffer
			err := runReconcile(&out, w.stores(), w.townRoot, tc.id, tc.apply, tc.deleteOnly)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), tc.id) {
					t.Fatalf("error = %v, want one naming %q and %q", err, tc.id, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("runReconcile: %v", err)
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tc.wantOut, out.String())
			}
			if tc.wantNoOut != "" && strings.Contains(out.String(), tc.wantNoOut) {
				t.Errorf("output must not contain %q:\n%s", tc.wantNoOut, out.String())
			}
			if got := len(w.town.deleted) == 1 && w.town.deleted[0] == tc.id; got != tc.wantDeleted {
				t.Errorf("deleted = %v, want deleted=%v", w.town.deleted, tc.wantDeleted)
			}
		})
	}
}

func TestAgentBeadRetireDeleteOnlyDeletesFinished(t *testing.T) {
	t.Parallel()
	row := func(state string) *beads.AgentFields { return &beads.AgentFields{AgentState: state} }
	runReconcileCases(t, []reconcileCase{
		{name: "agent_state done", id: garnetID, row: row("done"), apply: true, deleteOnly: true, wantOut: "deleted " + garnetID, wantDeleted: true},
		{name: "agent_state closed", id: garnetID, row: row("closed"), apply: true, deleteOnly: true, wantOut: "deleted " + garnetID, wantDeleted: true},
		{name: "agent_state stuck", id: garnetID, row: row("stuck"), apply: true, deleteOnly: true, wantOut: "deleted " + garnetID, wantDeleted: true},
		{name: "agent_state deferred", id: garnetID, row: row("deferred"), apply: true, deleteOnly: true, wantOut: "deleted " + garnetID, wantDeleted: true},
	})
}

func TestAgentBeadRetireDeleteOnlyRefusesWorkingSeat(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "hook_bead is set", id: garnetID, row: &beads.AgentFields{HookBead: "gt-work", AgentState: "done"}, apply: true, deleteOnly: true, wantErr: "hook_bead"},
		{name: "agent_state is working", id: garnetID, row: &beads.AgentFields{AgentState: "working"}, apply: true, deleteOnly: true, wantErr: "agent_state"},
	})
}

// An absent row is not a working seat: no row check runs, and the store's own
// not-present refusal stops the delete.
func TestAgentBeadRetireDeleteOnlyRefusesAbsentRow(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "an absent row is refused by the store", id: garnetID, apply: true, deleteOnly: true, wantErr: "not present in this database"},
	})
}

func TestAgentBeadRetireDeleteOnlyRefusesUnreadableRow(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "an unreadable row is refused", id: garnetID, apply: true, deleteOnly: true, readErr: errors.New("dolt connection refused"), wantErr: "reading legacy town row"},
	})
}

func TestAgentBeadRetireRefusesTownRoutedID(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "a town-routed record is refused", id: "hq-deacon", apply: true, deleteOnly: true, wantErr: "routes to the town database"},
	})
}

func TestAgentBeadRetireNoMerge(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "the merge path is gone", id: garnetID, row: &beads.AgentFields{AgentState: "done"}, apply: true, wantErr: "--delete-only"},
	})
}

func TestAgentBeadRetireDryRun(t *testing.T) {
	t.Parallel()
	runReconcileCases(t, []reconcileCase{
		{name: "a finished row would be deleted", id: garnetID, row: &beads.AgentFields{AgentState: "done"}, deleteOnly: true, wantOut: "would delete " + garnetID},
		{name: "a working row is refused", id: garnetID, row: &beads.AgentFields{AgentState: "working"}, deleteOnly: true, wantErr: "agent_state", wantNoOut: "would delete"},
		{name: "a held row is refused", id: garnetID, row: &beads.AgentFields{HookBead: "gt-work"}, deleteOnly: true, wantErr: "hook_bead", wantNoOut: "would delete"},
		{name: "an absent row is refused", id: garnetID, deleteOnly: true, wantErr: "not present", wantNoOut: "would delete"},
	})
}

// rigRowDB is the rig database a --rig-row run reads and deletes from. It
// records every delete call so a refusal can be shown to have deleted nothing.
type rigRowDB struct {
	issue   *beads.Issue
	fields  *beads.AgentFields
	readErr error
	delErr  error
	deleted []string
}

func (d *rigRowDB) GetAgentBeadInStoreOnly(string) (*beads.Issue, *beads.AgentFields, error) {
	return d.issue, d.fields, d.readErr
}

func (d *rigRowDB) DeleteLegacyAgentBead(id string) error {
	if d.delErr != nil {
		return d.delErr
	}
	d.deleted = append(d.deleted, id)
	return nil
}

// rigRowCase drives one runReconcileRigRow call against the rig fake. Every
// error must name the ID; wantErr names the deciding phrase.
type rigRowCase struct {
	name       string
	id         string
	status     beads.IssueStatus
	fields     *beads.AgentFields
	absent     bool
	readErr    error
	delErr     error
	apply      bool
	deleteOnly bool
	wantErr    string
	wantOut    string
	wantNoOut  string
	wantDelete bool
}

func runRigRowCases(t *testing.T, cases []rigRowCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var issue *beads.Issue
			if !tc.absent {
				issue = &beads.Issue{ID: tc.id, Status: string(tc.status)}
			}
			db := &rigRowDB{issue: issue, fields: tc.fields, readErr: tc.readErr, delErr: tc.delErr}
			reads := rigRowStores{pinned: func(string) rigRowStore { return db }}
			deletes := rigRowDeleteStores{pinned: func(string) rigRowDeleter { return db }}
			var out bytes.Buffer
			err := runReconcileRigRow(&out, reads, deletes, setupReconcileTown(t, nil).townRoot, tc.id, tc.apply, tc.deleteOnly)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), tc.id) {
					t.Fatalf("error = %v, want one naming %q and containing %q", err, tc.id, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("runReconcileRigRow: %v", err)
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tc.wantOut, out.String())
			}
			if tc.wantNoOut != "" && strings.Contains(out.String(), tc.wantNoOut) {
				t.Errorf("output must not contain %q:\n%s", tc.wantNoOut, out.String())
			}
			if got := len(db.deleted) == 1 && db.deleted[0] == tc.id; got != tc.wantDelete {
				t.Errorf("deleted = %v, want deleted=%v", db.deleted, tc.wantDelete)
			}
		})
	}
}

func TestAgentBeadRetireRigRowDeletesFinished(t *testing.T) {
	t.Parallel()
	done := &beads.AgentFields{AgentState: string(beads.AgentStateDone)}
	runRigRowCases(t, []rigRowCase{
		{name: "apply deletes a closed row", id: garnetID, status: beads.StatusClosed, fields: done, apply: true, deleteOnly: true, wantOut: "deleted " + garnetID + ": rig row removed", wantDelete: true},
		{name: "apply deletes an open done row", id: garnetID, status: beads.StatusOpen, fields: done, apply: true, deleteOnly: true, wantOut: "deleted " + garnetID, wantDelete: true},
		{name: "dry run only reports", id: garnetID, status: beads.StatusClosed, fields: done, deleteOnly: true, wantOut: "would delete " + garnetID, wantNoOut: "deleted " + garnetID},
	})
}

func TestAgentBeadRetireRigRowRefusesWorkingSeat(t *testing.T) {
	t.Parallel()
	runRigRowCases(t, []rigRowCase{
		{name: "an open working seat is refused", id: garnetID, status: beads.StatusOpen, fields: &beads.AgentFields{AgentState: string(beads.AgentStateWorking)}, apply: true, deleteOnly: true, wantErr: string(beads.AgentStateWorking)},
		{name: "a closed row still holding a hook is refused", id: garnetID, status: beads.StatusClosed, fields: &beads.AgentFields{AgentState: string(beads.AgentStateDone), HookBead: "gt-work"}, apply: true, deleteOnly: true, wantErr: "hook_bead"},
	})
}

func TestAgentBeadRetireRigRowKeepsTownRefusal(t *testing.T) {
	t.Parallel()
	// Without --rig-row the town path still refuses a town-routed id, as today.
	runReconcileCases(t, []reconcileCase{
		{name: "town path refuses a town-routed record", id: "hq-deacon", apply: true, deleteOnly: true, wantErr: "routes to the town database"},
	})
	runRigRowCases(t, []rigRowCase{
		{name: "rig path refuses a town-routed record", id: "hq-deacon", apply: true, deleteOnly: true, wantErr: "routes to the town database"},
		{name: "--rig-row without --delete-only is refused", id: garnetID, status: beads.StatusClosed, fields: &beads.AgentFields{AgentState: string(beads.AgentStateDone)}, apply: true, wantErr: "--delete-only"},
		{name: "--rig-row without an id is refused", id: "", apply: true, deleteOnly: true, wantErr: "an id is required"},
	})
}

func TestAgentBeadRetireRigRowRefusesBadRead(t *testing.T) {
	t.Parallel()
	runRigRowCases(t, []rigRowCase{
		{name: "an unreadable row is returned unchanged", id: garnetID, readErr: errors.New("dolt connection refused"), apply: true, deleteOnly: true, wantErr: "reading rig row"},
		{name: "an absent row is refused", id: garnetID, absent: true, apply: true, deleteOnly: true, wantErr: "not present in its rig database"},
	})
}

func TestAgentBeadRetireRigRowDeleteFailure(t *testing.T) {
	t.Parallel()
	runRigRowCases(t, []rigRowCase{
		{name: "a delete failure is returned", id: garnetID, status: beads.StatusClosed, fields: &beads.AgentFields{AgentState: string(beads.AgentStateDone)}, delErr: errors.New("dolt connection refused"), apply: true, deleteOnly: true, wantErr: "deleting rig row"},
	})
}

func TestResolveReconcileID(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	cases := []struct {
		name    string
		rawID   string
		arg     string
		want    string
		wantErr string
	}{
		{name: "polecat default", arg: "gastown/garnet", want: "gt-gastown-polecat-garnet"},
		{name: "crew", arg: "gastown/crew/operator", want: "gt-gastown-crew-operator"},
		{name: "raw id override", rawID: "gt-gastown-witness", want: "gt-gastown-witness"},
		{name: "id and arg mutually exclusive", rawID: "gt-gastown-witness", arg: "gastown/witness", wantErr: "mutually exclusive"},
		{name: "missing both", wantErr: "expected"},
		{name: "crew without name", arg: "gastown/crew/", wantErr: "expected <rig>/<name> or <rig>/crew/<name>"},
		{name: "too many segments", arg: "gastown/crew/operator/extra", wantErr: "expected <rig>/<name> or <rig>/crew/<name>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReconcileID(townRoot, tc.rawID, tc.arg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				// <rig>/refinery parses as a polecat named refinery; the
				// message must not offer it as a distinct form.
				if strings.Contains(err.Error(), "refinery") {
					t.Fatalf("error names the retired refinery role: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
