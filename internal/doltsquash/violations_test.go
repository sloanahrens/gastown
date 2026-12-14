package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	vConflictSQL = "SELECT COUNT(*) FROM dolt_conflicts"
	vListSQL     = "SELECT `table`, num_violations FROM dolt_constraint_violations"
	vStageSQL    = "CALL DOLT_ADD('-A')"
	vTail        = " WHERE violation_type <> 'foreign key'"
)

func vTable(t string) string { return quoteIdent("dolt_constraint_violations_" + t) }
func vOther(t string) string { return "SELECT COUNT(*) FROM " + vTable(t) + vTail }
func vDel(t string) string   { return "DELETE FROM " + vTable(t) }

var foreignKeyList = Rows{Columns: []string{"table", "num_violations"}, Data: [][]string{{"labels", "3"}, {"comments", "2"}}}
var foreignKeyOthers = map[string]string{"labels": "0", "comments": "0"}

func violationFake(conflict string, list Rows, others map[string]string) *FakeExec {
	f := NewFakeExec()
	f.Respond(vConflictSQL, single("n", conflict))
	f.Respond(vListSQL, list)
	for table, n := range others {
		f.Respond(vOther(table), single("n", n))
		f.Respond(vDel(table), Rows{})
	}
	f.Respond(vStageSQL, Rows{})
	return f
}

func TestClearForeignKeyViolationsDeletesForeignKeysStagesAndReturnsSum(t *testing.T) {
	t.Parallel()
	f := violationFake("0", foreignKeyList, foreignKeyOthers)
	want := []string{vConflictSQL, vListSQL, vOther("labels"), vDel("labels"), vOther("comments"), vDel("comments"), vStageSQL}
	got, err := (&designStep{ex: f}).clearForeignKeyViolations(context.Background())
	if statements := f.Statements(); err != nil || got != 5 || !slices.Equal(statements, want) {
		t.Fatalf("returned %d, %v, statements %q, want sum 5, nil error, and %q", got, err, statements, want)
	}
}

func TestClearForeignKeyViolationsRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, conflict, want, forbidden string
		list                            Rows
		others                          map[string]string
	}{
		{"a data conflict", "1", "dolt_conflicts holds 1 records", "labels", foreignKeyList, foreignKeyOthers},
		{"an empty violation list", "0", "listed no constraint violation", "labels", Rows{}, foreignKeyOthers},
		{"another violation type", "0", `table "comments" holds 1`, "comments", foreignKeyList, map[string]string{"labels": "0", "comments": "1"}},
		{"a short violation record", "0", "returned record 0 of 1 values", "", Rows{Columns: []string{"table"}, Data: [][]string{{"labels"}}}, nil},
		{"an empty table name", "0", "empty table name", "", Rows{Columns: []string{"table", "num_violations"}, Data: [][]string{{"", "1"}}}, nil},
		{"a malformed num_violations", "0", "want a non-negative count", "", Rows{Columns: []string{"table", "num_violations"}, Data: [][]string{{"labels", "three"}}}, nil},
		{"a negative num_violations", "0", "want a non-negative count", "", Rows{Columns: []string{"table", "num_violations"}, Data: [][]string{{"labels", "-1"}}}, nil},
		{"a malformed violation count", "0", "want a count", "", Rows{Columns: []string{"table", "num_violations"}, Data: [][]string{{"labels", "3"}}}, map[string]string{"labels": "many"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := violationFake(tc.conflict, tc.list, tc.others)
			got, err := (&designStep{ex: f}).clearForeignKeyViolations(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("returned %d and error %v, want one holding %q", got, err, tc.want)
			}
			if slices.Contains(f.Statements(), vStageSQL) || (tc.forbidden != "" && slices.Contains(f.Statements(), vDel(tc.forbidden))) {
				t.Errorf("refusal sent %q", f.Statements())
			}
		})
	}
}

// TestPickAbortsEachPickItStopsOn drives each way a pick stops after it starts,
// including a record it cannot read: the abort is the last statement the pick sends.
func TestPickAbortsEachPickItStopsOn(t *testing.T) {
	t.Parallel()
	c1, refused := hash(0x61), errors.New("continue refused")
	columns := []string{"hash", "data_conflicts", "schema_conflicts", "constraint_violations"}
	schema := Rows{Columns: columns, Data: [][]string{{"", "0", "1", "0"}}}
	short := Rows{Columns: columns[:3], Data: [][]string{{hash(0x70), "0", "0"}}}
	twoRecords := Rows{Columns: columns, Data: [][]string{{hash(0x70), "0", "0", "0"}, {hash(0x71), "0", "0", "0"}}}
	clearing := func(f *FakeExec) {
		f.Respond(pickStatement(c1), constraintOnlyRow("2"))
		respondClearForeignKeys(f)
	}
	tests := []struct {
		name  string
		setup func(*FakeExec)
	}{
		{"a data conflict", func(f *FakeExec) { f.Respond(pickStatement(c1), pickedWithConflicts()) }},
		{"a schema conflict", func(f *FakeExec) { f.Respond(pickStatement(c1), schema) }},
		{"a refused violation", func(f *FakeExec) {
			f.Respond(pickStatement(c1), constraintOnlyRow("2"))
			f.Respond(vConflictSQL, single("n", "1"))
		}},
		{"a still-conflicting continue", func(f *FakeExec) { clearing(f); f.Respond(pickContinueStatement, pickedWithConflicts()) }},
		{"a failed continue", func(f *FakeExec) { clearing(f); f.RespondErr(pickContinueStatement, refused) }},
		{"a pick with no record", func(f *FakeExec) { f.Respond(pickStatement(c1), Rows{Columns: columns}) }},
		{"a pick with two records", func(f *FakeExec) { f.Respond(pickStatement(c1), twoRecords) }},
		{"a pick with a short record", func(f *FakeExec) { f.Respond(pickStatement(c1), short) }},
		{"a pick with no commit hash", func(f *FakeExec) {
			f.Respond(pickStatement(c1), Rows{Columns: columns, Data: [][]string{{"", "0", "0", "0"}}})
		}},
		{"a continue with a short record", func(f *FakeExec) { clearing(f); f.Respond(pickContinueStatement, short) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := NewFakeExec()
			f.Respond(pickAbortStatement, Rows{})
			tc.setup(f)
			_, err := (&designStep{ex: f}).pick(context.Background(), c1, &testSleeper{clk: newTestClock()})
			if sent := f.Statements(); err == nil || len(sent) == 0 || sent[len(sent)-1] != pickAbortStatement {
				t.Errorf("pick returned %v after %q: want an error after the abort, sent last", err, sent)
			}
		})
	}
}

// TestPickReturnsAFailedAbortWithTheConflict drives an abort Dolt refuses: the
// pick returns both errors, and errors.As still finds the conflict.
func TestPickReturnsAFailedAbortWithTheConflict(t *testing.T) {
	t.Parallel()
	c1, refused := hash(0x61), errors.New("the abort was refused")
	f := NewFakeExec()
	f.Respond(pickStatement(c1), pickedWithConflicts())
	f.RespondErr(pickAbortStatement, refused)

	_, err := (&designStep{ex: f}).pick(context.Background(), c1, &testSleeper{clk: newTestClock()})
	var conflict *pickConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, refused) {
		t.Fatalf("pick returned %v, want the pick's conflict and the refused abort", err)
	}
}

func TestClearForeignKeyViolationsReturnsEachStatementFailure(t *testing.T) {
	t.Parallel()
	injected := errors.New("dolt refused the statement")
	for i := 1; i <= 7; i++ {
		t.Run(fmt.Sprintf("statement_%d", i), func(t *testing.T) {
			f := violationFake("0", foreignKeyList, foreignKeyOthers)
			f.FailAt(i, injected)
			_, err := (&designStep{ex: f}).clearForeignKeyViolations(context.Background())
			if !errors.Is(err, injected) || len(f.Statements()) != i {
				t.Fatalf("returned %v after %d statements, want the injected error after %d", err, len(f.Statements()), i)
			}
		})
	}
}
