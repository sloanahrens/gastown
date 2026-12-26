package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// eventsJournalTown builds a town with hq and the named rigs, each with a
// store directory, and returns the town root and the stores' beads dirs.
func eventsJournalTown(t *testing.T, rigs ...string) (town string, dirs map[string]string) {
	t.Helper()
	town = t.TempDir()
	writeRigsFixture(t, town, rigs...)
	dirs = map[string]string{"hq": filepath.Join(town, ".beads")}
	for _, r := range rigs {
		dirs[r] = filepath.Join(town, r, "mayor", "rig", ".beads")
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return town, dirs
}

// TestEventsJournalCheck: a town with one store on, one off and one never set
// warns and names the on store and the two off stores in the details; a town
// with none on passes. bd is asked with gastown's own override removed and
// BEADS_DIR pinned to the store (gt-7iwy0.7).
func TestEventsJournalCheck(t *testing.T) {
	t.Parallel()
	town, dirs := eventsJournalTown(t, "alpha", "beta")

	bd := newFakeBD()
	check := NewEventsJournalCheck()
	check.environ = func() []string { return []string{"BD_EVENTS_JOURNAL=1", "BEADS_DIR=/elsewhere"} }
	_ = bd.db(filepath.Dir(dirs["hq"])).ConfigSet("events-journal", "true")
	_ = bd.db(filepath.Dir(dirs["alpha"])).ConfigSet("events-journal", "false")
	// beta never set: bd's default is off.

	res := check.Run(bd.ctx(town))
	if res.Status != StatusWarning {
		t.Fatalf("status = %v, want warning: %+v", res.Status, res)
	}
	if !strings.Contains(res.FixHint, "gt doctor fix events-journal") {
		t.Errorf("FixHint = %q, want gt doctor fix events-journal", res.FixHint)
	}
	if !strings.Contains(res.Message, "on in 1 of 3 store(s)") {
		t.Errorf("message = %q, want the count of stores on", res.Message)
	}
	joined := strings.Join(res.Details, "\n")
	if !strings.Contains(joined, "alpha: events-journal is off") {
		t.Errorf("details = %q, want alpha named as off", joined)
	}
	if !strings.Contains(joined, "beta: events-journal is not set") {
		t.Errorf("details = %q, want beta named as never set", joined)
	}
	if !strings.Contains(joined, "hq: events-journal is on") {
		t.Errorf("details = %q, want the on store hq named", joined)
	}
	for _, o := range bd.opened() {
		env := strings.Join(o.env, " ")
		if strings.Contains(env, "BD_EVENTS_JOURNAL") || !strings.Contains(env, "BEADS_DIR="+filepath.Join(o.dir, ".beads")) {
			t.Errorf("bd in %s ran with env %v", o.dir, o.env)
		}
	}

	// A town whose stores are all off or unset passes.
	cleanTown, cleanDirs := eventsJournalTown(t, "gamma")
	cleanBD := newFakeBD()
	_ = cleanBD.db(filepath.Dir(cleanDirs["hq"])).ConfigSet("events-journal", "false")
	ok := NewEventsJournalCheck().Run(cleanBD.ctx(cleanTown))
	if ok.Status != StatusOK {
		t.Fatalf("status with none on = %v, want ok: %+v", ok.Status, ok)
	}
	if !strings.Contains(ok.Message, "on in 0 of 2 store(s)") {
		t.Errorf("message = %q, want no stores on", ok.Message)
	}
}

// TestEventsJournalCheckUnreadable: a store whose setting cannot be read fails
// the check by name with bd's output, and is not reported as off. A store
// that is off is still reported as state, not as a failure.
func TestEventsJournalCheckUnreadable(t *testing.T) {
	t.Parallel()
	town, dirs := eventsJournalTown(t, "alpha")

	bd := newFakeBD()
	check := NewEventsJournalCheck()
	_ = bd.db(filepath.Dir(dirs["hq"])).ConfigSet("events-journal", "false")
	bd.db(filepath.Dir(dirs["alpha"])).FailWith("config get events-journal", errors.New("database not found"))

	res := check.Run(bd.ctx(town))
	if res.Status != StatusError {
		t.Fatalf("status = %v, want error: %+v", res.Status, res)
	}
	if !strings.Contains(res.Message, "in 1 store(s)") {
		t.Errorf("message = %q, want one unreadable store", res.Message)
	}
	joined := strings.Join(res.Details, "\n")
	if !strings.Contains(joined, "alpha: cannot read events-journal: database not found") {
		t.Errorf("details = %q, want alpha named with bd's output", joined)
	}
	if strings.Contains(joined, "alpha: events-journal is off") {
		t.Errorf("details = %q, want the unreadable store not reported as off", joined)
	}
	if !strings.Contains(joined, "hq: events-journal is off") {
		t.Errorf("details = %q, want hq's off state still reported", joined)
	}
}

// TestEventsJournalCheckUnloadableRegistry: an unreadable rigs registry is an
// error, never an empty set of stores that passes.
func TestEventsJournalCheckUnloadableRegistry(t *testing.T) {
	t.Parallel()
	bd := newFakeBD()
	res := NewEventsJournalCheck().Run(bd.ctx(t.TempDir()))
	if res.Status != StatusError {
		t.Fatalf("status = %v, want error: %+v", res.Status, res)
	}
	if res.Message != "Could not load rigs registry" {
		t.Errorf("message = %q", res.Message)
	}
}

func storeConfig(t *testing.T, dir, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readStoreConfig(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestEventsJournalFix: the fix rewrites only the events-journal line of an on
// store's config.yaml, keeps its mode and every other byte, leaves off and
// unset stores' files byte for byte unchanged, and makes no bd ConfigSet.
func TestEventsJournalFix(t *testing.T) {
	t.Parallel()
	town, dirs := eventsJournalTown(t, "alpha", "beta")
	bd := newFakeBD()
	check := NewEventsJournalCheck()
	check.environ = func() []string { return nil }
	if !check.CanFix() {
		t.Fatal("events-journal check must embed FixableCheck")
	}

	const (
		onFile    = "# store settings\nissue-prefix: gt\nevents-journal: true\ndolt.port: 3307\n"
		wantOn    = "# store settings\nissue-prefix: gt\nevents-journal: false\ndolt.port: 3307\n"
		offFile   = "issue-prefix: alpha\nevents-journal: false\n"
		unsetFile = "issue-prefix: beta\n"
	)
	storeConfig(t, dirs["hq"], onFile, 0o640)
	_ = bd.db(filepath.Dir(dirs["hq"])).ConfigSet("events-journal", "true")
	storeConfig(t, dirs["alpha"], offFile, 0o600)
	_ = bd.db(filepath.Dir(dirs["alpha"])).ConfigSet("events-journal", "false")
	storeConfig(t, dirs["beta"], unsetFile, 0o644)

	if err := check.Fix(bd.ctx(town)); err != nil {
		t.Fatalf("Fix: %v", err)
	}
	if got := readStoreConfig(t, dirs["hq"]); got != wantOn {
		t.Errorf("hq config after Fix =\n%s\nwant\n%s", got, wantOn)
	}
	if info, err := os.Stat(filepath.Join(dirs["hq"], "config.yaml")); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o640 {
		t.Errorf("hq config mode = %v, want 0640 kept", info.Mode().Perm())
	}
	for name, want := range map[string]string{"alpha": offFile, "beta": unsetFile} {
		if got := readStoreConfig(t, dirs[name]); got != want {
			t.Errorf("%s config changed:\n%s\nwant\n%s", name, got, want)
		}
	}
	// The fake still reports on: no ConfigSet was recorded against it.
	if v, err := bd.db(filepath.Dir(dirs["hq"])).ConfigGet("events-journal"); err != nil || v != "true" {
		t.Errorf("fake events-journal after Fix = %q (err %v), want \"true\" untouched by ConfigSet", v, err)
	}
}

// TestEventsJournalFixRefuses: every refusal leaves the store's file unchanged
// and names the store, and Fix goes on to switch the other on store off.
func TestEventsJournalFixRefuses(t *testing.T) {
	t.Parallel()
	const on = "events-journal: true\n"
	for _, tt := range []struct {
		name, wantErr, wantStore, hq    string
		registryGone, bdFail, writeFail bool
	}{
		{name: "registry does not load", wantErr: "rigs registry", hq: on, registryGone: true},
		{name: "bd cannot read the setting", wantErr: "database not found", wantStore: "hq", hq: on, bdFail: true},
		{name: "file cannot be read", wantErr: "config.yaml", wantStore: "hq"},
		{name: "no on line", wantErr: "no top-level events-journal on line", wantStore: "hq", hq: "events-journal: false\n"},
		{name: "write fails", wantErr: "disk full", wantStore: "hq", hq: on, writeFail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town, dirs := eventsJournalTown(t, "beta")
			bd := newFakeBD()
			check := NewEventsJournalCheck()
			check.environ = func() []string { return nil }
			storeConfig(t, dirs["beta"], on, 0o644)
			_ = bd.db(filepath.Dir(dirs["beta"])).ConfigSet("events-journal", "true")
			hqPath := filepath.Join(dirs["hq"], "config.yaml")
			if tt.hq != "" {
				storeConfig(t, dirs["hq"], tt.hq, 0o644)
			}
			_ = bd.db(filepath.Dir(dirs["hq"])).ConfigSet("events-journal", "true")
			if tt.registryGone {
				if err := os.Remove(filepath.Join(town, "mayor", "rigs.json")); err != nil {
					t.Fatal(err)
				}
			}
			if tt.bdFail {
				bd.db(filepath.Dir(dirs["hq"])).FailWith("config get events-journal", errors.New("database not found"))
			}
			if tt.writeFail {
				check.write = func(path string, data []byte, perm os.FileMode) error {
					if path == hqPath {
						return errors.New("disk full")
					}
					return atomicfile.WriteFile(path, data, perm)
				}
			}

			err := check.Fix(bd.ctx(town))
			if err == nil {
				t.Fatal("Fix succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), tt.wantErr) || (tt.wantStore != "" && !strings.Contains(err.Error(), tt.wantStore)) {
				t.Errorf("error = %v, want %q naming store %q", err, tt.wantErr, tt.wantStore)
			}

			got, readErr := os.ReadFile(hqPath)
			if tt.hq == "" {
				if !os.IsNotExist(readErr) {
					t.Errorf("hq config = %q (err %v), want it still absent", got, readErr)
				}
			} else if readErr != nil || string(got) != tt.hq {
				t.Errorf("hq config = %q (err %v), want unchanged %q", got, readErr, tt.hq)
			}
			if tt.wantStore != "" {
				if got := readStoreConfig(t, dirs["beta"]); got != "events-journal: false\n" {
					t.Errorf("beta config = %q, want it switched off despite hq's refusal", got)
				}
			}
		})
	}
}
