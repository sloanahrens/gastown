package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSandboxRole(t *testing.T) {
	t.Parallel()
	const session = "gt-toast"
	record := func(t *testing.T, townRoot string, rec SandboxRecord) {
		t.Helper()
		if err := WriteSandboxRecord(townRoot, rec); err != nil {
			t.Fatalf("WriteSandboxRecord: %v", err)
		}
	}
	unreadable := func(t *testing.T, townRoot string) {
		dir := SandboxRegistryDir(townRoot)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, session+".json"), []byte("{"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, townRoot string)
		want   string
		wantOK bool
	}{
		{"recorded seat", func(t *testing.T, townRoot string) {
			record(t, townRoot, SandboxRecord{Session: session, Rig: "gastown", Polecat: "toast"})
		}, "gastown/polecats/toast", true},
		{"missing record", func(t *testing.T, townRoot string) {}, "", false},
		{"unreadable record", unreadable, "", false},
		{"empty rig", func(t *testing.T, townRoot string) {
			record(t, townRoot, SandboxRecord{Session: session, Polecat: "toast"})
		}, "", false},
		{"empty polecat", func(t *testing.T, townRoot string) {
			record(t, townRoot, SandboxRecord{Session: session, Rig: "gastown"})
		}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			tc.setup(t, townRoot)
			if got, ok := SandboxRole(townRoot, session); got != tc.want || ok != tc.wantOK {
				t.Errorf("SandboxRole = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
