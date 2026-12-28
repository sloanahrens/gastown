package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"testing"

	"github.com/spf13/pflag"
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
			err := v.list(beadListTestFlags(t), new(bytes.Buffer))
			if row.wantErr == "" && err != nil || row.wantErr != "" && (err == nil || err.Error() != row.wantErr) {
				t.Fatalf("err = %v, want %q", err, row.wantErr)
			}
			if rec, ok := store.(*listRecorder); ok && (len(rec.calls) != 1 || !reflect.DeepEqual(rec.calls[0], beads.ListOptions{Limit: 51})) {
				t.Fatalf("List calls = %+v, want one with Limit 51", rec.calls)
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
			err := v.list(beadListTestFlags(t, "--json", "--limit", strconv.Itoa(row.limit)), errOut)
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

func beadListTestFlags(t *testing.T, args ...string) *pflag.FlagSet {
	t.Helper()
	f := pflag.NewFlagSet("list", pflag.ContinueOnError)
	beadListFlags(f)
	if err := f.Parse(args); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestBeadListFilters(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		args []string
		want beads.ListOptions
		err  string
	}{
		{"status", []string{"--status", "open,closed"}, beads.ListOptions{Status: "open,closed", Limit: 51}, ""},
		{"all", []string{"--all"}, beads.ListOptions{Status: "all", Limit: 51}, ""},
		{"label twice", []string{"--label", "a", "-l", "b"}, beads.ListOptions{Labels: []string{"a", "b"}, Limit: 51}, ""},
		{"assignee", []string{"--assignee", "gastown/crew/x"}, beads.ListOptions{Assignee: "gastown/crew/x", Limit: 51}, ""},
		{"type", []string{"--type", "task"}, beads.ListOptions{IssueType: "task", Limit: 51}, ""},
		{"parent", []string{"--parent", "gt-p"}, beads.ListOptions{Parent: "gt-p", Limit: 51}, ""},
		{"include infra", []string{"--include-infra"}, beads.ListOptions{IncludeInfra: true, Limit: 51}, ""},
		{"filters with limit", []string{"--status", "open", "--limit", "5"}, beads.ListOptions{Status: "open", Limit: 6}, ""},
		{"empty status", []string{"--status="}, beads.ListOptions{}, "--status is empty"},
		{"empty label", []string{"--label="}, beads.ListOptions{}, "--label is empty"},
		{"empty assignee", []string{"--assignee="}, beads.ListOptions{}, "--assignee is empty"},
		{"empty type", []string{"--type="}, beads.ListOptions{}, "--type is empty"},
		{"empty parent", []string{"--parent="}, beads.ListOptions{}, "--parent is empty"},
		{"all with status", []string{"--all", "--status", "open"}, beads.ListOptions{}, "--all cannot be combined with --status"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v, fake, _ := testBeadVerbs("me")
			rec := &listRecorder{Client: fake}
			v.client = rec
			err := v.list(beadListTestFlags(t, row.args...), new(bytes.Buffer))
			if row.err != "" {
				if err == nil || err.Error() != row.err || len(rec.calls) != 0 {
					t.Fatalf("err = %v, calls = %+v; want %q and no call", err, rec.calls, row.err)
				}
			} else if err != nil || len(rec.calls) != 1 || !reflect.DeepEqual(rec.calls[0], row.want) {
				t.Fatalf("err = %v, List calls = %+v, want one %+v", err, rec.calls, row.want)
			}
		})
	}
}
