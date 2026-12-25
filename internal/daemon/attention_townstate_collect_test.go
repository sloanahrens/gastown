package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestAttentionTownStateOmittedCollect runs the registered collector through
// collectAttention over the real reader: a listed file outside usage raises its
// item; a record that cannot be read, parsed or completed keeps the earlier item
// and logs the record (gt-hxe7ua).
func TestAttentionTownStateOmittedCollect(t *testing.T) {
	t.Parallel()
	const held = "backup.town_state_omitted:review/ledger.jsonl"
	for _, tt := range []struct {
		name, record string
		asDir        bool // the record path is a directory
		wantKeys     []string
		wantHeld     bool
	}{
		{name: "a file outside usage", record: `{"files":[{"name":".runtime/usage/seat-7.jsonl","rules":"size-cap"},{"name":"review/ledger.jsonl","rules":"backup.review_ledger"}]}`, wantKeys: []string{held}},
		{name: "no record"},
		{name: "an empty list", record: `{"files":[]}`},
		{name: "unparsable", record: `{"files":[`, wantHeld: true},
		{name: "a file with no name", record: `{"files":[{"rules":"size-cap"}]}`, wantHeld: true},
		{name: "a file with no rules", record: `{"files":[{"name":"review/ledger.jsonl"}]}`, wantHeld: true},
		{name: "unreadable", asDir: true, wantHeld: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			file := filepath.Join(town, ".runtime", "attention", "town-state-omitted.json")
			err := os.MkdirAll(filepath.Dir(file), 0o700)
			if tt.asDir {
				err = os.Mkdir(file, 0o700)
			} else if tt.record != "" {
				err = os.WriteFile(file, []byte(tt.record), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			s := &attentionSources{townStateOmitted: func() ([]attention.TownStateOmittedFile, error) { return readTownStateOmitted(town) }}
			var c attentionCollector
			for _, e := range s.collectors() {
				if e.kind == attention.KindTownStateOmitted {
					c = e
				}
			}
			if c.collect == nil {
				t.Fatal("no town-state-omitted collector in collectors()")
			}
			prev := attention.State{Items: []attention.Item{{Key: held, Kind: attention.KindTownStateOmitted, Severity: attention.SeverityMedium, Summary: "held"}}}
			var logged []string
			observed := collectAttention(t.Context(), prev, []attentionCollector{c}, func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			})
			if tt.wantHeld {
				if len(observed) != 1 || observed[0].Summary != "held" || len(logged) != 1 || !strings.Contains(logged[0], "town-state-omitted.json") {
					t.Fatalf("observed = %+v, logged = %q; want the held item kept and the record named", observed, logged)
				}
				return
			}
			var keys []string
			for _, it := range observed {
				keys = append(keys, it.Key)
			}
			if !slices.Equal(keys, tt.wantKeys) {
				t.Fatalf("keys = %q, want %q", keys, tt.wantKeys)
			}
		})
	}
}
