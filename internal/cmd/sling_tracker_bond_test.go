package cmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/beadsql"
)

// sqlCountingStore is a slingStore that answers SQL and counts the statements
// it is asked, so a test can tell a bond check that ran bd sql from one that
// did not.
type sqlCountingStore struct {
	slingFake
	sqlCalls int
}

func (s *sqlCountingStore) SQLCSV(query beadsql.Query) ([][]string, error) {
	s.sqlCalls++
	return s.slingFake.SQLCSV(query)
}

// TestSlingTrackerBond: a bond check on a tracker rig runs no bd sql and finds
// no molecule, since a tracker sling pours none (gt-hu77qt). A Dolt rig reads
// its bonds as before. A backend that is neither fails the check, naming it,
// before any read.
func TestSlingTrackerBond(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		route    string
		wantMols []string
		wantSQL  int
		wantErr  string
	}{
		{
			name:  "a tracker rig runs no bd sql and reads no molecule",
			route: `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}`,
		},
		{
			name:     "a Dolt rig reads its bonds as before",
			route:    `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"dolt"}`,
			wantMols: []string{"gt-wisp-loose", "gt-wisp-ext"},
			wantSQL:  1,
		},
		{
			name:    "an unknown backend fails the check naming it",
			route:   `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"sqlite"}`,
			wantErr: `"sqlite"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := formulaTown(t, tt.route)
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"},
				beads.Issue{ID: "gt-wisp-loose", Title: "loose", Status: "open", Type: "molecule", Ephemeral: true},
				beads.Issue{ID: "gt-wisp-ext", Title: "ext", Status: "open", Type: "molecule", Ephemeral: true})
			if err := db.AddTypedDependency("gt-wisp-loose", "gt-work", "blocks"); err != nil {
				t.Fatalf("AddTypedDependency: %v", err)
			}
			externalBondRows(db, "gt-wisp-ext")
			store := &sqlCountingStore{slingFake: slingFake{db}}
			stores := slingStores{pinned: func(string) slingStore { return store }}

			got, err := stores.moleculeDeps("gt-work", townRoot)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("moleculeDeps error = %v, want one naming %s", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("moleculeDeps: %v", err)
			}
			if !slices.Equal(got, tt.wantMols) {
				t.Errorf("moleculeDeps() = %v, want %v", got, tt.wantMols)
			}
			if store.sqlCalls != tt.wantSQL {
				t.Errorf("bond check ran %d bd sql statements, want %d", store.sqlCalls, tt.wantSQL)
			}
		})
	}
}
