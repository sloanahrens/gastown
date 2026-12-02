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
// the town database reconcile deletes from. When townRow is set the town
// database holds garnet's finished legacy row; the live seat's row lives in
// the rig database, which reconcile must never open.
type reconcileTown struct {
	townRoot string
	town     *reconcileDB
}

type reconcileDB struct {
	rows    map[string]bool
	deleted []string
}

// DeleteLegacyAgentBead answers as the store-pinned production delete does:
// an ID this database does not hold is refused, never rerouted to the rig
// database (gt-1361).
func (d *reconcileDB) DeleteLegacyAgentBead(id string) error {
	if !d.rows[id] {
		return errors.New("refusing to delete " + id + ": not present in this database")
	}
	delete(d.rows, id)
	d.deleted = append(d.deleted, id)
	return nil
}

func setupReconcileTown(t *testing.T, townRow bool) *reconcileTown {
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
	w := &reconcileTown{townRoot: townRoot, town: &reconcileDB{rows: map[string]bool{}}}
	if townRow {
		w.town.rows[garnetID] = true
	}
	return w
}

// stores answers every store opening with the town database: reconcile opens
// only that one, leaving the rig row to the pinned delete's refusal.
func (w *reconcileTown) stores() reconcileStores {
	return reconcileStores{local: func(string) reconcileStore { return w.town }}
}

func TestAgentBeadRetireDeleteOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		id          string
		townRow     bool
		apply       bool
		deleteOnly  bool
		wantErr     string
		wantDeleted []string
		wantOut     string
	}{
		{
			name: "a finished record is deleted", id: garnetID, townRow: true, apply: true, deleteOnly: true,
			wantDeleted: []string{garnetID}, wantOut: "deleted " + garnetID,
		},
		{
			// No legacy town row means the seat's row lives in the rig
			// database, where a seat that holds work keeps it.
			name: "a seat that holds work is refused", id: garnetID, apply: true, deleteOnly: true,
			wantErr: "not present in this database",
		},
		{
			// A town-routed ID's row is canonical in the town database: it is
			// a live record, not a legacy copy.
			name: "a town-routed record is refused", id: "hq-deacon", townRow: true, apply: true, deleteOnly: true,
			wantErr: "routes to the town database",
		},
		{
			name: "a dry run deletes nothing", id: garnetID, townRow: true, deleteOnly: true,
			wantOut: "would delete " + garnetID,
		},
		{
			name: "the merge path is gone", id: garnetID, townRow: true, apply: true,
			wantErr: "--delete-only",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := setupReconcileTown(t, tt.townRow)
			var out bytes.Buffer
			err := runReconcile(&out, w.stores(), w.townRoot, tt.id, tt.apply, tt.deleteOnly)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("runReconcile error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("runReconcile: %v", err)
			}
			if got, want := strings.Join(w.town.deleted, ","), strings.Join(tt.wantDeleted, ","); got != want {
				t.Errorf("deleted = %q, want %q", got, want)
			}
			if tt.wantOut != "" && !strings.Contains(out.String(), tt.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tt.wantOut, out.String())
			}
		})
	}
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
