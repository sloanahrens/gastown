package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

// composeCall is one docker call the fake runner received.
type composeCall struct {
	argv []string
	env  []string
}

// composeTestEnviron is the environment the fake deps hand the compose path. It
// is the only environment those calls inherit, so no test reads the host's.
var composeTestEnviron = []string{"GT_DOLT_IMAGE=dolt@sha256:" + strings.Repeat("b", 64)}

// fakeComposeDeps returns deps whose docker call records into calls and writes
// out to stdout, and whose backup root is a path under townRoot.
func fakeComposeDeps(townRoot string, calls *[]composeCall, out []byte, runErr error) doltComposeDeps {
	return doltComposeDeps{
		run: func(argv, env []string) ([]byte, error) {
			*calls = append(*calls, composeCall{argv: argv, env: env})
			return out, runErr
		},
		environ:    func() []string { return composeTestEnviron },
		out:        io.Discard,
		backupRoot: func() (string, error) { return filepath.Join(townRoot, "backups"), nil },
	}
}

// composeRef is a digest reference for an image, in the form the values file
// holds.
func composeRef(image string) string {
	return "registry.internal:5000/gt/" + image + "@sha256:" + strings.Repeat("a", 64)
}

// composeTown makes a town whose Dolt config file is in place, and whose values
// file names bd (when bd is non-empty) or has no bd key (when bd is empty). It
// returns the town root and the values file's path.
func composeTown(t *testing.T, bd string) string {
	t.Helper()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("log_level: warning\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := "daemon: " + composeRef("gastown-daemon") + "\n" +
		"polecat: " + composeRef("gastown-polecat") + "\n" +
		"commit: " + strings.Repeat("0", 40) + "\n"
	if bd != "" {
		values += "bd: " + bd + "\n"
	}
	writeComposeValues(t, townRoot, values)
	return townRoot
}

// writeComposeValues writes the values file under the town's gastown directory,
// where the compose path reads it.
func writeComposeValues(t *testing.T, townRoot, body string) {
	t.Helper()
	dir := filepath.Join(townRoot, "gastown", "deploy", "values")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "images.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// lastEnv returns the value env gives key. The last entry wins, as it does for a
// process environment.
func lastEnv(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// TestDoltComposeStartStop: with the compose unit selected, start and stop hand
// docker compose the gt-data project, the compose file, and the host paths the
// unit runs with, and nothing else changes the call.
func TestDoltComposeStartStop(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	file := filepath.Join(townRoot, "gastown", "deploy", "data", "docker-compose.yml")
	dataDir := filepath.Join(townRoot, ".dolt-data")

	tests := []struct {
		name string
		op   func(deps doltComposeDeps) error
		argv []string
	}{
		{
			name: "start",
			op:   func(deps doltComposeDeps) error { return doltComposeStart(townRoot, deps) },
			argv: []string{"docker", "compose", "-p", "gt-data", "-f", file, "up", "-d", "--wait", "--wait-timeout", "120"},
		},
		{
			name: "stop",
			op:   func(deps doltComposeDeps) error { return doltComposeStop(townRoot, deps) },
			argv: []string{"docker", "compose", "-p", "gt-data", "-f", file, "stop"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []composeCall
			if err := tt.op(fakeComposeDeps(townRoot, &calls, nil, nil)); err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
			if len(calls) != 1 {
				t.Fatalf("%s made %d docker calls, want 1", tt.name, len(calls))
			}
			if got := calls[0].argv; strings.Join(got, "\x00") != strings.Join(tt.argv, "\x00") {
				t.Errorf("%s argv = %q, want %q", tt.name, got, tt.argv)
			}
			for key, want := range map[string]string{
				"GT_DOLT_DATA":    dataDir,
				"GT_DOLT_CONFIG":  filepath.Join(dataDir, "config.yaml"),
				"GT_DOLT_BACKUPS": filepath.Join(townRoot, "backups"),
				"GT_DOLT_IMAGE":   "dolt@sha256:" + strings.Repeat("b", 64),
			} {
				if got, ok := lastEnv(calls[0].env, key); !ok || got != want {
					t.Errorf("%s env %s = %q (set %v), want %q", tt.name, key, got, ok, want)
				}
			}
			for _, key := range []string{"BD_IMAGE", "GT_BD_TOKEN_DIR"} {
				if got, ok := lastEnv(calls[0].env, key); ok {
					t.Errorf("%s env carries %s = %q, want neither", tt.name, key, got)
				}
			}
		})
	}
}

// TestDoltComposeStartPrintsNoBdImage: the start's success line names the unit
// and carries no bd image, since the unit starts only Dolt.
func TestDoltComposeStartPrintsNoBdImage(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	var calls []composeCall
	var out bytes.Buffer
	deps := fakeComposeDeps(townRoot, &calls, nil, nil)
	deps.out = &out
	if err := doltComposeStart(townRoot, deps); err != nil {
		t.Fatalf("doltComposeStart: %v", err)
	}
	got := out.String()
	if !strings.HasSuffix(got, "Dolt compose unit "+doltComposeProject+" is up\n") {
		t.Errorf("success line = %q, want it to name the unit %s as up", got, doltComposeProject)
	}
	if strings.Contains(got, "bd") {
		t.Errorf("success line = %q, want no bd image named", got)
	}
}

// TestDoltComposeStartReportsASuccessLineWriteFailure: a start whose success
// line cannot be written is an error, not a silent success.
func TestDoltComposeStartReportsASuccessLineWriteFailure(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	var calls []composeCall
	deps := fakeComposeDeps(townRoot, &calls, nil, nil)
	deps.out = composeFailingWriter{}
	err := doltComposeStart(townRoot, deps)
	if err == nil || !strings.Contains(err.Error(), "writing the start's success line") {
		t.Fatalf("doltComposeStart error = %v, want the success-line write failure", err)
	}
}

// TestDoltComposeNeedsValuesFile: a town with no values file makes the compose
// start refuse by name, and hands docker nothing.
func TestDoltComposeNeedsValuesFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T) string
		wantMsg string
	}{
		{
			name: "no values file",
			setup: func(t *testing.T) string {
				townRoot := composeTown(t, "")
				if err := os.Remove(filepath.Join(townRoot, "gastown", "deploy", "values", "images.yaml")); err != nil {
					t.Fatal(err)
				}
				return townRoot
			},
			wantMsg: "images.yaml",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			townRoot := tt.setup(t)
			var calls []composeCall
			err := doltComposeStart(townRoot, fakeComposeDeps(townRoot, &calls, nil, nil))
			if err == nil {
				t.Fatal("doltComposeStart succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not name %q", err, tt.wantMsg)
			}
			if len(calls) != 0 {
				t.Errorf("refused start still made %d docker calls, want 0", len(calls))
			}
		})
	}
}

// TestDoltComposeRefusesBdTagReference: a values file whose bd line names a tag
// rather than a digest refuses the start before docker runs. The values file is
// parsed whole, so a bd line that is not a digest reference is refused even
// though the unit starts no bd service.
func TestDoltComposeRefusesBdTagReference(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, "registry.internal:5000/gt/gastown-bd:latest")
	var calls []composeCall
	err := doltComposeStart(townRoot, fakeComposeDeps(townRoot, &calls, nil, nil))
	if !errors.Is(err, imagevalues.ErrBdNotDigest) {
		t.Fatalf("doltComposeStart error = %v, want ErrBdNotDigest for a tag reference", err)
	}
	if len(calls) != 0 {
		t.Errorf("refused start still made %d docker calls, want 0", len(calls))
	}
}

// TestDoltComposeRefusesWithoutConfigFile: compose would bind-mount a missing
// Dolt config into the container as a directory, so the start refuses first.
func TestDoltComposeRefusesWithoutConfigFile(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	if err := os.Remove(filepath.Join(townRoot, ".dolt-data", "config.yaml")); err != nil {
		t.Fatal(err)
	}
	var calls []composeCall
	err := doltComposeStart(townRoot, fakeComposeDeps(townRoot, &calls, nil, nil))
	if err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("doltComposeStart error = %v, want a refusal naming config.yaml", err)
	}
	if len(calls) != 0 {
		t.Errorf("refused start still made %d docker calls, want 0", len(calls))
	}
}

// TestDoltComposeRefusesWhilePaused: a Dolt pause marker that holds stops the
// compose start, as it stops the single-container start.
func TestDoltComposeRefusesWhilePaused(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	now := time.Now()
	if err := doltpause.Write(townRoot, doltpause.Marker{
		Actor:  "overseer",
		Reason: "test",
		Since:  now,
		Until:  now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	var calls []composeCall
	err := doltComposeStart(townRoot, fakeComposeDeps(townRoot, &calls, nil, nil))
	if err == nil {
		t.Fatal("doltComposeStart succeeded under a pause marker, want a refusal")
	}
	if len(calls) != 0 {
		t.Errorf("paused start still made %d docker calls, want 0", len(calls))
	}
}

// TestDoltComposeSurfacesDockerFailure: a docker call that fails is the start's
// error, named by the call, with its exit status.
func TestDoltComposeSurfacesDockerFailure(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	var calls []composeCall
	dockerErr := errors.New("docker exited with status 1")
	err := doltComposeStart(townRoot, fakeComposeDeps(townRoot, &calls, nil, dockerErr))
	if err == nil || !strings.Contains(err.Error(), "docker compose up") {
		t.Fatalf("doltComposeStart error = %v, want the docker compose up failure", err)
	}
}

// TestDoltComposeStatusPrintsServices: status writes the unit's services as
// docker compose ps reports them.
func TestDoltComposeStatusPrintsServices(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	var calls []composeCall
	ps := []byte("dolt running healthy\nbd running healthy\n")
	var w bytes.Buffer
	if err := doltComposeStatus(townRoot, fakeComposeDeps(townRoot, &calls, ps, nil), &w); err != nil {
		t.Fatalf("doltComposeStatus: %v", err)
	}
	if len(calls) != 1 || !composeArgvHas(calls[0].argv, "ps") {
		t.Fatalf("status made calls %q, want one docker compose ps", calls)
	}
	if !strings.Contains(w.String(), "dolt running healthy") {
		t.Errorf("status output %q does not carry the services", w.String())
	}
}

// TestDoltComposeStatusRefusesEmptyServiceList: a unit whose docker compose ps
// lists no services has no state to report. Status refuses by name, rather than
// printing an empty list and exiting 0. A listing of only whitespace is no
// services either.
func TestDoltComposeStatusRefusesEmptyServiceList(t *testing.T) {
	t.Parallel()
	for _, listing := range []string{"", "\n", " \t\n  \n"} {
		townRoot := composeTown(t, composeRef("gastown-bd"))
		var calls []composeCall
		var w bytes.Buffer
		err := doltComposeStatus(townRoot, fakeComposeDeps(townRoot, &calls, []byte(listing), nil), &w)
		if err == nil || !strings.Contains(err.Error(), "lists no services") {
			t.Fatalf("doltComposeStatus(listing %q) error = %v, want a refusal that names the empty service list", listing, err)
		}
		if w.Len() != 0 {
			t.Errorf("doltComposeStatus(listing %q) refused but still wrote %q, want nothing", listing, w.String())
		}
	}
}

// TestComposeUnitRequestedRefusesUnregisteredFlag: a command with no
// --compose-unit flag cannot say whether the compose unit was asked for, so the
// read is an error rather than an unset flag.
func TestComposeUnitRequestedRefusesUnregisteredFlag(t *testing.T) {
	t.Parallel()
	_, err := composeUnitRequested(&cobra.Command{Use: "dolt"})
	if err == nil || !strings.Contains(err.Error(), "--compose-unit") {
		t.Fatalf("composeUnitRequested error = %v, want a refusal that names --compose-unit", err)
	}
}

// TestDoltFlagUnregisteredRefuses: start, stop and status on a command with no
// --compose-unit flag refuse by name, before the town is looked up, rather than
// running the default path as if the flag were unset.
func TestDoltFlagUnregisteredRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		run  func(cmd *cobra.Command) error
	}{
		{"start", func(cmd *cobra.Command) error { return runDoltStart(cmd, nil) }},
		{"stop", func(cmd *cobra.Command) error { return runDoltStop(cmd, nil) }},
		{"status", func(cmd *cobra.Command) error { return runDoltStatus(cmd, nil) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := c.run(&cobra.Command{Use: "dolt " + c.name})
			if err == nil || !strings.Contains(err.Error(), "--compose-unit") {
				t.Fatalf("gt dolt %s on a command without --compose-unit: error = %v, want a refusal that names the flag", c.name, err)
			}
		})
	}
}

// TestComposeUnitRequestedReadsTheFlag: a command that registered the flag says
// whether it was set; unset is the default path.
func TestComposeUnitRequestedReadsTheFlag(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{"unset", nil, false},
		{"set", []string{"--compose-unit"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{Use: "dolt"}
			addComposeUnitFlag(cmd)
			if err := cmd.Flags().Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			got, err := composeUnitRequested(cmd)
			if err != nil || got != tt.want {
				t.Fatalf("composeUnitRequested(%v) = %v, %v, want %v", tt.args, got, err, tt.want)
			}
		})
	}
}

// TestDoltRouteSelectsUnit: start and stop route to the compose unit only when
// it was asked for. Set, they hand docker compose the unit's call; unset, they
// report not handled and run no docker call, so the caller takes the
// single-container path.
func TestDoltRouteSelectsUnit(t *testing.T) {
	t.Parallel()
	routes := []struct {
		name  string
		route func(townRoot string, compose bool, deps doltComposeDeps) (bool, error)
	}{
		{"start", doltStartRoute},
		{"stop", doltStopRoute},
	}
	for _, r := range routes {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			townRoot := composeTown(t, composeRef("gastown-bd"))

			var calls []composeCall
			handled, err := r.route(townRoot, true, fakeComposeDeps(townRoot, &calls, nil, nil))
			if err != nil || !handled || len(calls) != 1 || !composeArgvHas(calls[0].argv, "gt-data") {
				t.Fatalf("%s with the compose unit: handled=%v err=%v calls=%v, want handled with one gt-data docker call", r.name, handled, err, calls)
			}

			calls = nil
			handled, err = r.route(townRoot, false, fakeComposeDeps(townRoot, &calls, nil, nil))
			if err != nil || handled || len(calls) != 0 {
				t.Fatalf("%s without the compose unit: handled=%v err=%v calls=%v, want not handled and no docker call", r.name, handled, err, calls)
			}
		})
	}
}

// TestDoltStatusRoutesToUnit: with composeUnit set the status is the compose
// unit's, listing its services through the reads' deps.
func TestDoltStatusRoutesToUnit(t *testing.T) {
	t.Parallel()
	townRoot := composeTown(t, composeRef("gastown-bd"))
	var calls []composeCall
	reads := doltStatusReads{
		townRoot:    func() (string, error) { return townRoot, nil },
		composeUnit: true,
		composeDeps: fakeComposeDeps(townRoot, &calls, []byte("dolt running healthy\n"), nil),
	}
	var w bytes.Buffer
	if err := runDoltStatusWith(&w, reads); err != nil {
		t.Fatalf("runDoltStatusWith: %v", err)
	}
	if len(calls) != 1 || !composeArgvHas(calls[0].argv, "gt-data") || !strings.Contains(w.String(), "dolt running healthy") {
		t.Fatalf("status with the compose unit: calls=%v output=%q, want one gt-data call and its listing", calls, w.String())
	}
}

// composeArgvHas reports whether argv holds arg as one element.
func composeArgvHas(argv []string, arg string) bool {
	for _, a := range argv {
		if a == arg {
			return true
		}
	}
	return false
}
