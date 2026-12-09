package daemonimage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const gapNoteCommit = "6666666666666666666666666666666666666666"

func TestInputGapNoteNamesEveryDirectoryOnce(t *testing.T) {
	t.Parallel()
	note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{{"internal/newthing", "cmd/reporter"}, {"pkg/other", "pkg/patrol"}, {"internal/newthing", "cmd/cloudcheck"}})
	if err != nil {
		t.Fatalf("inputGapNote: %v", err)
	}
	if want := "rig devops pin " + gapNoteCommit[:12] + ": " + InputListGapNoteMarker + ": internal/newthing (imported by cmd/reporter), pkg/other (imported by pkg/patrol); "; !strings.HasPrefix(note, want) {
		t.Errorf("note %q does not start %q", note, want)
	}
}

func TestInputGapNoteLayout(t *testing.T) {
	t.Parallel()
	note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{{"internal/newthing", "cmd/reporter"}, {"pkg/other", "pkg/patrol"}})
	if err != nil {
		t.Fatalf("inputGapNote: %v", err)
	}
	prefix := "pin-drift guard: rig devops pin " + gapNoteCommit[:12] + ": " + InputListGapNoteMarker + ": "
	if !strings.HasPrefix(note, prefix) {
		t.Fatalf("note %q does not start %q", note, prefix)
	}
	list, rest, ok := strings.Cut(strings.TrimPrefix(note, prefix), ";")
	if !ok {
		t.Fatalf("note %q: no ; after the directory list", note)
	}
	var got [][2]string
	for _, piece := range strings.Split(list, ", ") {
		dir, importer, ok := strings.Cut(piece, " (imported by ")
		if !ok || !strings.HasSuffix(importer, ")") {
			t.Fatalf("note %q: piece %q does not read as <dir> (imported by <importer>)", note, piece)
		}
		got = append(got, [2]string{dir, strings.TrimSuffix(importer, ")")})
	}
	if want := [][2]string{{"internal/newthing", "cmd/reporter"}, {"pkg/other", "pkg/patrol"}}; !slices.Equal(got, want) {
		t.Errorf("note %q reads back %q, want %q", note, got, want)
	}
	if want := "add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"; !strings.Contains(rest, want) {
		t.Errorf("note %q does not name the file to update %q after the list", note, want)
	}
}

func TestInputGapNoteRefusesABadName(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"directory", "importer"} {
		for _, bad := range []string{";", "\n", ",", "(", " ", "?"} {
			t.Run(field+" holds "+fmt.Sprintf("%q", bad), func(t *testing.T) {
				t.Parallel()
				gap := importGap{Dir: "pkg/other", Importer: "pkg/patrol"}
				if field == "directory" {
					gap.Dir = "pkg/o" + bad + "ther"
				} else {
					gap.Importer = "pkg/p" + bad + "atrol"
				}
				note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{gap})
				if err == nil {
					t.Fatalf("inputGapNote(%+v) = %q, nil error; want a refusal", gap, note)
				}
				if note != "" {
					t.Errorf("inputGapNote(%+v) note = %q; want no note on a refusal", gap, note)
				}
				val := gap.Dir
				if field == "importer" {
					val = gap.Importer
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("%q", val)) || !strings.Contains(err.Error(), field) {
					t.Errorf("error %q does not name %q as the %s", err, val, field)
				}
			})
		}
	}
}

func TestInputGapNoteRefusesNoGaps(t *testing.T) {
	t.Parallel()
	note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, nil)
	if err == nil {
		t.Fatalf("inputGapNote(nil) = %q, nil error; want a refusal", note)
	}
	if note != "" {
		t.Errorf("inputGapNote(nil) note = %q; want no note on a refusal", note)
	}
	if !strings.Contains(err.Error(), "no gaps to note") {
		t.Errorf("error %q does not say there are no gaps to note", err)
	}
}
