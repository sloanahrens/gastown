package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config/configtest"
)

func TestLoadDaemonEnv_MissingFileReturnsEmptyMap(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	env, err := LoadDaemonEnv(townRoot)
	if err != nil {
		t.Fatalf("LoadDaemonEnv() error = %v", err)
	}
	if len(env) != 0 {
		t.Fatalf("LoadDaemonEnv() = %d entries, want empty", len(env))
	}
}

func TestLoadDaemonEnv_ParsesKeyValuePairs(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	settingsDir := filepath.Join(townRoot, "settings")
	if err := os.MkdirAll(settingsDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	content := "# comment line\n" +
		"\n" +
		"CMUX_CLAUDE_HOOKS_DISABLED=1\n" +
		"SDKROOT=/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk\n" +
		"DEVELOPER_DIR=/Library/Developer/CommandLineTools\n"
	if err := os.WriteFile(filepath.Join(settingsDir, "daemon.env"), []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	env, err := LoadDaemonEnv(townRoot)
	if err != nil {
		t.Fatalf("LoadDaemonEnv() error = %v", err)
	}

	want := map[string]string{
		"CMUX_CLAUDE_HOOKS_DISABLED": "1",
		"SDKROOT":                    "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk",
		"DEVELOPER_DIR":              "/Library/Developer/CommandLineTools",
	}
	if len(env) != len(want) {
		t.Fatalf("LoadDaemonEnv() = %d entries, want %d", len(env), len(want))
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("LoadDaemonEnv()[%q] = an unexpected value, want %q", k, v)
		}
	}
}

func TestLoadDaemonEnv_MissingEqualsIsError(t *testing.T) {
	t.Parallel()
	const marker = "secret-marker-4f9c2b"
	cases := []struct {
		name string
		line string
	}{
		{name: "marker on a line with no equals sign", line: "SDKROOT " + marker},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			path := DaemonEnvPath(townRoot)
			configtest.WriteDaemonEnv(t, townRoot, tc.line+"\n")

			_, err := LoadDaemonEnv(townRoot)
			if err == nil {
				t.Fatal("LoadDaemonEnv() error = nil, want error for malformed line")
			}
			msg := err.Error()
			if !strings.Contains(msg, path) || !strings.Contains(msg, "line 1") {
				t.Errorf("error does not name %q at line 1", path)
			}
			if strings.Contains(msg, marker) {
				t.Error("error contains the line's text, want only the location")
			}
		})
	}
}

func TestDaemonEnvPath(t *testing.T) {
	t.Parallel()
	got := DaemonEnvPath("/town")
	want := filepath.Join("/town", "settings", "daemon.env")
	if got != want {
		t.Errorf("DaemonEnvPath() = %q, want %q", got, want)
	}
}

func TestResolveDoltPassword(t *testing.T) {
	t.Parallel()
	ref := func(v string) *DoltThresholds { return &DoltThresholds{Password: &v} }
	noEnv := func(string) string { return "" }

	t.Run("unset yields no password", func(t *testing.T) {
		t.Parallel()
		if got := resolveDoltPassword(t.TempDir(), &DoltThresholds{}, noEnv); got != "" {
			t.Errorf("got %q, want empty", got)
		}
		if got := resolveDoltPassword(t.TempDir(), ref(""), noEnv); got != "" {
			t.Errorf("an empty setting got %q, want empty", got)
		}
	})

	t.Run("reference reads daemon.env", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		configtest.WriteDaemonEnv(t, townRoot, "GT_DOLT_PASSWORD=from-file\n")
		if got := resolveDoltPassword(townRoot, ref("${GT_DOLT_PASSWORD}"), noEnv); got != "from-file" {
			t.Errorf("got %q, want from-file", got)
		}
	})

	t.Run("name daemon.env lacks falls back to the process env", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		configtest.WriteDaemonEnv(t, townRoot, "OTHER=x\n")
		getenv := func(name string) string {
			if name == "GT_DOLT_PASSWORD" {
				return "from-process"
			}
			return ""
		}
		if got := resolveDoltPassword(townRoot, ref("${GT_DOLT_PASSWORD}"), getenv); got != "from-process" {
			t.Errorf("got %q, want from-process", got)
		}
	})

	t.Run("literal is used as it stands", func(t *testing.T) {
		t.Parallel()
		if got := resolveDoltPassword(t.TempDir(), ref("hunter2"), noEnv); got != "hunter2" {
			t.Errorf("got %q, want hunter2", got)
		}
	})
}
