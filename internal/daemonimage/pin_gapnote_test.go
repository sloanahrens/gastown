package daemonimage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const gapNoteCommit = "6666666666666666666666666666666666666666"

// gapNoteTwo is the note's one exact form for the worked example: two
// directories in the pin's list form, the marker, and the file to update.
const gapNoteTwo = "pin-drift guard: rig devops pin 666666666666: devops input list lacks directories the build imports: internal/newthing (imported by cmd/reporter), pkg/other (imported by cmd/cloudcheck); counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"

// gapNoteOne is the same note for a single gap: the tail still says "add them".
const gapNoteOne = "pin-drift guard: rig devops pin 666666666666: devops input list lacks directories the build imports: internal/newthing (imported by cmd/reporter); counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"

func TestInputGapNoteNamesEveryDirectoryOnce(t *testing.T) {
	t.Parallel()
	note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{
		{Dir: "internal/newthing", Importer: "cmd/reporter"},
		{Dir: "pkg/other", Importer: "cmd/cloudcheck"},
		{Dir: "internal/newthing", Importer: "pkg/patrol"},
	})
	if err != nil {
		t.Fatalf("inputGapNote: %v", err)
	}
	if note != gapNoteTwo {
		t.Errorf("note = %q, want %q", note, gapNoteTwo)
	}
}

func TestInputGapNoteLayout(t *testing.T) {
	t.Parallel()
	note, err := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{
		{Dir: "internal/newthing", Importer: "cmd/reporter"},
	})
	if err != nil {
		t.Fatalf("inputGapNote: %v", err)
	}
	if note != gapNoteOne {
		t.Errorf("one gap: note = %q, want %q", note, gapNoteOne)
	}

	note, err = inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{
		{Dir: "internal/newthing", Importer: "cmd/reporter"},
		{Dir: "pkg/other", Importer: "cmd/cloudcheck"},
	})
	if err != nil {
		t.Fatalf("inputGapNote: %v", err)
	}
	list, ok := strings.CutPrefix(note, "pin-drift guard: rig devops pin 666666666666: "+InputListGapNoteMarker+": ")
	if !ok {
		t.Fatalf("note %q does not carry the marker and its list", note)
	}
	list, tail, ok := strings.Cut(list, ";")
	if !ok {
		t.Fatalf("note %q has no ; after the directory list", note)
	}
	if want := " counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"; tail != want {
		t.Errorf("note %q tail = %q, want %q", note, tail, want)
	}
	var got [][2]string
	for _, piece := range strings.Split(list, ", ") {
		dir, importer, ok := strings.Cut(piece, " (imported by ")
		if !ok || !strings.HasSuffix(importer, ")") {
			t.Fatalf("note %q: piece %q does not read as <dir> (imported by <importer>)", note, piece)
		}
		got = append(got, [2]string{dir, strings.TrimSuffix(importer, ")")})
	}
	if want := [][2]string{{"internal/newthing", "cmd/reporter"}, {"pkg/other", "cmd/cloudcheck"}}; !slices.Equal(got, want) {
		t.Errorf("note %q reads back %q, want %q", note, got, want)
	}
}

func TestInputGapNoteRefusesABadName(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"directory", "importer"} {
		for _, bad := range []string{";", "\n", ",", "(", ")", " ", "?"} {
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
