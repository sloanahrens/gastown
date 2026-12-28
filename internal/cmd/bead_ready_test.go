package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
)

type readyRecorder struct {
	beads.Client
	opts   []beads.ReadyOptions
	issues []*beads.Issue
	err    error
}

func (r *readyRecorder) ReadyFiltered(o beads.ReadyOptions) ([]*beads.Issue, error) {
	r.opts = append(r.opts, o)
	return r.issues, r.err
}
func TestBeadReady(t *testing.T) {
	t.Parallel()
	flags := []struct {
		args     []string
		want     beads.ReadyOptions
		wantJSON bool
	}{
		{nil, beads.ReadyOptions{Limit: 100}, false},
		{[]string{"-u", "--exclude-label", "a", "--exclude-label", "b", "--exclude-type", "bug", "--exclude-type", "task", "-n", "5", "--json"}, beads.ReadyOptions{Unassigned: true, ExcludeLabels: []string{"a", "b"}, ExcludeTypes: []string{"bug", "task"}, Limit: 5}, true},
		{[]string{"--limit", "0"}, beads.ReadyOptions{Limit: 0}, false},
	}
	for _, row := range flags {
		var opts beads.ReadyOptions
		var asJSON bool
		c := &cobra.Command{Use: "ready"}
		registerBeadReadyFlags(c.Flags(), &opts, &asJSON)
		if err := c.Flags().Parse(row.args); err != nil {
			t.Fatalf("args %v: %v", row.args, err)
		}
		if !reflect.DeepEqual(opts, row.want) || asJSON != row.wantJSON {
			t.Fatalf("args %v: opts = %+v, json = %v; want %+v, %v", row.args, opts, asJSON, row.want, row.wantJSON)
		}
	}
	a := &beads.Issue{ID: "gt-a", Title: "alpha", Status: "open", Priority: 2}
	b := &beads.Issue{ID: "gt-b", Title: "beta", Status: "open", Priority: 2}
	cut := &beads.ErrReadyTruncated{Found: 1, Cap: 1, TrueCount: 2}
	rows := []struct {
		name                     string
		issues                   []*beads.Issue
		readErr                  error
		asJSON, outFail          bool
		limit                    int
		wantIDs                  []string
		wantOut, wantErr, notice string
	}{
		{"text form", []*beads.Issue{a}, nil, false, false, 100, nil, "gt-a [P2] open - alpha\n", "", ""},
		{"json array", []*beads.Issue{a, b}, nil, true, false, 100, []string{"gt-a", "gt-b"}, "", "", ""},
		{"empty board text", nil, nil, false, false, 100, nil, "no ready beads\n", "", ""},
		{"cut page with limit", []*beads.Issue{a}, cut, false, false, 1, nil, "gt-a [P2] open - alpha\n", "", "more beads not shown (--limit 1)\n"},
		{"cut board without limit", []*beads.Issue{a}, cut, false, false, 0, nil, "gt-a [P2] open - alpha\n", cut.Error(), ""},
		{"negative limit", nil, nil, false, false, -1, nil, "", "--limit -1 is negative; use 0 for no limit", ""},
		{"failed read", nil, errors.New("bd ready down"), false, false, 100, nil, "", "bd ready down", ""},
		{"write fails", []*beads.Issue{a}, nil, false, true, 100, nil, "", "write failed", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v, fake, out := testBeadVerbs("me")
			v.client = &readyRecorder{Client: fake, issues: row.issues, err: row.readErr}
			if row.outFail {
				v.out = failingHookWriter{}
			}
			stderr := new(bytes.Buffer)
			err := v.ready(beads.ReadyOptions{Limit: row.limit}, row.asJSON, stderr)
			if row.wantErr == "" && err != nil || row.wantErr != "" && (err == nil || err.Error() != row.wantErr) || row.limit < 0 && len(v.client.(*readyRecorder).opts) != 0 {
				t.Fatalf("err = %v, want %q", err, row.wantErr)
			}
			if stderr.String() != row.notice {
				t.Errorf("stderr = %q, want %q", stderr.String(), row.notice)
			}
			if row.asJSON && row.wantErr == "" {
				var got []*beads.Issue
				if err := json.Unmarshal(out.Bytes(), &got); err != nil || got == nil {
					t.Fatalf("stdout %q is not a JSON array: %v", out.String(), err)
				}
				ids := make([]string, len(got))
				for i, is := range got {
					ids[i] = is.ID
				}
				if !reflect.DeepEqual(ids, row.wantIDs) {
					t.Errorf("stdout ids = %v, want %v", ids, row.wantIDs)
				}
			} else if out.String() != row.wantOut {
				t.Errorf("out = %q, want %q", out.String(), row.wantOut)
			}
		})
	}
}
