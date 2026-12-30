package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/steveyegge/gastown/tracker/api"
)

// The ev column is the JSON of [old, new], so null is nil.
func TestPlanNotes(t *testing.T) {
	t.Parallel() // unit tier: pure
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name, cur, notes, comment, ev string
		patch                         api.UpdatePatch
		wantErr                       error
		changed                       bool
	}{
		{"nil leaves notes alone", "old", "", "", "", api.UpdatePatch{}, nil, false},
		{"equal is no change", "same", "", "", "", api.UpdatePatch{Notes: str("same")}, nil, false},
		{"empty over empty is no change", "", "", "", "", api.UpdatePatch{Notes: str("")}, nil, false},
		{"notes replaces the whole field", "old\nlines", "new", "notes_replaced", `["old\nlines","new"]`, api.UpdatePatch{Notes: str("new")}, nil, true},
		{"pointer to empty clears", "old", "", "notes_replaced", `["old",""]`, api.UpdatePatch{Notes: str("")}, nil, true},
		{"append_notes carries the line", "old", "old\nline", "notes", `[null,"line"]`, api.UpdatePatch{AppendNotes: "line"}, nil, true},
		{"append_notes on empty", "", "line", "notes", `[null,"line"]`, api.UpdatePatch{AppendNotes: "line"}, nil, true},
		{"both notes fields are invalid", "old", "", "", "", api.UpdatePatch{Notes: str("new"), AppendNotes: "line"}, api.ErrInvalid, false},
	} {
		got, err := planNotes(tc.cur, tc.patch)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: error = %v, want %v", tc.name, err, tc.wantErr)
			continue
		}
		if got.changed != tc.changed || got.notes != tc.notes || (tc.changed && got.comment != tc.comment) {
			t.Errorf("%s: planNotes = %+v, want changed=%v notes=%q comment=%q", tc.name, got, tc.changed, tc.notes, tc.comment)
		}
		if tc.ev == "" {
			if got.old != nil || got.new != nil || got.comment != "" {
				t.Errorf("%s: planNotes emitted %+v, want no event", tc.name, got)
			}
			continue
		}
		b, err := json.Marshal([]*string{got.old, got.new})
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tc.ev {
			t.Errorf("%s: event values = %s, want %s", tc.name, b, tc.ev)
		}
	}
}

func TestValidatePatchRefusesBothNotesFields(t *testing.T) {
	t.Parallel() // unit tier: pure
	notes := "new"
	if err := validatePatch(api.UpdatePatch{Notes: &notes, AppendNotes: "line"}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("validatePatch with both notes fields = %v, want api.ErrInvalid", err)
	}
}

// notesTx serves the row lockIssue reads with notes as the current notes, and
// counts the statements updateInTx runs.
type notesTx struct {
	pgx.Tx
	notes  string
	writes int
}

func (n *notesTx) QueryRow(context.Context, string, ...any) pgx.Row { return n }
func (n *notesTx) Scan(dest ...any) error {
	*dest[0].(*string), *dest[1].(*string), *dest[2].(*string), *dest[3].(*string) = "title", "", "", n.notes
	*dest[4].(*string), *dest[5].(*string) = "open", ""
	*dest[6].(*int), *dest[7].(*bool) = 0, false
	*dest[10].(*[]byte) = []byte("{}")
	*dest[11].(*int64) = 1
	return nil
}
func (n *notesTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	n.writes++
	return pgconn.CommandTag{}, nil
}

// TestUpdateInTxNotes drives the notes write through updateInTx: a changed
// value writes the issue and its event, an equal one writes nothing, and both
// notes fields together are refused before any statement.
func TestUpdateInTxNotes(t *testing.T) {
	t.Parallel() // unit tier: no database
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name    string
		cur     string
		patch   api.UpdatePatch
		wantErr error
		wrote   bool
	}{
		{"notes replaces", "old", api.UpdatePatch{Notes: str("new")}, nil, true},
		{"a pointer to empty clears", "old", api.UpdatePatch{Notes: str("")}, nil, true},
		{"an equal value writes nothing", "same", api.UpdatePatch{Notes: str("same")}, nil, false},
		{"both notes fields are refused before writing", "old", api.UpdatePatch{Notes: str("new"), AppendNotes: "line"}, api.ErrInvalid, false},
	} {
		tx := &notesTx{notes: tc.cur}
		err := updateInTx(context.Background(), tx, "gt-a", tc.patch, api.Guard{})
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: updateInTx = %v, want %v", tc.name, err, tc.wantErr)
			continue
		}
		if wrote := tx.writes > 0; wrote != tc.wrote {
			t.Errorf("%s: writes = %d, want wrote=%v", tc.name, tx.writes, tc.wrote)
		}
	}
}
