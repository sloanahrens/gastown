package squashrehearsal

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseConfig checks the defaults ParseConfig returns and every
// value it refuses: each row appends one bad argument to a valid command line.
func TestSquashRehearseConfig(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "record.json")
	valid := []string{"--addr", "127.0.0.1:3308", "--database", "rehearsal_1", "--token", "abcdefgh12345678", "--record", record}
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		cfg, err := ParseConfig(valid, new(bytes.Buffer))
		if err != nil {
			t.Fatalf("ParseConfig(valid) = %v, want nil", err)
		}
		want := Config{Target: Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: "abcdefgh12345678"}, KeepDays: 7, MaxRuntime: 2 * time.Hour, RecordPath: record}
		if cfg != want {
			t.Fatalf("ParseConfig(valid) = %+v, want %+v", cfg, want)
		}
	})
	t.Run("bd flags", func(t *testing.T) {
		t.Parallel()
		bd := filepath.Join(t.TempDir(), "bd")
		work := filepath.Join(t.TempDir(), "work")
		args := append(append([]string{}, valid...), "--bd", bd, "--bd-workspace", work)
		cfg, err := ParseConfig(args, new(bytes.Buffer))
		if err != nil {
			t.Fatalf("ParseConfig(valid+bd flags) = %v, want nil", err)
		}
		if cfg.BD != bd || cfg.BDWorkspace != work {
			t.Fatalf("BD=%q BDWorkspace=%q, want %q and %q", cfg.BD, cfg.BDWorkspace, bd, work)
		}
	})
	cases := []struct{ name, arg, wantErr string }{
		{"parse error", "--keep-days=nope", "invalid value"},
		{"positional", "extra", "unexpected positional argument"},
		{"keep-days zero", "--keep-days=0", "keep-days 0 is below 1"},
		{"max-runtime zero", "--max-runtime=0s", "is not above 0"},
		{"record empty", "--record=", "is not an absolute path"},
		{"record relative", "--record=out.json", "is not an absolute path"},
		{"bd relative", "--bd=bd", `bd "bd" is not an absolute path`},
		{"bd-workspace relative", "--bd-workspace=work", `bd-workspace "work" is not an absolute path`},
		{"live target", "--addr=127.0.0.1:3307", "is the live server's port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := append(append([]string{}, valid...), tc.arg)
			if _, err := ParseConfig(args, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ParseConfig(%v) = %v, want error containing %q", args, err, tc.wantErr)
			}
		})
	}
}
