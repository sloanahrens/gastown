package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestBeadList(t *testing.T) {
	t.Parallel()
	if f := beadListCmd.Flags().Lookup("json"); f == nil || f.Value.Type() != "bool" || f.DefValue != "false" {
		t.Errorf("--json = %+v, want bool default false", f)
	}
	if f := beadListCmd.Flags().Lookup("limit"); f == nil || f.Value.Type() != "int" || f.DefValue != "50" || f.Shorthand != "n" {
		t.Errorf("--limit = %+v, want int default 50 with -n", f)
	}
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
				ids[i] = mustCreateBead(t, fake, beads.CreateOptions{Title: title}).ID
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
			err := v.list(false, 0, new(bytes.Buffer))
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

func TestBeadListJSONAndLimit(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name                  string
		titles                []string
		writeFail, noticeFail bool
		limit, wantLimit      int
		wantErr, wantNotice   string
		wantIDs               []string
	}{
		{"json array", []string{"alpha", "beta"}, false, false, 50, 51, "", "", []string{"gt-f2", "gt-f1"}},
		{"json no match", nil, false, false, 50, 51, "", "", []string{}},
		{"json cut", []string{"one", "two", "three"}, false, false, 2, 3, "", "more beads not shown (--limit 2)\n", []string{"gt-f3", "gt-f2"}},
		{"negative limit", []string{"kept"}, false, false, -1, 0, "--limit -1 is negative; use 0 for no limit", "", nil},
		{"json write fails", []string{"kept"}, true, false, 0, 0, "write failed", "", nil},
		{"cut notice fails", []string{"one", "two", "three"}, false, true, 2, 0, "write failed", "", nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v, fake, out := testBeadVerbs("me")
			for _, title := range row.titles {
				mustCreateBead(t, fake, beads.CreateOptions{Title: title})
			}
			rec := &listRecorder{Client: fake}
			v.client = rec
			if row.writeFail {
				v.out = failingHookWriter{}
			}
			stderr := new(bytes.Buffer)
			var errOut io.Writer = stderr
			if row.noticeFail {
				errOut = failingHookWriter{}
			}
			err := v.list(true, row.limit, errOut)
			if row.wantErr == "" && err != nil || row.wantErr != "" && (err == nil || err.Error() != row.wantErr) {
				t.Fatalf("err = %v, want %q", err, row.wantErr)
			}
			if row.wantErr != "" {
				return
			}
			if len(rec.calls) != 1 || rec.calls[0].Limit != row.wantLimit {
				t.Fatalf("List calls = %+v, want one with Limit %d", rec.calls, row.wantLimit)
			}
			if stderr.String() != row.wantNotice {
				t.Errorf("stderr = %q, want %q", stderr.String(), row.wantNotice)
			}
			var got []*beads.Issue
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("stdout %q is not JSON: %v", out.String(), err)
			}
			ids := make([]string, len(got))
			for i, is := range got {
				ids[i] = is.ID
			}
			if got == nil || !reflect.DeepEqual(ids, row.wantIDs) {
				t.Errorf("stdout = %q, want ids %v and never null", out.String(), row.wantIDs)
			}
		})
	}
}
