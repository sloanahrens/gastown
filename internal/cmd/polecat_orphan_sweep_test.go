package cmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/util"
)

func TestOrphanSweepLines(t *testing.T) {
	t.Parallel()
	noServer := fmt.Errorf("sweeping orphaned processes: %w", util.ErrTmuxNoServer)
	otherErr := errors.New("reading process table: permission denied")
	tests := []struct {
		name    string
		results []util.ZombieCleanupResult
		err     error
		wantN   int
		want    []string
		notWant []string
	}{
		{
			name:    "no tmux server is a skip, not a failure",
			err:     noServer,
			wantN:   1,
			want:    []string{"skipped", "no tmux server", "no process was looked at"},
			notWant: []string{"failed"},
		},
		{
			name:  "any other error is a failed check",
			err:   otherErr,
			wantN: 1,
			want:  []string{"orphan cleanup check failed", otherErr.Error()},
		},
		{name: "no results and no error prints nothing", wantN: 0},
		{
			name:    "SIGTERM and SIGKILL count as cleaned up",
			results: []util.ZombieCleanupResult{{Signal: "SIGTERM"}, {Signal: "SIGKILL"}},
			wantN:   1,
			want:    []string{"cleaned up 2 orphaned process"},
		},
		{
			name:    "UNKILLABLE counts as survived SIGKILL",
			results: []util.ZombieCleanupResult{{Signal: "UNKILLABLE"}},
			wantN:   1,
			want:    []string{"1 process(es) survived SIGKILL"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := orphanSweepLines(tt.results, tt.err)
			if len(got) != tt.wantN {
				t.Fatalf("orphanSweepLines() returned %d lines %q, want %d", len(got), got, tt.wantN)
			}
			joined := strings.Join(got, "\n")
			for _, sub := range tt.want {
				if !strings.Contains(joined, sub) {
					t.Errorf("orphanSweepLines() = %q, missing %q", joined, sub)
				}
			}
			for _, sub := range tt.notWant {
				if strings.Contains(joined, sub) {
					t.Errorf("orphanSweepLines() = %q, contains %q, want it absent", joined, sub)
				}
			}
		})
	}
}
