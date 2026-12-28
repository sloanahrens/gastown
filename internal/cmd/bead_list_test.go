package cmd

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestBeadList(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name                        string
		titles                      []string
		closed, writeFail, failRead bool
		want, wantErr               string
	}{
		{"text form", []string{"gone", "kept", "also"}, true, false, false, "gt-f3 [P2] open - also\ngt-f2 [P2] open - kept\n", ""},
		{"no match", nil, false, false, false, "no beads match\n", ""},
		{"failed read", []string{"kept"}, false, false, true, "", "bd list down"},
		{"failed write", []string{"kept"}, false, true, false, "", "write failed"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v, fake, out := testBeadVerbs("me")
			ids := make([]string, len(row.titles))
			for i, title := range row.titles {
				ids[i] = mustCreateBead(t, fake, beads.CreateOptions{Title: title, Priority: 1}).ID
			}
			if row.closed {
				if err := fake.Close(ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			var store beads.Client = &listRecorder{Client: fake}
			if row.failRead {
				store = failingListBeads{Client: fake}
			}
			if row.writeFail {
				v.out = failingHookWriter{}
			}
			v.client = store
			err := v.list()
			if row.wantErr == "" && err != nil || row.wantErr != "" && (err == nil || err.Error() != row.wantErr) {
				t.Fatalf("err = %v, want %q", err, row.wantErr)
			}
			if rec, ok := store.(*listRecorder); ok && (len(rec.calls) != 1 || !reflect.DeepEqual(rec.calls[0], beads.ListOptions{Limit: 0})) {
				t.Fatalf("List calls = %+v, want one with Limit 0 and every non-closed status", rec.calls)
			}
			if out.String() != row.want {
				t.Errorf("out = %q, want %q", out.String(), row.want)
			}
		})
	}
}
