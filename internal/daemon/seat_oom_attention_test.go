package daemon

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

var seatOOMNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

const seatOOMKill = `{"rig":"gastown","polecat":"capable","bead":"gt-abc12","ended_at":"2026-11-19T10:00:00Z","oom_kills":2,"mem_limit_bytes":536870912}`

// TestSeatOOM: the newest row of a seat in the window decides, so a kill raises
// one high item naming its seat, bead, count and limit, and a later clean or
// unknown-count row clears it or decides nothing; a read error is returned and a
// missing file is not (gt-a6pwoe).
func TestSeatOOM(t *testing.T) {
	t.Parallel()
	if c := collectorFor(t, &attentionSources{}, attention.KindSeatOOM); c.collect == nil || c.owns == nil {
		t.Fatal("seat-oom is not registered with a collect and an owns")
	}
	newer := `{"rig":"gastown","polecat":"capable","bead":"gt-new","ended_at":"2026-11-19T11:00:00Z","oom_kills":1}`
	prior := `{"rig":"gastown","polecat":"capable","bead":"gt-old","ended_at":"2026-11-19T10:00:00Z","oom_kills":3}`
	clean := `{"rig":"gastown","polecat":"capable","bead":"gt-clean","ended_at":"2026-11-19T11:00:00Z","oom_kills":0}`
	unknown := `{"rig":"gastown","polecat":"capable","bead":"gt-unknown","ended_at":"2026-11-19T11:00:00Z","oom_kills":null}`
	edge := `{"rig":"gastown","polecat":"capable","bead":"gt-edge","ended_at":"2026-11-18T12:00:00Z","oom_kills":1}`
	older := `{"rig":"gastown","polecat":"capable","bead":"gt-old","ended_at":"2026-11-18T11:59:59Z","oom_kills":3}`
	rounded := `{"rig":"gastown","polecat":"capable","bead":"gt-round","ended_at":"2026-11-19T10:00:00Z","oom_kills":1,"mem_limit_bytes":536870913}`
	cases := []struct {
		name    string
		content string
		summary string
		readErr error
		want    int
		wantErr bool
	}{
		{"a kill in the window", seatOOMKill, "gastown/capable OOM kills: 2, limit 512 Mi, on gt-abc12", nil, 1, false},
		{"a limit rounds up to the next Mi", rounded, "limit 513 Mi", nil, 1, false},
		{"no kill", `{"rig":"gastown","polecat":"capable","bead":"gt-abc12","ended_at":"2026-11-19T10:00:00Z","oom_kills":0}`, "", nil, 0, false},
		{"an unknown count alone", unknown, "", nil, 0, false},
		{"a row exactly 24 hours old", edge, "OOM kills: 1", nil, 1, false},
		{"an older row", older, "", nil, 0, false},
		{"a partial line", `{"rig":"gastown","polecat":"cap`, "", nil, 0, false},
		{"no seat", `{"bead":"gt-abc12","ended_at":"2026-11-19T10:00:00Z","oom_kills":1}`, "", nil, 0, false},
		{"no bead", `{"rig":"gastown","polecat":"capable","ended_at":"2026-11-19T10:00:00Z","oom_kills":1}`, "no recorded bead", nil, 1, false},
		{"the newest of two kill rows", newer + "\n" + prior, "1, no limit, on gt-new", nil, 1, false},
		{"a kill followed by a newer clean row", seatOOMKill + "\n" + clean, "", nil, 0, false},
		{"a kill followed by a newer unknown count", seatOOMKill + "\n" + unknown, "2, limit 512 Mi, on gt-abc12", nil, 1, false},
		{"a read error", "", "", errors.New("boom"), 0, true},
		{"a missing file", "", "", fs.ErrNotExist, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := seatOOMCollector{readFile: func(string) ([]byte, error) { return []byte(tc.content), tc.readErr }, now: func() time.Time { return seatOOMNow }}
			items, err := c.collect()
			if (err != nil) != tc.wantErr || len(items) != tc.want {
				t.Fatalf("collect = %d items, err %v; want %d items, error %v", len(items), err, tc.want, tc.wantErr)
			}
			if tc.want == 1 && (items[0].Key != "seat-oom:gastown/capable" || items[0].Kind != attention.KindSeatOOM ||
				items[0].Severity != attention.SeverityHigh || !strings.Contains(items[0].Summary, tc.summary)) {
				t.Errorf("item = %+v, want a high seat-oom item naming %s", items[0], tc.summary)
			}
		})
	}
}
