package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ledgerLines encodes entries as the rollback's ledger, one applyLedgerEntry per line, so the test writes the key spelling the code does.
func ledgerLines(t *testing.T, entries ...applyLedgerEntry) string {
	t.Helper()
	var b strings.Builder
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(string(line) + "\n")
	}
	return b.String()
}

// TestTownDeployerStepsNotUndone: NotUndone reports the names the last rollback ledger line holds and no earlier line, keeps a missing ledger quiet, and refuses an unreadable line or a path where a plan name belongs.
func TestTownDeployerStepsNotUndone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		planName  string
		ledger    string
		want      []string
		wantError string
	}{
		{name: "the last line's names are returned", planName: "plan",
			ledger: ledgerLines(t, applyLedgerEntry{NotUndone: []string{"ClusterRole/deployer-policy"}}), want: []string{"ClusterRole/deployer-policy"}},
		{name: "only the last line counts", planName: "plan",
			ledger: ledgerLines(t, applyLedgerEntry{NotUndone: []string{"ClusterRole/first"}}, applyLedgerEntry{})},
		{name: "no ledger reports nothing", planName: "plan"},
		{name: "a last line that is not JSON is an error", planName: "plan", ledger: "not json\n", wantError: "could not be read"},
		{name: "a plan name that is a path is refused", planName: "../x", wantError: "is not a plan directory name"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			if tc.ledger != "" {
				dir := filepath.Join(state, tc.planName)
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				writeReadFile(t, filepath.Join(dir, rollbackLedgerName), []byte(tc.ledger))
			}
			got, err := (&realSteps{state: state}).NotUndone(context.Background(), tc.planName)
			if !slices.Equal(got, tc.want) {
				t.Errorf("NotUndone names = %v, want %v (error %v)", got, tc.want, err)
			}
			if tc.wantError == "" {
				if err != nil {
					t.Errorf("NotUndone = %v, want no error", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Errorf("NotUndone error = %v, want one containing %q", err, tc.wantError)
			}
		})
	}
}
