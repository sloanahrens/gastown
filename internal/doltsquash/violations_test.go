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
