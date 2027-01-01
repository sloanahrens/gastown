package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// directiveRigCeilingPath holds the rendered size of the gastown rig's seat
// directive that the ratchet allows, in bytes.
const directiveRigCeilingPath = "testdata/directive_ceiling_gastown.txt"

// TestRigDirectiveCeiling checks the ratchet's rule for the gastown rig layer:
// a size above the ceiling fails and sends the editor to cut a rule or merge
// two, a size below it fails and sends the editor to lower the ceiling, and only
// a size equal to the ceiling passes. It then holds the repo's committed rig
// directive to the committed ceiling, rendered the way the seat prompt renders
// it.
func TestRigDirectiveCeiling(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		size     int
		ceiling  int
		wantFail bool
		wantText string
	}{
		{name: "at the ceiling passes", size: 7684, ceiling: 7684},
		{name: "above the ceiling fails", size: 7685, ceiling: 7684, wantFail: true, wantText: "cut a rule or merge two"},
		{name: "below the ceiling fails", size: 7683, ceiling: 7684, wantFail: true, wantText: "lower the ceiling to the size you got"},
		{name: "a zero size fails as from an unstaged layer", size: 0, ceiling: 7684, wantFail: true, wantText: "lower the ceiling to the size you got"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := checkRigDirectiveCeiling(tc.size, tc.ceiling)
			if !tc.wantFail {
				if msg != "" {
					t.Fatalf("a size of %d failed a %d-byte ceiling: %s", tc.size, tc.ceiling, msg)
				}
				return
			}
			if msg == "" {
				t.Fatalf("a size of %d passed a %d-byte ceiling", tc.size, tc.ceiling)
			}
			for _, want := range []string{strconv.Itoa(tc.size), strconv.Itoa(tc.ceiling), tc.wantText} {
				if !strings.Contains(msg, want) {
					t.Errorf("failure message does not name %q: %s", want, msg)
				}
			}
		})
	}

	rigName := "gastown"
	town := t.TempDir()
	for _, name := range []string{config.SharedDirectiveName, "polecat"} {
		data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", name+".md"))
		if err != nil {
			t.Fatalf("read the committed gastown %s directive: %v", name, err)
		}
		stageDirectiveFile(t, filepath.Join(config.RigDirectiveDir(town, rigName), name+".md"), string(data))
	}
	size, err := readDirectiveSize("polecat", town, rigName)
	if err != nil {
		t.Fatalf("measure the committed gastown rig directive: %v", err)
	}
	ceiling := readRigDirectiveCeiling(t)
	if msg := checkRigDirectiveCeiling(size.Bytes, ceiling); msg != "" {
		t.Fatal(msg)
	}
}

// checkRigDirectiveCeiling returns the failure message for a rendered gastown
// rig directive of size bytes against ceiling, or "" only when they are equal.
// The ceiling only moves down, so a size under it is a cut the ceiling has not
// followed yet, and a size over it must cut or merge a rule before it fits.
func checkRigDirectiveCeiling(size, ceiling int) string {
	if size == ceiling {
		return ""
	}
	if size > ceiling {
		return fmt.Sprintf("the gastown rig directive renders %d bytes, above the %d-byte ceiling: cut a rule or merge two, then lower the ceiling to the size you got", size, ceiling)
	}
	return fmt.Sprintf("the gastown rig directive renders %d bytes, below the %d-byte ceiling: lower the ceiling to the size you got", size, ceiling)
}

// readRigDirectiveCeiling reads the committed gastown rig ceiling file, failing
// the test when the file is missing or holds anything but one positive byte
// count.
func readRigDirectiveCeiling(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(directiveRigCeilingPath)
	if err != nil {
		t.Fatalf("read the gastown rig ceiling file: %v", err)
	}
	ceiling, err := parseDirectiveCeiling(data)
	if err != nil {
		t.Fatalf("%s %v", directiveRigCeilingPath, err)
	}
	return ceiling
}
