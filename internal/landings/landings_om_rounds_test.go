package landings

import (
	"path/filepath"
	"testing"
)

// TestRecord_ReadsTheLedgerOMRounds: a ledger line's om_rounds reads into
// Record.OMRounds, and a line without it reads zero (gt-9mfdtv).
func TestRecord_ReadsTheLedgerOMRounds(t *testing.T) {
	t.Parallel()
	const base = `{"bead":"gt-abc","rig":"gastown","om_verdict":"approve","landed_at":"2026-12-24T05:00:00Z"`
	for _, tc := range []struct {
		name string
		line string
		want int
	}{
		{name: "with om_rounds", line: base + `,"om_rounds":3}`, want: 3},
		{name: "without om_rounds", line: base + `}`, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "gastown.jsonl")
			appendFile(t, path, tc.line+"\n")

			recs, bad, err := (&Reader{Path: path}).ReadNew()
			if err != nil {
				t.Fatal(err)
			}
			if len(bad) != 0 || len(recs) != 1 {
				t.Fatalf("read %d records, %d bad; want 1 and 0", len(recs), len(bad))
			}
			if recs[0].OMRounds != tc.want {
				t.Fatalf("om_rounds = %d, want %d", recs[0].OMRounds, tc.want)
			}
		})
	}
}
