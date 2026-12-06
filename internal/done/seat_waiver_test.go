package done

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestReadSeatWaiver: a present waiver file is a claimed waiver with its text,
// an absent one is no waiver, and an unreadable path refuses (gt-dc8qe3).
func TestReadSeatWaiver(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		files   map[string]string
		want    revertWaiver
		wantErr bool
	}{
		{"present", map[string]string{taskfile.WaiverFile: "delete internal/old.go\n"}, revertWaiver{claimed: true, description: "delete internal/old.go\n"}, false},
		{"absent", nil, revertWaiver{}, false},
		{"empty", map[string]string{taskfile.WaiverFile: ""}, revertWaiver{claimed: true}, false},
		{"directory", map[string]string{taskfile.WaiverFile + "/": ""}, revertWaiver{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := readSeatWaiver(seatDir(t, tc.files))
			if tc.wantErr && (err == nil || !strings.Contains(err.Error(), taskfile.WaiverFile) || got != (revertWaiver{})) {
				t.Fatalf("readSeatWaiver = %+v, %v; want the zero waiver and an error naming %s", got, err, taskfile.WaiverFile)
			}
			if !tc.wantErr && (err != nil || got != tc.want) {
				t.Fatalf("readSeatWaiver = %+v, %v; want %+v, nil", got, err, tc.want)
			}
		})
	}
}
