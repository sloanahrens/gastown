package cmd

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

func TestRunSeatCheckReport(t *testing.T) {
	t.Parallel()
	at := func(h, m int) time.Time { return time.Date(2026, 12, 12, h, m, 0, 0, time.UTC) }
	ready := func(submitted time.Time, gate string) string {
		return land.ReadyNoteMarker + "\nBranch: b\nHead: h\nTarget: main\nWorker: w\nSubmitted: " + submitted.Format(time.RFC3339) + "\n" + gate
	}
	gated := seatCheckBead{ID: "gt-a", Notes: ready(at(10, 0), "Gate: pass in 3m0s\n"), Closed: at(11, 0)}
	plain := seatCheckBead{ID: "gt-b", Notes: ready(at(10, 5), ""), Closed: at(11, 30)}
	late := seatCheckBead{ID: "gt-c", Notes: ready(at(10, 10), ""), Closed: at(12, 30)}
	unready := seatCheckBead{ID: "gt-d", Notes: "a comment with no marker\n", Closed: at(11, 45)}
	gatedRow := "before checked beads=1 submissions=1 review=0 gate-visible=0 gate-other=0 n<5 wall-mean=3.0m wall-p90=3.0m median-to-land=60.0m\n"
	tests := []struct {
		name  string
		beads []seatCheckBead
		err   error
		want  string
	}{
		{"three landed beads print the table and skipped 0", []seatCheckBead{gated, plain, late}, nil,
			"before unchecked beads=1 submissions=1 review=0 gate-visible=0 gate-other=0 n<5 median-to-land=85.0m\n" +
				gatedRow +
				"after unchecked beads=1 submissions=1 review=0 gate-visible=0 gate-other=0 n<5 median-to-land=140.0m\n" + "skipped 0\n"},
		{"a bead with no ready block is skipped and counted", []seatCheckBead{gated, unready}, nil, gatedRow + "skipped 1\n"},
		{"a listing error is returned and nothing is printed", nil, errors.New("bd unreachable"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			list := func(time.Time) ([]seatCheckBead, error) { return tt.beads, tt.err }
			var out strings.Builder
			err := runSeatCheckReport(list, at(9, 0), at(12, 0), &out)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v; want %v", err, tt.err)
			}
			if out.String() != tt.want {
				t.Errorf("output = %q; want %q", out.String(), tt.want)
			}
		})
	}
	t.Run("a failed write is returned", func(t *testing.T) {
		t.Parallel()
		list := func(time.Time) ([]seatCheckBead, error) { return []seatCheckBead{gated}, nil }
		err := runSeatCheckReport(list, at(9, 0), at(12, 0), failingWriter{})
		if err == nil || !strings.Contains(err.Error(), "broken pipe") {
			t.Fatalf("err = %v; want the write error", err)
		}
	})
}
