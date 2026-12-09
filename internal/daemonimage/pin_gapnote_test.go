package daemonimage

import (
	"strings"
	"testing"
)

const gapNoteCommit = "6666666666666666666666666666666666666666"

func TestInputGapNoteNamesEveryDirectoryOnce(t *testing.T) {
	t.Parallel()
	pin := Pin{Name: "devops", Commit: gapNoteCommit}
	note := inputGapNote(pin, []importGap{{"internal/newthing", "cmd/reporter"}, {"pkg/other", "pkg/patrol"}, {"internal/newthing", "cmd/cloudcheck"}})
	if want := "rig devops pin " + gapNoteCommit[:12] + ": " + InputListGapNoteMarker + ": internal/newthing (imported by cmd/reporter), pkg/other (imported by pkg/patrol); "; !strings.HasPrefix(note, want) {
		t.Errorf("note %q does not start %q", note, want)
	}
}

func TestInputGapNoteLayout(t *testing.T) {
	t.Parallel()
	prefix := "pin-drift guard: rig devops pin " + gapNoteCommit[:12] + ": " + InputListGapNoteMarker + ": "
	note := inputGapNote(Pin{Name: "devops", Commit: gapNoteCommit}, []importGap{{"pkg/other", "pkg/patrol"}})
	if !strings.HasPrefix(note, prefix) {
		t.Fatalf("note %q does not start %q", note, prefix)
	}
	list, rest, ok := strings.Cut(strings.TrimPrefix(note, prefix), ";")
	if !ok || strings.ContainsAny(list, ";\n") {
		t.Errorf("note %q: want no ; or newline in the directory list %q", note, list)
	}
	if want := "add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"; !strings.Contains(rest, want) {
		t.Errorf("note %q does not name the file to update %q after the list", note, want)
	}
}
