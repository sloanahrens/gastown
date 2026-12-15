package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/forgejo"
)

const gapCountURL = "https://forge.example/devops/devops"

// gapCountOwner and gapCountRepo name the repository the caller passes, not the pin's.
const gapCountOwner, gapCountRepo = "gastown", "gastown"

// noLogCompare is a compare with no log reads; the wrapper never calls its comparison.
type noLogCompare struct{ ImagePinCompare }

// recordingPairAPI is the fake with each run listing's owner and repo recorded, so a
// test sees which repository the wrapper read.
type recordingPairAPI struct {
	*fakePairAPI
	listed []string
}

func (r *recordingPairAPI) ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error) {
	r.listed = append(r.listed, owner+"/"+repo)
	return r.fakePairAPI.ListRuns(ctx, owner, repo, f)
}

// TestImagePinsGapPathCount: the input-list pin counts the note's directories, or the
// static list on a clean log; an unread log is an error naming the pin; no input list,
// a compare that cannot read logs and an unknown URL pass the count through.
func TestImagePinsGapPathCount(t *testing.T) {
	t.Parallel()
	static := daemonimage.PinInputPaths("devops")
	devops := daemonimage.Pin{Name: "devops", URL: gapCountURL}
	bd := daemonimage.Pin{Name: "bd", URL: "https://forge.example/bd/bd"}
	tests := []struct {
		name  string
		pins  []daemonimage.Pin
		log   string
		plain bool
		url   string
		apply func(*fakePairAPI)
		reads bool
		want  []string
		logs  int
		err   string
	}{
		{name: "a note names directories the static list lacks", pins: []daemonimage.Pin{bd, devops}, log: inputGapNoteLog, url: gapCountURL, reads: true, want: append(slices.Clone(static), "internal/newthing", "pkg/other")},
		{name: "a clean log", pins: []daemonimage.Pin{devops}, log: "pin-drift guard: rig devops pin 123456789abc is 3 commits behind main, within the bounds\n", url: gapCountURL, reads: true, want: static},
		{name: "a log that cannot be read", pins: []daemonimage.Pin{devops}, log: inputGapNoteLog, url: gapCountURL, apply: func(api *fakePairAPI) { api.logErr = errors.New("boom") }, reads: true, err: "devops pin"},
		{name: "a listing that cannot be read", pins: []daemonimage.Pin{devops}, log: inputGapNoteLog, url: gapCountURL, apply: func(api *fakePairAPI) { api.runErr = errors.New("boom") }, reads: true, err: "devops pin"},
		{name: "no pin has an input list", pins: []daemonimage.Pin{bd}, log: inputGapNoteLog, url: bd.URL, want: []string{"x"}},
		{name: "a compare that cannot read logs", pins: []daemonimage.Pin{devops}, log: inputGapNoteLog, plain: true, url: gapCountURL, want: []string{"x"}, logs: 1},
		{name: "an unknown URL", pins: []daemonimage.Pin{devops}, log: inputGapNoteLog, url: "https://elsewhere.example/x/y", reads: true, want: []string{"x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, api := inputGapRig(t, tt.log)
			if tt.apply != nil {
				tt.apply(api)
			}
			rec := &recordingPairAPI{fakePairAPI: api}
			var cmp ImagePinCompare = rec
			if tt.plain {
				cmp = noLogCompare{}
			}
			logs := 0
			var got [][]string
			inner := func(_, _, _ string, paths []string) (int, error) {
				got = append(got, slices.Clone(paths))
				return 0, nil
			}
			wrapped, err := imagePinsGapPathCount(context.Background(), cmp, gapCountOwner, gapCountRepo, tt.pins, inner, func(string, ...any) { logs++ })
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) || wrapped != nil {
					t.Fatalf("count nil = %v, err = %v, want nil and an error naming %q", wrapped == nil, err, tt.err)
				}
				return
			}
			if err != nil || wrapped == nil {
				t.Fatalf("err = %v, want a count", err)
			}
			if _, err := wrapped(tt.url, "sha", "tip", []string{"x"}); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || !slices.Equal(got[0], tt.want) {
				t.Errorf("inner count got %v, want %v", got, tt.want)
			}
			if read := len(api.runsQueries) > 0; read != tt.reads {
				t.Errorf("read the build log = %v, want %v", read, tt.reads)
			}
			var wantListed []string
			if tt.reads {
				wantListed = []string{gapCountOwner + "/" + gapCountRepo}
			}
			if !slices.Equal(rec.listed, wantListed) {
				t.Errorf("listed repositories %v, want %v", rec.listed, wantListed)
			}
			if logs != tt.logs {
				t.Errorf("logged %d lines, want %d", logs, tt.logs)
			}
		})
	}
}
