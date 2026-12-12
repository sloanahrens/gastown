package cmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
)

// TestNewTownSpecStaleSeatsReadsTheTownsRecords: the memo built for a town
// keeps a Stopped sandbox's seat name out of the draw while the town's seat
// records do not name it, and draws it once a record exists. A record that
// exists but cannot be read holds the name and traces why (gt-nk5sja).
func TestNewTownSpecStaleSeatsReadsTheTownsRecords(t *testing.T) {
	t.Parallel()
	const sandboxName = "gt-furiosa"
	writeRecord := func(t *testing.T, townRoot string) {
		t.Helper()
		if err := session.WriteSandboxRecord(townRoot, session.SandboxRecord{Session: sandboxName}); err != nil {
			t.Fatal(err)
		}
	}
	// A directory where the record file goes reads as an error that is not
	// "no such file", whoever runs the test.
	makeRecordUnreadable := func(t *testing.T, townRoot string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(session.SandboxRegistryDir(townRoot), sandboxName+".json"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name       string
		setup      func(t *testing.T, townRoot string)
		want       []string
		unreadable bool
	}{
		{name: "no record file", want: []string{"furiosa"}},
		{name: "record file present", setup: writeRecord},
		{name: "record file unreadable", setup: makeRecordUnreadable, want: []string{"furiosa"}, unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, townRoot)
			}
			traces := &specSlingTraces{}
			m := newTownSpecStaleSeats(townRoot, traces, func() time.Time { return specStaleSeatsNow }, true)
			m.list = func(context.Context) ([]sandbox.Entry, error) {
				return []sandbox.Entry{{Name: sandboxName, Phase: "Stopped"}}, nil
			}
			guard := m.get()
			if guard == nil {
				t.Fatal("guard is nil for a listing that answered")
			}
			if got := guard.Polecats("gt"); !slices.Equal(got, tc.want) {
				t.Errorf("Polecats(gt) = %v, want %v", got, tc.want)
			}
			var readTraces []string
			for _, line := range traces.notices() {
				if strings.Contains(line, "could not be read") {
					readTraces = append(readTraces, line)
				}
			}
			if tc.unreadable && (len(readTraces) != 1 || !strings.Contains(readTraces[0], "holding its name")) {
				t.Errorf("traces = %q, want one line saying the record could not be read and the name is held", traces.notices())
			}
			if !tc.unreadable && len(readTraces) != 0 {
				t.Errorf("traces = %q, want no record read trace", readTraces)
			}
		})
	}
}
