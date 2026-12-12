package cmd

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
)

// TestNewTownSpecStaleSeatsReadsTheTownsRecords: the memo built for a town
// keeps a Stopped sandbox's seat name out of the draw while the town's seat
// records do not name it, and draws it once a record exists (gt-nk5sja).
func TestNewTownSpecStaleSeatsReadsTheTownsRecords(t *testing.T) {
	t.Parallel()
	const sandboxName = "gt-furiosa"
	for _, tc := range []struct {
		name   string
		record bool
		want   []string
	}{
		{name: "no record file", want: []string{"furiosa"}},
		{name: "record file present", record: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.record {
				if err := session.WriteSandboxRecord(townRoot, session.SandboxRecord{Session: sandboxName}); err != nil {
					t.Fatal(err)
				}
			}
			m := newTownSpecStaleSeats(townRoot, &specSlingTraces{}, func() time.Time { return specStaleSeatsNow }, true)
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
		})
	}
}
