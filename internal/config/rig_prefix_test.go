package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfiguredRigPrefix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, rigsFile, wantPrefix string
		wantOK                     bool
	}{
		{"no rigs.json", "", "", false},
		{"corrupt rigs.json", "{not json", "", false},
		{"rig absent", `{"rigs":{"other":{"beads":{"prefix":"dv"}}}}`, "", false},
		{"rig without beads", `{"rigs":{"gastown":{}}}`, "", false},
		{"empty prefix", `{"rigs":{"gastown":{"beads":{"prefix":""}}}}`, "", false},
		{"configured prefix", `{"rigs":{"gastown":{"beads":{"prefix":"dv"}}}}`, "dv", true},
		{"trailing dash", `{"rigs":{"gastown":{"beads":{"prefix":"dv-"}}}}`, "dv", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tt.rigsFile != "" {
				mayorDir := filepath.Join(townRoot, "mayor")
				if err := os.MkdirAll(mayorDir, 0o755); err != nil {
					t.Fatalf("mkdir mayor: %v", err)
				}
				if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(tt.rigsFile), 0o644); err != nil {
					t.Fatalf("write rigs.json: %v", err)
				}
			}
			gotPrefix, gotOK := ConfiguredRigPrefix(townRoot, "gastown")
			if gotPrefix != tt.wantPrefix || gotOK != tt.wantOK {
				t.Errorf("ConfiguredRigPrefix(%q, gastown) = (%q, %v), want (%q, %v)", townRoot, gotPrefix, gotOK, tt.wantPrefix, tt.wantOK)
			}
		})
	}
}
