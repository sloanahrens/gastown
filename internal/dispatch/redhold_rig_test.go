package dispatch

import (
	"os"
	"strings"
	"testing"
)

// TestRigRedHold: a rig is held only by its own reasons; an unreadable or empty
// record holds it fail closed, while a missing file, empty town root or rig is open.
func TestRigRedHold(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		rig       string
		rec       string // the red hold file's content; "" is no file
		set       func(t *testing.T, townRoot string)
		want      string // "" is open, "unreadable" the fail-closed wording, else the reason before the path
		emptyTown bool
	}{
		{"a rig's own reasons only", "devops", `{"reasons":[{"kind":"sweep-red","rig":"devops","since":"2026-11-20T10:30:00Z"},{"kind":"main-red","since":"2026-11-20T08:30:00Z"},{"kind":"images-failed","rig":"other","since":"2026-11-20T07:30:00Z"},{"kind":"behind-main","rig":"devops","since":"2026-11-20T09:30:00Z"}]}`, nil, "red hold (devops): sweep-red, behind-main since 2026-11-20T09:30:00Z", false},
		{"only another rig's reason", "devops", `{"reasons":[{"kind":"images-failed","rig":"other","since":"2026-11-20T09:30:00Z"}]}`, nil, "", false},
		{"only a town-wide reason", "devops", `{"reasons":[{"kind":"main-red","since":"2026-11-20T09:30:00Z"}]}`, nil, "", false},
		{"empty rig", "", `{"reasons":[{"kind":"sweep-red","rig":"devops","since":"2026-11-20T09:30:00Z"}]}`, nil, "", false},
		{"empty town root", "devops", "", nil, "", true},
		{"absent", "devops", "", nil, "", false},
		{"invalid JSON", "devops", "{not json", nil, "unreadable", false},
		{"no reasons", "devops", `{"reasons":[]}`, nil, "unreadable", false},
		{"unreadable path", "devops", "", func(t *testing.T, townRoot string) {
			if err := os.MkdirAll(RedHoldPath(townRoot), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "unreadable", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tt.emptyTown {
				townRoot = ""
			}
			if tt.rec != "" {
				writeRedHoldRaw(t, townRoot, tt.rec)
			}
			if tt.set != nil {
				tt.set(t, townRoot)
			}
			got := RigRedHold(townRoot, tt.rig)
			ok := got == ""
			switch tt.want {
			case "unreadable":
				ok = strings.Contains(got, "red hold unreadable") && strings.Contains(got, "remove the file by hand")
			case "":
			default:
				ok = got == tt.want+" ("+RedHoldPath(townRoot)+")"
			}
			if !ok {
				t.Fatalf("RigRedHold = %q, want %q", got, tt.want)
			}
		})
	}
}
