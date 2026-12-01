package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// postLandIntegrationSettingsTestWrite writes a rig's settings/config.json body.
func postLandIntegrationSettingsTestWrite(t *testing.T, rigPath, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPostLandIntegrationStatusContextErrRows: a missing file or an unset key is
// "" with no error; an invalid or unreadable file is an error.
func TestPostLandIntegrationStatusContextErrRows(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, body, want string
		broken, wantErr  bool
	}{
		{name: "set", body: `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":" ci / integration (push) "}}`, want: "ci / integration (push)"},
		{name: "unset", body: `{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`},
		{name: "no merge queue block", body: `{"type":"rig-settings","version":1}`},
		{name: "missing file"},
		{name: "invalid JSON", body: `{"merge_queue":`, wantErr: true},
		{name: "unreadable file", broken: true, wantErr: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rigPath := t.TempDir()
			switch {
			case row.broken:
				// A directory where the settings file belongs: reading it fails, and not as not-found.
				if err := os.MkdirAll(filepath.Join(rigPath, "settings", "config.json"), 0o755); err != nil {
					t.Fatal(err)
				}
			case row.body != "":
				postLandIntegrationSettingsTestWrite(t, rigPath, row.body)
			}
			got, err := rigPostLandIntegrationStatusContextErr(rigPath)
			if (err != nil) != row.wantErr || got != row.want {
				t.Fatalf("got (%q, %v), want (%q, error %v)", got, err, row.want, row.wantErr)
			}
		})
	}
}

// TestPostLandIntegrationStatusContextFuncLogsEachErrorOnce: the reader returns
// "" while the file is broken and logs each distinct error once across reads.
func TestPostLandIntegrationStatusContextFuncLogsEachErrorOnce(t *testing.T) {
	t.Parallel()
	rigPath := t.TempDir()
	var logs []string
	read := postLandIntegrationStatusContextFunc("gastown", rigPath, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	expect := func(want string, logged int) {
		t.Helper()
		if got := read(); got != want || len(logs) != logged {
			t.Fatalf("read %q with %d log lines, want %q with %d: %q", got, len(logs), want, logged, logs)
		}
	}
	file := filepath.Join(rigPath, "settings", "config.json")
	if err := os.MkdirAll(file, 0o755); err != nil {
		t.Fatal(err)
	}
	expect("", 1)
	expect("", 1)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	postLandIntegrationSettingsTestWrite(t, rigPath, `{"merge_queue":`)
	expect("", 2)
	expect("", 2)
	postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":"ci / integration (push)"}}`)
	expect("ci / integration (push)", 2)
}

// TestPostLandIntegrationStatePathBesideRedMainStatePath: the state file sits in
// RedMainStatePath's directory and is no rig's red-main file.
func TestPostLandIntegrationStatePathBesideRedMainStatePath(t *testing.T) {
	t.Parallel()
	const town = "/town"
	rigs := []string{"gastown", "x", "x.integration"}
	for _, rig := range rigs {
		state := PostLandIntegrationStatePath(town, rig)
		if filepath.Dir(state) != filepath.Dir(RedMainStatePath(town, rig)) {
			t.Fatalf("rig %s: state %s is not beside %s", rig, state, RedMainStatePath(town, rig))
		}
		for _, other := range rigs {
			if state == RedMainStatePath(town, other) {
				t.Fatalf("rig %s: state %s equals the red-main file of rig %s", rig, state, other)
			}
		}
	}
}
