package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

const gapCountURL = "https://forge.example/devops/devops"

// noLogCompare is a compare with no log reads; the wrapper never calls its comparison.
type noLogCompare struct{ ImagePinCompare }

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
		{name: "an input-list pin whose URL names no repository", pins: []daemonimage.Pin{{Name: "devops", URL: "https://forge.example/devops"}}, log: inputGapNoteLog, url: "https://forge.example/devops", err: "devops pin"},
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
			var cmp ImagePinCompare = api
			if tt.plain {
				cmp = noLogCompare{}
			}
			logs := 0
			var got [][]string
			inner := func(_, _, _ string, paths []string) (int, error) {
				got = append(got, slices.Clone(paths))
				return 0, nil
			}
			wrapped, err := imagePinsGapPathCount(context.Background(), cmp, tt.pins, inner, func(string, ...any) { logs++ })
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
			if logs != tt.logs {
				t.Errorf("logged %d lines, want %d", logs, tt.logs)
			}
		})
	}
}
