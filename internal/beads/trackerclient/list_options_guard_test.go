package trackerclient

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// listOptionsDisposition states what the tracker client does with each beads.ListOptions field;
// a new field fails TestEveryListOptionsFieldHasADisposition until listed here. server means a
// tracker request field, client means a reply filter, refused means an error, ignored means unused.
var listOptionsDisposition = map[string]string{
	"Status": "server: listFilter maps it to the tracker's statuses", "Type": "server: listFilter maps it to a gt: label",
	"Label": "server: listFilter prepends it as a requested label", "Labels": "server: listFilter sends it as the requested labels",
	"Priority": "server: listFilter sends it as a priority bound", "Parent": "server: listFilter sends it as the parent filter",
	"Assignee": "server: listFilter sends it as the assignee filter", "NoAssignee": "server: listFilter sends it as the unassigned filter",
	"Limit": "server: listFilter sends it as the request limit", "Ephemeral": "server: listFilter sends it as the wisps-table switch", "IDs": "server: listFilter sends it as the id list",
	"IssueType": "server: listFilter sends it as the issue type filter", "IncludeInfra": "server: listFilter sends it as the infrastructure switch",
	"ClosedAfter": "server: listFilter sends it as the closed-after bound", "CreatedAfter": "server: listFilter sends it as the created-after bound",
	"LabelsAny": "client: keepsListed keeps issues carrying one of the labels", "NotesContains": "client: keepsListed keeps issues whose notes contain the text",
	"UpdatedAfter": "client: keepsListed keeps issues updated at or after the bound", "Rig": "ignored: it narrows merge requests by the rig in their description, not the database (see listFilter's comment)",
}

// checkDispositions returns one problem per field missing from table, per table
// key that is not a field, and per value whose first word is not one of the four.
func checkDispositions(fields []string, table map[string]string) []string {
	var problems []string
	for _, field := range fields {
		if _, ok := table[field]; !ok {
			problems = append(problems, "ListOptions field "+field+" has no disposition")
		}
	}
	for name, value := range table {
		if !slices.Contains(fields, name) {
			problems = append(problems, "disposition names no ListOptions field: "+name)
		}
		if word, _, _ := strings.Cut(value, ":"); !slices.Contains([]string{"server", "client", "refused", "ignored"}, strings.TrimSpace(word)) {
			problems = append(problems, "disposition for "+name+" has unknown status "+value)
		}
	}
	return problems
}

func TestEveryListOptionsFieldHasADisposition(t *testing.T) {
	t.Parallel()
	var fields []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(beads.ListOptions{})) {
		fields = append(fields, f.Name)
	}
	for _, problem := range checkDispositions(fields, listOptionsDisposition) {
		t.Error(problem)
	}
}

func TestCheckDispositions(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		table map[string]string
		want  string
	}{
		"matching table":     {map[string]string{"A": "server: a", "B": "client: b"}, ""},
		"missing field":      {map[string]string{"A": "server: a"}, "field B has no disposition"},
		"extra key":          {map[string]string{"A": "server: a", "B": "client: b", "C": "server: c"}, "names no ListOptions field: C"},
		"unknown first word": {map[string]string{"A": "server: a", "B": "maybe: x"}, "unknown status maybe: x"},
		"empty value":        {map[string]string{"A": "server: a", "B": ""}, "disposition for B has unknown status"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := checkDispositions([]string{"A", "B"}, tc.table)
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)) {
				t.Errorf("checkDispositions = %q, want one problem naming %q", got, tc.want)
			}
		})
	}
}
