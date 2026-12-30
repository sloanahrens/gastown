package beads

import (
	"reflect"
	"testing"
)

// TestUpdateNotesReplacesNotesInJoinedForm: UpdateOptions.Notes crosses bd
// update as --notes=<value> (joined, so a leading dash stays a value), an
// empty pointer clears the notes, and nil sends no --notes flag.
func TestUpdateNotesReplacesNotesInJoinedForm(t *testing.T) {
	t.Parallel()
	note := "- a note\nof two lines"
	empty := ""
	tests := []struct {
		name  string
		notes *string
		want  []string
	}{
		{name: "replaces", notes: &note, want: []string{"update", "gt-x", "--notes=- a note\nof two lines"}},
		{name: "empty clears", notes: &empty, want: []string{"update", "gt-x", "--notes="}},
		{name: "nil sends no flag", notes: nil, want: []string{"update", "gt-x"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder(nil)
			b := NewIsolated(t.TempDir())
			b.exec = r.exec
			if err := b.Update("gt-x", UpdateOptions{Notes: tc.notes}); err != nil {
				t.Fatal(err)
			}
			calls := r.calls()
			if len(calls) != 1 {
				t.Fatalf("%d bd calls, want 1", len(calls))
			}
			if got := calls[0].args[len(calls[0].args)-len(tc.want):]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("argv = %q, want %q", got, tc.want)
			}
		})
	}
}
