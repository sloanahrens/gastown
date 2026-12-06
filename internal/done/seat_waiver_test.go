package done

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestReadSeatWaiver: a present waiver file is a claimed waiver with its text,
// an absent one is no waiver, an empty one is a claim with an empty
// description, and a path that reads as a directory refuses naming the file
// rather than reading as no waiver (gt-dc8qe3).
func TestReadSeatWaiver(t *testing.T) {
	t.Parallel()
	const waiver = ".gt/task/" + taskfile.WaiverFile
	cases := []struct {
		name    string
		files   map[string]string
		want    revertWaiver
		wantErr bool
	}{
		{"present", map[string]string{waiver: "delete internal/old.go\n"}, revertWaiver{claimed: true, description: "delete internal/old.go\n"}, false},
		{"absent", nil, revertWaiver{}, false},
		{"empty", map[string]string{waiver: ""}, revertWaiver{claimed: true}, false},
		{"directory", map[string]string{waiver + "/": ""}, revertWaiver{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := readSeatWaiver(seatDir(t, tc.files))
			if tc.wantErr {
				if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), taskfile.WaiverFile) || got != (revertWaiver{}) {
					t.Fatalf("readSeatWaiver = %+v, %v; want the zero waiver and a non-not-exist error naming %s", got, err, taskfile.WaiverFile)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("readSeatWaiver = %+v, %v; want %+v, nil", got, err, tc.want)
			}
		})
	}
}
