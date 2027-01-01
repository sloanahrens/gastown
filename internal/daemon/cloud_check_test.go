package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// cloudCheckNow is a fixed instant: every case that does not move the clock
// reads the same time, so an interval comparison is the only thing under test.
var cloudCheckNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// cloudCheckCall is one check the patrol ran: the program, its arguments and the
// extra environment entries.
type cloudCheckCall struct {
	name string
	args []string
	env  []string
}

// cloudCheckFakes are the patrol's injected clock, runner, key lookup and the
// state the test reads back.
type cloudCheckFakes struct {
	now   time.Time
	calls []cloudCheckCall
	// statusBody is what the fake binary writes through --json; empty writes a
	// healthy report stamped with the fake clock.
	statusBody string
	// noStatus makes the next run write no status at all, as a run that exits 0
	// without reaching its report does.
	noStatus bool
	// err is what the next run returns.
	err error
	// source is the ledger the staleness check reads; sourceErr fails the open.
	source         cloudledger.Source
	sourceErr      error
	deliverErr     error // makes the escalate and clear seams fail
	escalations    []string
	escalationKeys []string
	clears         []string
	// releasesDir is the release ledgers the town settings name; a test writes
	// an app's ledger here to drive the off-apps refresh.
	releasesDir string
}

func escalationKeys(rec *notifyfake.Recorder) []string {
	var keys []string
	for _, c := range rec.Escalations() {
		keys = append(keys, c.Escalation.Fingerprint)
	}
	return keys
}

// cloudCheckTestDaemon builds a daemon whose patrol runs inline, on the fake
// clock, with the given key lookup and stat.
func cloudCheckTestDaemon(t *testing.T, cfg *DaemonPatrolConfig, keyFile func(*agentconfig.CloudCheckConfig) string, stat func(string) (fs.FileInfo, error)) (*Daemon, *bytes.Buffer, *cloudCheckFakes) {
	t.Helper()
	townRoot := t.TempDir()
	f := &cloudCheckFakes{now: cloudCheckNow, releasesDir: t.TempDir(), source: fakeCloudLedgerSource{err: cloudledger.ErrNotConfigured}}
	// The cloud source is a ledger directory the test owns, never the host's.
	writeJSONFile(t, agentconfig.TownSettingsPath(townRoot), map[string]any{
		"type": "town-settings", "version": 1,
		"cloud": map[string]any{"source": f.releasesDir},
	})
	var buf bytes.Buffer
	d := &Daemon{
		config:       &Config{TownRoot: townRoot},
		logger:       log.New(&buf, "", 0),
		patrolConfig: cfg,
	}
	d.cloudCheck.now = func() time.Time { return f.now }
	d.cloudCheck.run = func(_ context.Context, name string, args, env []string) error {
		f.calls = append(f.calls, cloudCheckCall{name: name, args: slices.Clone(args), env: slices.Clone(env)})
		// The real binary writes the status through --json; the fake does the
		// same, so a tick's output is the file a reader would see.
		if i := slices.Index(args, cloudCheckJSONArg); i >= 0 && i+1 < len(args) && !f.noStatus {
			path := args[i+1]
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("making the status directory: %v", err)
			}
			body := f.statusBody
			if body == "" {
				body = fmt.Sprintf(`{"at":%d,"ok":1,"warnings":0,"failed":0,"items":[],"sections":[%q]}`, f.now.Unix(), cloudCheckWorkflowDriftSection)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("writing the status: %v", err)
			}
			// The file's mtime is the fake clock's, so each run's write leaves a
			// known mtime that moves with the clock, and the test does not depend
			// on the host's timestamp resolution.
			if err := os.Chtimes(path, f.now, f.now); err != nil {
				t.Fatalf("stamping the status: %v", err)
			}
		}
		return f.err
	}
	d.cloudCheck.stat = stat
	d.cloudCheck.keyFile = keyFile
	// The token directory is the test's own, never the host's.
	d.cloudCheck.tokenDir = func() (string, error) { return t.TempDir(), nil }
	d.cloudCheck.dispatch = func(fn func()) { fn() }
	d.cloudCheck.escalate = func(key, message string) error {
		f.escalationKeys = append(f.escalationKeys, key)
		f.escalations = append(f.escalations, message)
		return f.deliverErr
	}
	d.cloudCheck.clear = func(key string) error {
		f.clears = append(f.clears, key)
		return f.deliverErr
	}
	d.cloudCheck.source = func() (cloudledger.Source, error) { return f.source, f.sourceErr }
	return d, &buf, f
}

// cloudCheckConfig is a cloud_check block with the given fields; empty ones are
// left for the patrol's own defaults.
func cloudCheckConfig(enabled bool, interval, command, keyFile string) *DaemonPatrolConfig {
	return &DaemonPatrolConfig{
		Type:    "daemon-patrol-config",
		Version: 1,
		Patrols: &PatrolsConfig{
			CloudCheck: &agentconfig.CloudCheckConfig{Enabled: enabled, Interval: interval, Command: command, KeyFile: keyFile},
		},
	}
}

// cloudCheckPresentKey is a key lookup that always finds the file, so a case can
// test the run itself without a real key.
func cloudCheckPresentKey() (string, func(string) (fs.FileInfo, error)) {
	return "/keys/gcp-key", func(string) (fs.FileInfo, error) { return nil, nil }
}

// TestCloudCheckLedger: the pass reads the ledger once, whatever the run's
// result: a stale heartbeat raises one item under cloud_check:ledger_stale, a
// fresh one clears it, and no failure turns a stale ledger into a clear.
func TestCloudCheckLedger(t *testing.T) {
	t.Parallel()
	readErr := errors.New("connection refused")
	sourceErr := errors.New("reading town settings")
	refused := errors.New("refused")
	cases := []struct {
		name       string
		source     cloudledger.Source
		sourceErr  error
		runErr     error
		deliverErr error
		wantRaise  string // the line the item must name; "" means no item
		wantClear  bool
	}{
		{"stale heartbeat raises the item", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-2 * time.Hour)}, nil, nil, nil, "2h0m0s old", false},
		{"fresh heartbeat clears it", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-10 * time.Minute)}, nil, nil, nil, "", true},
		{"a failing run still raises a stale ledger", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-2 * time.Hour)}, nil, cloudCheckExitErr(1), nil, "2h0m0s old", false},
		{"a failing run still clears a fresh ledger", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-10 * time.Minute)}, nil, cloudCheckExitErr(1), nil, "", true},
		{"an unconfigured read does neither", fakeCloudLedgerSource{err: cloudledger.ErrNotConfigured}, nil, nil, nil, "", false},
		{"a failed source raises the item", nil, sourceErr, nil, nil, sourceErr.Error(), false},
		{"a failed read raises the item", fakeCloudLedgerSource{err: readErr}, nil, nil, nil, readErr.Error(), false},
		{"a failed escalate is logged", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-2 * time.Hour)}, nil, nil, refused, "2h0m0s old", false},
		{"a failed clear is logged", fakeCloudLedgerSource{heartbeat: cloudCheckNow.Add(-10 * time.Minute)}, nil, nil, refused, "", true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, stat := cloudCheckPresentKey()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
				func(*agentconfig.CloudCheckConfig) string { return key }, stat)
			f.source, f.sourceErr, f.err = tt.source, tt.sourceErr, tt.runErr
			f.deliverErr = tt.deliverErr
			d.runCloudCheckPatrol()

			var raised []string
			for i, k := range f.escalationKeys {
				if k == cloudCheckLedgerAlertKey {
					raised = append(raised, f.escalations[i])
				}
			}
			if (len(raised) != 0) != (tt.wantRaise != "") ||
				(tt.wantRaise != "" && (len(raised) != 1 || !strings.Contains(raised[0], tt.wantRaise))) {
				t.Errorf("ledger escalations = %q, want one naming %q (none when empty)", raised, tt.wantRaise)
			}
			if clear := slices.Contains(f.clears, cloudCheckLedgerAlertKey); clear != tt.wantClear {
				t.Errorf("cleared the ledger item = %v, want %v; clears = %q", clear, tt.wantClear, f.clears)
			}
			if tt.deliverErr != nil && !strings.Contains(logs.String(), cloudCheckLedgerAlertKey) {
				t.Errorf("log = %q, want the failed delivery named", logs.String())
			}
		})
	}
}

// TestCloudCheckRunsEachTickWithTheKeyAndRewritesTheStatus: two ticks run the
// binary with the key path from the setting and the status path the dashboard
// reads, and each run's output replaces the status file.
func TestCloudCheckRunsEachTickWithTheKeyAndRewritesTheStatus(t *testing.T) {
	t.Parallel()
	const command = "/usr/local/bin/cloudcheck"
	key, stat := cloudCheckPresentKey()
	d, _, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", command, key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	status := cloudCheckStatusPath(d.config.TownRoot)

	for i := 1; i <= 2; i++ {
		if i > 1 {
			// The ticker fires one interval after the previous run ended.
			f.now = f.now.Add(10 * time.Minute)
		}
		f.statusBody = fmt.Sprintf(`{"at":%d,"ok":%d,"warnings":0,"failed":0,"items":[]}`, cloudCheckNow.Unix(), i)
		d.runCloudCheckPatrol()

		if len(f.calls) != i {
			t.Fatalf("tick %d ran %d checks, want %d", i, len(f.calls), i)
		}
		call := f.calls[i-1]
		if call.name != command {
			t.Errorf("tick %d ran %q, want %q", i, call.name, command)
		}
		wantArgs := []string{cloudCheckQuietArg, cloudCheckJSONArg, status}
		if !slices.Equal(call.args, wantArgs) {
			t.Errorf("tick %d argv = %q, want %q", i, call.args, wantArgs)
		}
		off := cloudCheckOffEnv + "=" + cloudCheckOffDir(d.config.TownRoot)
		if want := []string{cloudCheckHostEnv, cloudCheckKeyEnv + "=" + key, off}; !slices.Equal(call.env, want) {
			t.Errorf("tick %d env = %q, want %q", i, call.env, want)
		}
		body, err := os.ReadFile(status)
		if err != nil {
			t.Fatalf("tick %d: reading the status: %v", i, err)
		}
		want := fmt.Sprintf(`"ok":%d`, i)
		if !strings.Contains(string(body), want) {
			t.Errorf("tick %d status = %q, want the run's own output carrying %s", i, body, want)
		}
	}
}

// TestCloudCheckNamedKeyAbsentLogsOnceAndRunsNothing: a key_file that names a
// path the patrol cannot find runs nothing and gets one log line, not one per
// interval: an operator who named a key meant it to be used.
func TestCloudCheckNamedKeyAbsentLogsOnceAndRunsNothing(t *testing.T) {
	t.Parallel()
	const key = "/keys/absent-gcp-key"
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(c *agentconfig.CloudCheckConfig) string { return c.KeyFilePath() },
		func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist })

	d.runCloudCheckPatrol()
	d.runCloudCheckPatrol()

	if len(f.calls) != 0 {
		t.Errorf("ran %d checks with no key file, want none", len(f.calls))
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("logged %d lines, want one:\n%s", len(lines), logs.String())
	}
	if !strings.Contains(lines[0], "no key file") {
		t.Errorf("the line %q does not say the key file is missing", lines[0])
	}
}

// TestCloudCheckRefusesAnUnreadableKeyFile: a key path the patrol cannot stat is
// a named log line and no run, never a check that reports the cloud unreachable.
func TestCloudCheckRefusesAnUnreadableKeyFile(t *testing.T) {
	t.Parallel()
	key, _ := cloudCheckPresentKey()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key },
		func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission })

	d.runCloudCheckPatrol()

	if len(f.calls) != 0 {
		t.Errorf("ran %d checks on an unreadable key file, want none", len(f.calls))
	}
	if !strings.Contains(logs.String(), "cannot read the key file") {
		t.Errorf("log = %q, want the unreadable key file named", logs.String())
	}
}

// TestCloudCheckKeyless: the check in the daemon pod does not call GCP, so an
// empty key_file whose default file is absent runs the check with no
// GOOGLE_APPLICATION_CREDENTIALS entry and says once that it runs without a
// key. A file that exists is passed as that entry, and a key_file that names a
// path which is missing still runs nothing: an operator who named a key meant it.
func TestCloudCheckKeyless(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	present := filepath.Join(dir, "key.json")
	if err := os.WriteFile(present, []byte("{}"), 0o600); err != nil {
		t.Fatalf("writing the key file: %v", err)
	}
	missing := filepath.Join(dir, "missing.json")
	// defaultAbsent answers not-exist for the default key path, the devops
	// repository and the viewer credential file.
	devopsTail := "/devops/" + constants.DirRepoGit
	credTail := "/forgejo-" + agentconfig.ForgejoRoleViewer + ".env"
	defaultAbsent := func(name string) (fs.FileInfo, error) {
		if name != agentconfig.CloudCheckDefaultKeyFile && !strings.HasSuffix(name, devopsTail) && !strings.HasSuffix(name, credTail) {
			t.Errorf("stat called for %q, want the default key path %q, the devops repository (...%s) or the viewer credential file (...%s)", name, agentconfig.CloudCheckDefaultKeyFile, devopsTail, credTail)
		}
		return nil, fs.ErrNotExist
	}
	cases := []struct {
		name string
		// keyFile is the setting the config block carries; empty is the default.
		keyFile string
		stat    func(string) (fs.FileInfo, error)
		// wantRuns is the number of ticks that ran the check.
		wantRuns int
		wantEnv  []string
		// wantKeylessLogs is how many log lines say the run has no key.
		wantKeylessLogs int
		// wantRefused is whether the log names the absent key file as a refusal.
		wantRefused bool
	}{
		{
			name:            "default key file absent runs keyless",
			keyFile:         "",
			stat:            defaultAbsent,
			wantRuns:        2,
			wantEnv:         []string{cloudCheckHostEnv},
			wantKeylessLogs: 1,
		},
		{
			name:     "key file present is passed to the child",
			keyFile:  present,
			stat:     os.Stat,
			wantRuns: 2,
			wantEnv:  []string{cloudCheckHostEnv, cloudCheckKeyEnv + "=" + present},
		},
		{
			name:        "named key file missing runs nothing",
			keyFile:     missing,
			stat:        os.Stat,
			wantRuns:    0,
			wantRefused: true,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", tt.keyFile),
				func(c *agentconfig.CloudCheckConfig) string { return c.KeyFilePath() }, tt.stat)

			for i := 0; i < 2; i++ {
				if i > 0 {
					// The ticker fires one interval after the previous run ended.
					f.now = f.now.Add(10 * time.Minute)
				}
				d.runCloudCheckPatrol()
			}

			if len(f.calls) != tt.wantRuns {
				t.Fatalf("ran %d ticks, want %d", len(f.calls), tt.wantRuns)
			}
			for i, call := range f.calls {
				want := append(slices.Clone(tt.wantEnv), cloudCheckOffEnv+"="+cloudCheckOffDir(d.config.TownRoot))
				if !slices.Equal(call.env, want) {
					t.Errorf("tick %d env = %q, want %q", i+1, call.env, want)
				}
			}

			var keyless, refused int
			for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
				if strings.Contains(line, "running without "+cloudCheckKeyEnv) {
					keyless++
				}
				if strings.Contains(line, "no key file") && strings.Contains(line, "not running") {
					refused++
				}
			}
			if keyless != tt.wantKeylessLogs {
				t.Errorf("logged %d keyless lines, want %d:\n%s", keyless, tt.wantKeylessLogs, logs.String())
			}
			if got := refused > 0; got != tt.wantRefused {
				t.Errorf("logged a refusal = %v, want %v:\n%s", got, tt.wantRefused, logs.String())
			}
		})
	}
}

// TestCloudCheckPodEnv: the daemon runs only in the pod, so every check its
// child starts says so: CLOUD_CHECK_HOST=pod is in the environment the patrol
// passes, whether or not a key file is passed beside it.
func TestCloudCheckPodEnv(t *testing.T) {
	t.Parallel()
	key := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(key, []byte("{}"), 0o600); err != nil {
		t.Fatalf("writing the key file: %v", err)
	}
	cases := []struct {
		name    string
		keyFile string
		stat    func(string) (fs.FileInfo, error)
	}{
		{
			name:    "with a key file",
			keyFile: key,
			stat:    os.Stat,
		},
		{
			// The pod's normal state: no key file, and the check still runs.
			name:    "without a key file",
			keyFile: "",
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", tt.keyFile),
				func(c *agentconfig.CloudCheckConfig) string { return c.KeyFilePath() }, tt.stat)

			d.runCloudCheckPatrol()

			if len(f.calls) != 1 {
				t.Fatalf("ran %d checks, want 1", len(f.calls))
			}
			// The message names the wanted variable, not the environment: an
			// entry may later carry a value a failure line must not show.
			if env := f.calls[0].env; !slices.Contains(env, "CLOUD_CHECK_HOST=pod") {
				t.Errorf("the child's environment holds %d entries; want one to be CLOUD_CHECK_HOST=pod", len(env))
			}
		})
	}
}

// TestCloudCheckDevopsRepoEnv: a devops repository directory reaches the child as
// CLOUD_CHECK_DEVOPS; absent or a plain file adds no entry, and a stat error adds
// no entry but logs the one devops line.
func TestCloudCheckDevopsRepoEnv(t *testing.T) {
	t.Parallel()
	const key = "/keys/gcp-key"
	cases := []struct {
		name    string
		prepare func(repo string) error
		statErr error
		wantEnv bool
	}{
		{"directory", func(p string) error { return os.MkdirAll(p, 0o755) }, nil, true},
		{"absent", func(string) error { return nil }, nil, false},
		{"plain file", func(p string) error {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			return os.WriteFile(p, nil, 0o644)
		}, nil, false},
		{"stat error", func(string) error { return nil }, fs.ErrPermission, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
				func(*agentconfig.CloudCheckConfig) string { return key },
				func(name string) (fs.FileInfo, error) {
					if name == key {
						return nil, nil
					}
					if tt.statErr != nil {
						return nil, tt.statErr
					}
					return os.Stat(name)
				})
			repo := constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, "devops"))
			if err := tt.prepare(repo); err != nil {
				t.Fatalf("preparing the devops path: %v", err)
			}
			d.runCloudCheckPatrol()
			if len(f.calls) != 1 {
				t.Fatalf("ran %d checks, want 1", len(f.calls))
			}
			if want := cloudCheckDevopsEnv + "=" + repo; slices.Contains(f.calls[0].env, want) != tt.wantEnv {
				t.Errorf("env entry %q present = %v, want %v", want, !tt.wantEnv, tt.wantEnv)
			}
			// The patrol always logs its run line: judge devops lines, one per stat error.
			var devops []string
			for line := range strings.SplitSeq(logs.String(), "\n") {
				if strings.Contains(line, "devops repository") {
					devops = append(devops, strings.TrimSpace(line))
				}
			}
			if len(devops) > 1 || (len(devops) == 1) != (tt.statErr != nil) {
				t.Fatalf("logged %d devops lines: %q", len(devops), devops)
			}
			if tt.statErr != nil && (!strings.Contains(devops[0], repo) || !strings.Contains(devops[0], tt.statErr.Error())) {
				t.Errorf("devops log line = %q, want it to name %q and %q", devops[0], repo, tt.statErr.Error())
			}
		})
	}
}

// TestCloudCheckRunsCredentialEnv: only a regular viewer credential file in the
// token directory reaches the child as CLOUD_CHECK_RUNS_CREDENTIAL_FILE; a
// resolution or stat failure logs one line and still runs the check.
func TestCloudCheckRunsCredentialEnv(t *testing.T) {
	t.Parallel()
	cred := "forgejo-" + agentconfig.ForgejoRoleViewer + ".env"
	cases := []struct {
		name     string
		prepare  func(dir string) error
		tokenErr error
		statErr  error
		want     bool
		wantLog  string
	}{
		{"regular file", func(d string) error { return os.WriteFile(filepath.Join(d, cred), []byte("X"), 0o600) }, nil, nil, true, ""},
		{"absent", nil, nil, nil, false, ""},
		{"not a regular file", func(d string) error { return os.Mkdir(filepath.Join(d, cred), 0o755) }, nil, nil, false, ""},
		{"token directory error", nil, errors.New("no home"), nil, false, "no home"},
		{"stat error", nil, nil, fs.ErrPermission, false, fs.ErrPermission.Error()},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", ""),
				func(*agentconfig.CloudCheckConfig) string { return "" },
				func(name string) (fs.FileInfo, error) {
					if !strings.HasSuffix(name, cred) {
						return nil, fs.ErrNotExist
					}
					if tt.statErr != nil {
						return nil, tt.statErr
					}
					return os.Stat(name)
				})
			dir := t.TempDir()
			d.cloudCheck.tokenDir = func() (string, error) { return dir, nil }
			if tt.tokenErr != nil {
				d.cloudCheck.tokenDir = func() (string, error) { return "", tt.tokenErr }
			} else if tt.prepare != nil {
				if err := tt.prepare(dir); err != nil {
					t.Fatalf("preparing the token directory: %v", err)
				}
			}
			d.runCloudCheckPatrol()
			if len(f.calls) != 1 {
				t.Fatalf("ran %d checks, want 1", len(f.calls))
			}
			if got := slices.Contains(f.calls[0].env, cloudCheckRunsCredentialEnv+"="+filepath.Join(dir, cred)); got != tt.want {
				t.Errorf("%s present = %v, want %v", cloudCheckRunsCredentialEnv, got, tt.want)
			}
			lines := strings.Count(logs.String(), "credential") + strings.Count(logs.String(), "token directory")
			if (lines == 1) != (tt.wantLog != "") || (tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog)) {
				t.Errorf("log = %q, want one failure line naming %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// TestCloudCheckOffApps: a ledger whose newest line is a fresh app_off puts that
// app's marker in the directory the child reads through GT_OFF_DIR, and the
// refresh logs nothing.
func TestCloudCheckOffApps(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	line := fmt.Sprintf(`{"time":%q,"action":"skip","reason":"app_off"}`, f.now.Add(-time.Minute).Format(time.RFC3339))
	writeFile(t, filepath.Join(f.releasesDir, "alpha.jsonl"), line+"\n")

	d.runCloudCheckPatrol()

	offDir := cloudCheckOffDir(d.config.TownRoot)
	if want := cloudCheckOffEnv + "=" + offDir; !slices.Contains(f.calls[0].env, want) {
		t.Fatalf("env = %q, want %q", f.calls[0].env, want)
	}
	if _, err := os.Stat(filepath.Join(offDir, "alpha.off")); err != nil {
		t.Errorf("the off marker in the named directory: %v", err)
	}
	if strings.Contains(logs.String(), "cloud_check: off apps:") {
		t.Errorf("log = %q, want no off apps failure line", logs.String())
	}
}

// TestCloudCheckOffAppsFailures: the check runs whatever the off markers'
// state is. A source that cannot be built, or a directory that cannot be made,
// leaves GT_OFF_DIR off so every app is probed; a bad ledger line still names a
// directory holding what could be marked. Each failure is one log line.
func TestCloudCheckOffAppsFailures(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	cases := []struct {
		name    string
		breakIt func(t *testing.T, d *Daemon, f *cloudCheckFakes)
		wantOff bool
		wantLog string
	}{
		{
			name: "a source that cannot be built probes every app",
			breakIt: func(t *testing.T, d *Daemon, _ *cloudCheckFakes) {
				writeFile(t, agentconfig.TownSettingsPath(d.config.TownRoot), "{not json")
			},
			wantLog: "reading town settings",
		},
		{
			name: "an unreadable ledger line runs with the directory",
			breakIt: func(t *testing.T, _ *Daemon, f *cloudCheckFakes) {
				writeFile(t, filepath.Join(f.releasesDir, "alpha.jsonl"), "not json\n")
			},
			wantOff: true,
			wantLog: `app "alpha"`,
		},
		{
			name: "a runtime directory that cannot be made probes every app",
			breakIt: func(t *testing.T, d *Daemon, f *cloudCheckFakes) {
				writeFile(t, filepath.Join(d.config.TownRoot, ".runtime"), "")
				f.noStatus = true // the fake's status write needs the same directory
			},
			wantLog: "not a directory",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
				func(*agentconfig.CloudCheckConfig) string { return key }, stat)
			tt.breakIt(t, d, f)

			d.runCloudCheckPatrol()

			if len(f.calls) != 1 {
				t.Fatalf("ran %d checks, want 1", len(f.calls))
			}
			off := cloudCheckOffEnv + "=" + cloudCheckOffDir(d.config.TownRoot)
			if got := slices.Contains(f.calls[0].env, off); got != tt.wantOff {
				t.Errorf("env = %q, want the %s entry = %v", f.calls[0].env, cloudCheckOffEnv, tt.wantOff)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want it to name %q", logs.String(), tt.wantLog)
			}
		})
	}
}

// cloudCheckKeyPathOf returns the key path the patrol put in the child's
// environment, or "" when it put none.
func cloudCheckKeyPathOf(env []string) string {
	for _, e := range env {
		if path, ok := strings.CutPrefix(e, cloudCheckKeyEnv+"="); ok {
			return path
		}
	}
	return ""
}

// TestCloudCheckKeyNeverReachesALogEscalationOrStatus: the key's value stays in
// the file. The runner reads the key from the path the patrol passes in its
// environment, as the binary does, and its failing run's error quotes the key it
// read: the patrol must forward neither. A failing run escalates once under one
// key, a repeat refreshes that key, and a good run clears it.
func TestCloudCheckKeyNeverReachesALogEscalationOrStatus(t *testing.T) {
	t.Parallel()
	const keyValue = "gcp-service-account-private-key"
	dir := t.TempDir()
	key := filepath.Join(dir, "gcp-key")
	if err := os.WriteFile(key, []byte(keyValue), 0o600); err != nil {
		t.Fatalf("writing the key file: %v", err)
	}
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, os.Stat)
	f.err = errors.New("exit status 1")
	inner := d.cloudCheck.run
	var read string
	d.cloudCheck.run = func(ctx context.Context, name string, args, env []string) error {
		body, err := os.ReadFile(cloudCheckKeyPathOf(env))
		if err != nil {
			return fmt.Errorf("the runner cannot read its key: %w", err)
		}
		read = string(body)
		err = inner(ctx, name, args, env)
		if err != nil {
			return fmt.Errorf("%w (key %s)", err, body)
		}
		return nil
	}

	d.runCloudCheckPatrol()
	f.now = f.now.Add(10 * time.Minute)
	d.runCloudCheckPatrol()
	if len(f.calls) != 2 {
		t.Fatalf("ran %d checks, want 2", len(f.calls))
	}
	if read != keyValue {
		t.Fatalf("the runner read the key as %q, want the key file's text", read)
	}
	if len(f.escalations) != 2 || !slices.Equal(f.escalationKeys, []string{cloudCheckAlertKey, cloudCheckAlertKey}) {
		t.Fatalf("escalations = %q under keys %q, want two refreshes of %q", f.escalations, f.escalationKeys, cloudCheckAlertKey)
	}

	f.err = nil
	f.now = f.now.Add(10 * time.Minute)
	d.runCloudCheckPatrol()
	if want := []string{cloudCheckAlertKey, cloudCheckWorkflowDriftAlertKey, cloudCheckWorkflowUncheckedAlertKey}; !slices.Equal(f.clears, want) {
		t.Errorf("clears = %q, want %q after a good run", f.clears, want)
	}

	var seen []string
	seen = append(seen, logs.String())
	seen = append(seen, f.escalations...)
	status, err := os.ReadFile(cloudCheckStatusPath(d.config.TownRoot))
	if err != nil {
		t.Fatalf("reading the status: %v", err)
	}
	seen = append(seen, string(status))
	for _, s := range seen {
		if strings.Contains(s, keyValue) {
			t.Errorf("the key's value reached %q", s)
		}
	}
}

// TestCloudCheckDisabledByDefault: the patrol is off unless the config says
// enabled, whether the block is absent, present-but-off, or there is no config.
func TestCloudCheckDisabledByDefault(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		config *DaemonPatrolConfig
	}{
		{"no config", nil},
		{"no patrols section", &DaemonPatrolConfig{Type: "daemon-patrol-config", Version: 1}},
		{"no cloud_check block", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}},
		{"block present and off", cloudCheckConfig(false, "10m", "", "")},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, stat := cloudCheckPresentKey()
			d, logs, f := cloudCheckTestDaemon(t, tt.config,
				func(*agentconfig.CloudCheckConfig) string { return key }, stat)

			d.runCloudCheckPatrol()

			if len(f.calls) != 0 {
				t.Errorf("ran %v, want no check: the patrol is off", f.calls)
			}
			if logs.Len() != 0 {
				t.Errorf("logged %q, want silence from a disabled patrol", logs.String())
			}
		})
	}
}

// TestCloudCheckRefusesAnIntervalItCannotSchedule: a config built in code with a
// bad interval runs nothing and says why once.
func TestCloudCheckRefusesAnIntervalItCannotSchedule(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "soon", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)

	d.runCloudCheckPatrol()

	if len(f.calls) != 0 {
		t.Errorf("ran %d checks on an unschedulable interval, want none", len(f.calls))
	}
	if !strings.Contains(logs.String(), "cloud_check: not running") {
		t.Errorf("log = %q, want the interval refusal named", logs.String())
	}
}

// TestCloudCheckExitZeroWithoutANewStatusKeepsTheAlert: an exit 0 that leaves
// the status file as the last run wrote it is a failed run. It must not clear
// the alert the failure raised, and it must refresh that alert as a failure.
func TestCloudCheckExitZeroWithoutANewStatusKeepsTheAlert(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)

	f.err = cloudCheckExitErr(3)
	d.runCloudCheckPatrol()
	if len(f.escalationKeys) != 1 {
		t.Fatalf("the failing run escalated %d times, want 1", len(f.escalationKeys))
	}

	f.now = f.now.Add(10 * time.Minute)
	f.err = nil
	f.noStatus = true
	d.runCloudCheckPatrol()

	if len(f.clears) != 0 {
		t.Errorf("clears = %q after an exit 0 that wrote no status, want none", f.clears)
	}
	if !slices.Equal(f.escalationKeys, []string{cloudCheckAlertKey, cloudCheckAlertKey}) {
		t.Errorf("escalations under keys %q, want the alert refreshed as a failure", f.escalationKeys)
	}
	if !strings.Contains(logs.String(), "without a new status") {
		t.Errorf("log = %q, want the run reported as exit 0 without a new status", logs.String())
	}
}

// TestCloudCheckStatusWrittenByARun: the status file counts as written by a run
// when it is present afterward and either was absent before or its state
// changed. A file the run left as it was, or removed, was not written by it.
func TestCloudCheckStatusWrittenByARun(t *testing.T) {
	t.Parallel()
	old := time.Unix(1_000_000, 0)
	// put writes body and stamps it with mod, so the state the run starts with
	// is known, whatever the host's clock says.
	put := func(body string, mod time.Time) func(path string) error {
		return func(path string) error {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				return err
			}
			return os.Chtimes(path, mod, mod)
		}
	}
	nothing := func(string) error { return nil }
	remove := func(path string) error { return os.Remove(path) }
	cases := []struct {
		name string
		// before sets up the status file the run starts with; nil leaves it absent.
		before func(path string) error
		// run is what the run does to the status file.
		run  func(path string) error
		want bool
	}{
		{"absent before, written by the run", nil, put("{}", cloudCheckNow), true},
		{"absent before and after", nil, nothing, false},
		{"left by an earlier run, not rewritten", put("{}", old), nothing, false},
		{"left by an earlier run, rewritten", put("{}", old), put("{}", cloudCheckNow), true},
		{"rewritten with the same modification time", put("{}", old), put(`{"at":1}`, old), true},
		{"rewritten with the same size and modification time", put(`{"at":1}`, old), put(`{"at":2}`, old), true},
		{"rewritten with the same bytes, size and modification time", put(`{"at":1}`, old), put(`{"at":1}`, old), false},
		{"left by an earlier run, removed", put("{}", old), remove, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "status.json")
			if tt.before != nil {
				if err := tt.before(path); err != nil {
					t.Fatalf("setting up the status: %v", err)
				}
			}
			before := cloudCheckStatusFileOf(path)
			if err := tt.run(path); err != nil {
				t.Fatalf("running: %v", err)
			}
			if got := cloudCheckWritten(before, cloudCheckStatusFileOf(path)); got != tt.want {
				t.Errorf("cloudCheckWritten = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCloudCheckUnreadableStatusBeforeTheRunIsNotAWrite: a status file the daemon
// cannot stat before the run has no known state to compare against, so a run
// that leaves it readable does not count as having written it.
func TestCloudCheckUnreadableStatusBeforeTheRunIsNotAWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("writing the blocker: %v", err)
	}
	before := cloudCheckStatusFileOf(filepath.Join(blocker, "status.json"))
	if before.err == nil || errors.Is(before.err, fs.ErrNotExist) {
		t.Fatalf("setup: stat before the run = %v, want an unreadable file", before.err)
	}
	path := filepath.Join(dir, "status.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatalf("writing the status: %v", err)
	}
	if cloudCheckWritten(before, cloudCheckStatusFileOf(path)) {
		t.Errorf("cloudCheckWritten = true for a status unreadable before the run, want false")
	}
}

// cloudCheckStatusAt is a status body stamped at with the given item JSON.
func cloudCheckStatusAt(at time.Time, items ...string) string {
	return fmt.Sprintf(`{"at":%d,"items":[%s],"sections":[%q]}`, at.Unix(), strings.Join(items, ","), cloudCheckWorkflowDriftSection)
}

// cloudCheckKeyedDaemon builds a daemon whose cloud_check patrol runs inline on
// the fake clock with the key file present.
func cloudCheckKeyedDaemon(t *testing.T) (*Daemon, *bytes.Buffer, *cloudCheckFakes) {
	t.Helper()
	key, stat := cloudCheckPresentKey()
	return cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
}

// TestCloudCheckReleaseBotItemRaisesNothing: the status file's items are the
// dashboard's to show. A good run raises and clears no alert from them, and a
// status file that is not a report says nothing about the release bot in the log.
func TestCloudCheckReleaseBotItemRaisesNothing(t *testing.T) {
	t.Parallel()
	const key = "cloud_check:releasebot"
	tests := []struct{ name, status string }{
		{"a warn and a fail item", `{"at":1,"items":[{"level":"warn","section":"Release bot","text":"refused"},{"level":"fail","section":"Release bot: ledger","text":"stale"}]}`},
		{"a status that does not parse", `{"at":1,"items":[`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckKeyedDaemon(t)
			f.statusBody = tc.status
			d.runCloudCheckPatrol()
			if len(f.escalationKeys) != 0 || slices.Contains(f.clears, key) {
				t.Errorf("escalated %q and cleared %q, want no alert and no clear of %s", f.escalationKeys, f.clears, key)
			}
			if strings.Contains(logs.String(), "release bot") {
				t.Errorf("log = %q, want no release bot line", logs.String())
			}
		})
	}
}

// workflowDriftItem is one status item in the app workflow section at level.
func workflowDriftItem(level, text string) string {
	return fmt.Sprintf(`{"level":%q,"section":%q,"text":%q}`, level, cloudCheckWorkflowDriftSection, text)
}

// TestCloudCheckWorkflowDrift: warn or fail app workflow items raise
// cloud_check:workflow_drift, except texts beginning "app workflows not
// checked:", which raise cloud_check:workflow_unchecked and leave drift alone;
// a short list without warn, fail, off or not-checked items of the section
// whose sections list names it clears drift, drift clears unchecked, and an off
// item, a cut list, a missing sections list, garbage and failed runs leave both.
func TestCloudCheckWorkflowDrift(t *testing.T) {
	t.Parallel()
	const (
		textOne         = "acme/widget .forgejo/workflows/images.yml differs from the template"
		textTwo         = "acme/gadget .forgejo/workflows/k8s-test.yml differs from the template"
		otherText       = "acme/other .forgejo/workflows/ci.yml refused"
		userinfo        = "acme/widget .forgejo/workflows/images.yml https://user:secret@example.com/x differs"
		notCheckedText  = "app workflows not checked: git status failed for acme/widget"
		notCheckedFail  = "app workflows not checked: the credential for acme/widget could not be read"
		notCheckedUInfo = "app workflows not checked: acme/widget https://user:secret@example.com/x failed"
	)
	// Not a constant: strings.Repeat is a call.
	longText := "acme/widget .forgejo/workflows/images.yml " + strings.Repeat("x", 300)
	otherItems := func(n int, extra ...string) string {
		items := make([]string, n, n+len(extra))
		for i := range items {
			items[i] = fmt.Sprintf(`{"level":"warn","section":"Release bot","text":"other %d"}`, i+1)
		}
		return cloudCheckStatusAt(cloudCheckNow, append(items, extra...)...)
	}
	drifts := make([]string, 12)
	for i := range drifts {
		drifts[i] = workflowDriftItem("warn", fmt.Sprintf("acme/app%02d .forgejo/workflows/w%02d.yml differs", i+1, i+1))
	}
	driftStatus := cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", textOne))
	refused := errors.New("refused")
	cases := []struct {
		name               string
		status             string
		runErr             error
		noStatus           bool
		deliverErr         error
		wantRaise          []string // substrings the raise message must hold; nil means no raise
		noRaise            []string
		wantUncheckedRaise []string // substrings the unchecked raise must hold; nil means no raise
		noUncheckedRaise   []string
		wantClear          bool
		wantUncheckedClear bool
		wantRecord         bool
		wantLog            string
		noLog              string
		wantPath           bool
	}{
		{name: "warn and fail items raise naming repository and workflow file", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", textOne), workflowDriftItem("fail", textTwo)), wantRaise: []string{textOne, textTwo}, wantUncheckedClear: true, wantRecord: true},
		{name: "twelve drifts name ten and count two more", status: cloudCheckStatusAt(cloudCheckNow, drifts...), wantRaise: []string{"acme/app01 .forgejo/workflows/w01.yml differs", "acme/app10 .forgejo/workflows/w10.yml differs", "and 2 more"}, noRaise: []string{"acme/app11", "acme/app12"}, wantUncheckedClear: true, wantRecord: true},
		{name: "sixty items with drifts raise and count the eleventh and later", status: otherItems(48, drifts...), wantRaise: []string{"acme/app10 .forgejo/workflows/w10.yml differs", "and 2 more"}, noRaise: []string{"acme/app11", "acme/app12"}, wantUncheckedClear: true, wantRecord: true},
		{name: "a long drift text is cut to 240 characters", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", longText)), wantRaise: []string{longText[:240]}, noRaise: []string{longText}, wantUncheckedClear: true, wantRecord: true},
		{name: "a userinfo URL is redacted before it reaches the raise", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", userinfo)), wantRaise: []string{"acme/widget .forgejo/workflows/images.yml"}, noRaise: []string{"user:secret", "secret", "user@"}, wantUncheckedClear: true, wantRecord: true},
		{name: "an empty list clears the key", status: cloudCheckStatusAt(cloudCheckNow), wantClear: true, wantUncheckedClear: true, wantRecord: true},
		{name: "a warning in another section raises nothing and clears", status: cloudCheckStatusAt(cloudCheckNow, fmt.Sprintf(`{"level":"warn","section":"Release bot","text":%q}`, otherText)), wantClear: true, wantUncheckedClear: true, wantRecord: true},
		{name: "an off item beside a warn leaves the key as it is", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("off", "checking is off"), workflowDriftItem("warn", textOne)), wantRecord: true, wantLog: "app workflow check is off"},
		{name: "an off item alone leaves the key as it is", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("off", "checking is off")), wantRecord: true, wantLog: "app workflow check is off"},
		{name: "a section item at another level clears the key", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("info", "still checking")), wantClear: true, wantUncheckedClear: true, wantRecord: true},
		{name: "sixty items with none of the section leave the key as it is", status: otherItems(60), wantRecord: true, wantLog: "cut at 60"},
		{name: "sixty items with an info item of the section leave the key as it is", status: otherItems(59, workflowDriftItem("info", "still checking")), wantRecord: true, wantLog: "cut at 60"},
		{name: "fifty-nine items with none of the section clear the key", status: otherItems(59), wantClear: true, wantUncheckedClear: true, wantRecord: true},
		{name: "a status with no sections key keeps the key", status: fmt.Sprintf(`{"at":%d,"items":[]}`, cloudCheckNow.Unix()), wantRecord: true, wantLog: "lists no sections"},
		{name: "a null sections list keeps the key", status: fmt.Sprintf(`{"at":%d,"items":[],"sections":null}`, cloudCheckNow.Unix()), wantRecord: true, wantLog: "lists no sections"},
		{name: "an empty sections list keeps the key", status: fmt.Sprintf(`{"at":%d,"items":[],"sections":[]}`, cloudCheckNow.Unix()), wantRecord: true, wantLog: "did not run"},
		{name: "a sections list without the section keeps the key", status: fmt.Sprintf(`{"at":%d,"items":[],"sections":["Release bot"]}`, cloudCheckNow.Unix()), wantRecord: true, wantLog: "did not run"},
		{name: "a sections value that is not a list keeps the key", status: fmt.Sprintf(`{"at":%d,"items":[],"sections":5}`, cloudCheckNow.Unix()), wantRecord: true, wantLog: "not a list"},
		{name: "an unparseable status leaves the key and logs only its path", status: `{"at":1,"items":[{"level":"warn","section":"x","text":"sentinel-body"`, noLog: "sentinel-body", wantRecord: true, wantPath: true},
		{name: "a status with no items key leaves the key as it is", status: `{}`, wantRecord: true, wantLog: "has no items list"},
		{name: "a status without items leaves the key as it is", status: `{"at":1}`, wantRecord: true, wantLog: "has no items list"},
		{name: "a null status leaves the key as it is", status: `null`, wantRecord: true, wantLog: "has no items list"},
		{name: "a null items list leaves the key as it is", status: `{"items":null}`, wantRecord: true, wantLog: "has no items list"},
		{name: "a failed run leaves the key as it is", status: driftStatus, runErr: cloudCheckExitErr(2)},
		{name: "a run that wrote no status leaves the key as it is", status: driftStatus, noStatus: true},
		{name: "a failed raise is logged and the pass is recorded", status: driftStatus, deliverErr: refused, wantRaise: []string{textOne}, wantUncheckedClear: true, wantRecord: true, wantLog: "escalating " + cloudCheckWorkflowDriftAlertKey},
		{name: "a failed clear is logged and the pass is recorded", status: cloudCheckStatusAt(cloudCheckNow), deliverErr: refused, wantClear: true, wantUncheckedClear: true, wantRecord: true, wantLog: "clearing " + cloudCheckWorkflowDriftAlertKey},
		{name: "a not-checked warning raises unchecked and leaves drift alone", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", notCheckedText)), wantUncheckedRaise: []string{notCheckedText, cloudCheckLogRelPath}, wantRecord: true},
		{name: "a not-checked fail also raises unchecked", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("fail", notCheckedFail)), wantUncheckedRaise: []string{notCheckedFail}, wantRecord: true},
		{name: "a not-checked userinfo URL is redacted before it reaches the raise", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", notCheckedUInfo)), wantUncheckedRaise: []string{"acme/widget"}, noUncheckedRaise: []string{"user:secret", "secret", "user@"}, wantRecord: true},
		{name: "a failed unchecked raise is logged and the pass is recorded", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", notCheckedText)), deliverErr: refused, wantUncheckedRaise: []string{notCheckedText}, wantRecord: true, wantLog: "escalating " + cloudCheckWorkflowUncheckedAlertKey},
		{name: "a failed unchecked clear is logged and the pass is recorded", status: cloudCheckStatusAt(cloudCheckNow), deliverErr: refused, wantClear: true, wantUncheckedClear: true, wantRecord: true, wantLog: "clearing " + cloudCheckWorkflowUncheckedAlertKey},
		{name: "a drift text beside a not-checked text raises both keys and clears neither", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", textOne), workflowDriftItem("warn", notCheckedText)), wantRaise: []string{textOne}, noRaise: []string{notCheckedText}, wantUncheckedRaise: []string{notCheckedText}, noUncheckedRaise: []string{textOne}, wantRecord: true},
		{name: "leading spaces do not turn a not-checked text into a drift", status: cloudCheckStatusAt(cloudCheckNow, workflowDriftItem("warn", "  "+notCheckedText)), wantUncheckedRaise: []string{"compared: " + notCheckedText}, wantRecord: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := cloudCheckKeyedDaemon(t)
			f.statusBody, f.err, f.noStatus, f.deliverErr = tt.status, tt.runErr, tt.noStatus, tt.deliverErr
			d.runCloudCheckPatrol()
			var raised []string
			for i, k := range f.escalationKeys {
				if k == cloudCheckWorkflowDriftAlertKey {
					raised = append(raised, f.escalations[i])
				}
			}
			if (len(raised) > 0) != (tt.wantRaise != nil) || len(raised) > 1 {
				t.Fatalf("raises under %s = %q, want raise %v", cloudCheckWorkflowDriftAlertKey, raised, tt.wantRaise != nil)
			}
			for _, want := range tt.wantRaise {
				if len(raised) != 1 || !strings.Contains(raised[0], want) {
					t.Errorf("raises = %q, want one holding %q", raised, want)
				}
			}
			for _, bad := range tt.noRaise {
				if len(raised) != 1 || strings.Contains(raised[0], bad) {
					t.Errorf("raises = %q, want it to leave out %q", raised, bad)
				}
			}
			var uncheckedRaised []string
			for i, k := range f.escalationKeys {
				if k == cloudCheckWorkflowUncheckedAlertKey {
					uncheckedRaised = append(uncheckedRaised, f.escalations[i])
				}
			}
			if (len(uncheckedRaised) > 0) != (tt.wantUncheckedRaise != nil) || len(uncheckedRaised) > 1 {
				t.Fatalf("raises under %s = %q, want raise %v", cloudCheckWorkflowUncheckedAlertKey, uncheckedRaised, tt.wantUncheckedRaise != nil)
			}
			for _, want := range tt.wantUncheckedRaise {
				if len(uncheckedRaised) != 1 || !strings.Contains(uncheckedRaised[0], want) {
					t.Errorf("unchecked raises = %q, want one holding %q", uncheckedRaised, want)
				}
			}
			for _, bad := range tt.noUncheckedRaise {
				if len(uncheckedRaised) != 1 || strings.Contains(uncheckedRaised[0], bad) {
					t.Errorf("unchecked raises = %q, want it to leave out %q", uncheckedRaised, bad)
				}
			}
			if got := slices.Contains(f.clears, cloudCheckWorkflowDriftAlertKey); got != tt.wantClear {
				t.Errorf("cleared %s = %v, want %v; clears = %q", cloudCheckWorkflowDriftAlertKey, got, tt.wantClear, f.clears)
			}
			if got := slices.Contains(f.clears, cloudCheckWorkflowUncheckedAlertKey); got != tt.wantUncheckedClear {
				t.Errorf("cleared %s = %v, want %v; clears = %q", cloudCheckWorkflowUncheckedAlertKey, got, tt.wantUncheckedClear, f.clears)
			}
			if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("log = %q, want %q", logs.String(), tt.wantLog)
			}
			if tt.noLog != "" && strings.Contains(logs.String(), tt.noLog) {
				t.Errorf("log = %q, want no %q", logs.String(), tt.noLog)
			}
			if tt.wantPath {
				path := cloudCheckStatusPath(d.config.TownRoot)
				if !strings.Contains(logs.String(), path) || strings.Count(logs.String(), "not valid JSON") != 1 {
					t.Errorf("log = %q, want one line naming %s", logs.String(), path)
				}
			}
			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			if _, recorded := runs["cloud_check"]; recorded != tt.wantRecord {
				t.Errorf("cloud_check recorded = %v, want %v", recorded, tt.wantRecord)
			}
		})
	}
}

// TestCloudCheckFailedAlertRaisesAndClears: a failing run raises
// cloud_check:failed once, and the next good run clears it; the healthy status
// raises no other alert.
func TestCloudCheckFailedAlertRaisesAndClears(t *testing.T) {
	t.Parallel()
	d, _, f := cloudCheckKeyedDaemon(t)
	f.statusBody = cloudCheckStatusAt(f.now)
	f.err = cloudCheckExitErr(2)
	d.runCloudCheckPatrol()
	if want := []string{cloudCheckAlertKey}; !slices.Equal(f.escalationKeys, want) {
		t.Fatalf("escalations under keys %q after a failing run, want once under %q", f.escalationKeys, want)
	}
	if len(f.clears) != 0 {
		t.Fatalf("clears = %q after a failing run, want none", f.clears)
	}

	f.now = f.now.Add(10 * time.Minute)
	f.err = nil
	f.statusBody = cloudCheckStatusAt(f.now)
	d.runCloudCheckPatrol()
	if want := []string{cloudCheckAlertKey, cloudCheckWorkflowDriftAlertKey, cloudCheckWorkflowUncheckedAlertKey}; !slices.Equal(f.clears, want) {
		t.Fatalf("clears = %q after a good run, want %q", f.clears, want)
	}
	if want := []string{cloudCheckAlertKey}; !slices.Equal(f.escalationKeys, want) {
		t.Errorf("escalations under keys %q after a good run, want only the earlier %q", f.escalationKeys, want)
	}
}

// cloudCheckExitErr is a child's failure that reports its exit status, as an
// *exec.ExitError does.
type cloudCheckExitErr int

func (e cloudCheckExitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e cloudCheckExitErr) ExitCode() int { return int(e) }

// TestCloudCheckFailedRunEscalatesWithItsExitStatus: the production run path
// turns a child's non-zero exit into one escalation that names the command and
// its exit status. The child's output, which can carry an app URL with a
// credential, reaches neither the escalation nor the log.
func TestCloudCheckFailedRunEscalatesWithItsExitStatus(t *testing.T) {
	t.Parallel()
	const command = "/usr/local/bin/cloudcheck"
	const leak = "user:app-credential@app.example.test"
	key := filepath.Join(t.TempDir(), "gcp-key")
	if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
		t.Fatalf("writing the key file: %v", err)
	}
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", command, key),
		func(*agentconfig.CloudCheckConfig) string { return key }, os.Stat)
	// Drop the fake run so the production cloudCheckRun executes over the exec seam.
	d.cloudCheck.run = nil
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
		return []byte("app https://" + leak + " is down"), nil, cloudCheckExitErr(3)
	}

	d.runCloudCheckPatrol()

	if len(f.escalations) != 1 || !slices.Equal(f.escalationKeys, []string{cloudCheckAlertKey}) {
		t.Fatalf("escalations = %q under keys %q, want one under %q", f.escalations, f.escalationKeys, cloudCheckAlertKey)
	}
	if want := command + " exit 3"; !strings.Contains(f.escalations[0], want) {
		t.Errorf("escalation = %q, want it to name %q", f.escalations[0], want)
	}
	for _, s := range append([]string{logs.String()}, f.escalations...) {
		if strings.Contains(s, leak) {
			t.Errorf("the child's output reached %q", s)
		}
	}
}

// cloudCheckLastRunLog reads the daemon town's last-run log.
func cloudCheckLastRunLog(t *testing.T, d *Daemon) string {
	t.Helper()
	body, err := os.ReadFile(cloudCheckLastRunPath(d.config.TownRoot))
	if err != nil {
		t.Fatalf("reading the last run log: %v", err)
	}
	return string(body)
}

// TestCloudCheckLastRunLog: a production run writes both streams redacted, and
// neither the log nor an escalation holds the output; the escalation names the file.
func TestCloudCheckLastRunLog(t *testing.T) {
	t.Parallel()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "/bin/cloudcheck", ""),
		func(*agentconfig.CloudCheckConfig) string { return "" }, func(string) (fs.FileInfo, error) { return nil, nil })
	d.cloudCheck.run = nil
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
		return []byte("stdout-marker https://user:secret@app.example.test/a\nsecond line\n"),
			[]byte("stderr-marker https://reader:token@app.example.test/b\n"), cloudCheckExitErr(3)
	}
	d.runCloudCheckPatrol()
	body := cloudCheckLastRunLog(t, d)
	for _, want := range []string{"stdout-marker", "second line", "stderr-marker", "https://app.example.test/a", "https://app.example.test/b"} {
		if !strings.Contains(body, want) {
			t.Errorf("last run log = %q, want %q", body, want)
		}
	}
	if strings.Contains(body, "secret") || strings.Contains(body, "token") {
		t.Errorf("last run log = %q, want URL userinfo stripped", body)
	}
	if fi, err := os.Stat(cloudCheckLastRunPath(d.config.TownRoot)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("last run log stat = %v, %v, want mode 0600", fi, err)
	}
	if len(f.escalations) != 1 || !strings.HasSuffix(f.escalations[0], cloudCheckLogRelPath) {
		t.Errorf("escalations = %q, want one ending with %s", f.escalations, cloudCheckLogRelPath)
	}
	for _, s := range append([]string{logs.String()}, f.escalations...) {
		if strings.Contains(s, "stdout-marker") || strings.Contains(s, "stderr-marker") {
			t.Errorf("the child's output reached %q", s)
		}
	}
}

// cloudCheckLineTail is the last cloudCheckLogMax bytes of s from the first line
// start inside them, the text a stream over the bound keeps.
func cloudCheckLineTail(s string) string {
	tail := s[len(s)-cloudCheckLogMax:]
	return tail[strings.IndexByte(tail, '\n')+1:]
}

// TestCloudCheckLastRunLogCutsEachStream: a stream over the bound keeps its last 64 KiB, from a line start.
func TestCloudCheckLastRunLogCutsEachStream(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	d, _, _ := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	d.cloudCheck.run = nil
	stdout := []byte("HEAD-OUT\n" + strings.Repeat(strings.Repeat("a", 63)+"\n", 1200) + "TAIL-OUT\n")
	stderr := []byte("HEAD-ERR\n" + strings.Repeat(strings.Repeat("b", 63)+"\n", 1200) + "TAIL-ERR\n")
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) { return stdout, stderr, cloudCheckExitErr(3) }
	d.runCloudCheckPatrol()
	body := cloudCheckLastRunLog(t, d)
	parts := strings.Split(body, "stderr (last 64 KiB):\n")
	if len(parts) != 2 {
		t.Fatalf("last run log has %d stream sections, want 2", len(parts))
	}
	if want := "stdout (last 64 KiB):\n" + cloudCheckLineTail(string(stdout)); parts[0] != want {
		t.Errorf("stdout section = %d bytes, want the last %d bytes from a line start", len(parts[0]), cloudCheckLogMax)
	}
	if want := cloudCheckLineTail(string(stderr)); parts[1] != want {
		t.Errorf("stderr section = %d bytes, want the last %d bytes from a line start", len(parts[1]), cloudCheckLogMax)
	}
	if strings.Contains(body, "HEAD-OUT") || strings.Contains(body, "HEAD-ERR") {
		t.Errorf("last run log holds a stream head, want it dropped")
	}
}

// TestCloudCheckLastRunLogRedactsBeforeTheCut: a userinfo URL across the head
// cut keeps no part of its password in the file. Cutting first would leave
// "er2secret@..." with no scheme for the redactor to match.
func TestCloudCheckLastRunLogRedactsBeforeTheCut(t *testing.T) {
	t.Parallel()
	const url = "https://user:hunter2secret@app.example.test/run"
	cutAt := strings.Index(url, "hunter") + len("hunt") // the head cut lands inside the password
	// The stream is "head\n" + url + "\n" + tail + "\n", so the cut at len-64 KiB lands cutAt bytes into the URL.
	tail := strings.Repeat("y", cloudCheckLogMax+cutAt-len(url)-2)
	key, stat := cloudCheckPresentKey()
	d, _, _ := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	d.cloudCheck.run = nil
	stdout := []byte("head\n" + url + "\n" + tail + "\n")
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) { return stdout, nil, cloudCheckExitErr(3) }
	d.runCloudCheckPatrol()
	body := cloudCheckLastRunLog(t, d)
	for _, leak := range []string{"hunter", "secret"} {
		if strings.Contains(body, leak) {
			t.Errorf("last run log holds %q from the URL's password, want it redacted before the cut", leak)
		}
	}
}

// TestCloudCheckLastRunWriteFailure: a failed write is one log line and the run's escalation says the output was not kept, without naming the file.
func TestCloudCheckLastRunWriteFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(town string) error
	}{
		{"directory cannot be made", func(town string) error { return os.WriteFile(filepath.Join(town, ".runtime"), []byte("x"), 0o600) }},
		{"log cannot be written", func(town string) error { return os.MkdirAll(cloudCheckLastRunPath(town), 0o755) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, stat := cloudCheckPresentKey()
			d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
				func(*agentconfig.CloudCheckConfig) string { return key }, stat)
			d.cloudCheck.run = nil
			d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) { return []byte("out"), []byte("err"), cloudCheckExitErr(3) }
			if err := tc.setup(d.config.TownRoot); err != nil {
				t.Fatal(err)
			}
			d.runCloudCheckPatrol()
			if got := strings.Count(logs.String(), "writing the last run log"); got != 1 {
				t.Errorf("write-failure log lines = %d, want 1; log = %q", got, logs.String())
			}
			if len(f.escalations) != 1 || !slices.Equal(f.escalationKeys, []string{cloudCheckAlertKey}) {
				t.Fatalf("escalations = %q under keys %q, want one under %s", f.escalations, f.escalationKeys, cloudCheckAlertKey)
			}
			if strings.Contains(f.escalations[0], cloudCheckLogRelPath) {
				t.Errorf("escalation = %q, want it not to name %s", f.escalations[0], cloudCheckLogRelPath)
			}
			if want := "; the last run output could not be kept"; !strings.HasSuffix(f.escalations[0], want) {
				t.Errorf("escalation = %q, want it to end with %q", f.escalations[0], want)
			}
		})
	}
}

// TestCloudCheckWorkflowUncheckedLogWriteFailure: a failed log write reaches
// the unchecked escalation as the not-kept note without the file's path, and a
// good write after a failed one names the file again.
func TestCloudCheckWorkflowUncheckedLogWriteFailure(t *testing.T) {
	t.Parallel()
	const note = "app workflows not checked: git status failed for acme/widget"
	key, stat := cloudCheckPresentKey()
	d, _, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	d.cloudCheck.run = nil
	// The log path is a directory, so the write fails while the status can still be written.
	if err := os.MkdirAll(cloudCheckLastRunPath(d.config.TownRoot), 0o755); err != nil {
		t.Fatal(err)
	}
	d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
		body := cloudCheckStatusAt(f.now, workflowDriftItem("warn", note))
		if err := os.WriteFile(cloudCheckStatusPath(d.config.TownRoot), []byte(body), 0o600); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	d.runCloudCheckPatrol()
	if len(f.escalations) != 1 || !slices.Equal(f.escalationKeys, []string{cloudCheckWorkflowUncheckedAlertKey}) {
		t.Fatalf("escalations = %q under keys %q, want one under %s", f.escalations, f.escalationKeys, cloudCheckWorkflowUncheckedAlertKey)
	}
	if strings.Contains(f.escalations[0], cloudCheckLogRelPath) || !strings.HasSuffix(f.escalations[0], "; the last run output could not be kept") {
		t.Errorf("escalation = %q, want the not-kept ending and no %s", f.escalations[0], cloudCheckLogRelPath)
	}
	if err := os.Remove(cloudCheckLastRunPath(d.config.TownRoot)); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(10 * time.Minute)
	d.runCloudCheckPatrol()
	if len(f.escalations) != 2 {
		t.Fatalf("escalations = %q, want a second after the good write", f.escalations)
	}
	if good := f.escalations[1]; strings.Contains(good, "could not be kept") || !strings.HasSuffix(good, cloudCheckLogRelPath) {
		t.Errorf("escalation after the good write = %q, want it to name %s", good, cloudCheckLogRelPath)
	}
}

// TestCloudCheckRunStoppedByShutdownRaisesNoEscalation: shutdown cancels the
// daemon's context, which is the parent of the run's, and the run dies with it.
// The check did not fail, so no failure escalation is raised, and one log line
// says the run stopped for the shutdown.
func TestCloudCheckRunStoppedByShutdownRaisesNoEscalation(t *testing.T) {
	t.Parallel()
	key, stat := cloudCheckPresentKey()
	d, logs, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", key),
		func(*agentconfig.CloudCheckConfig) string { return key }, stat)
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	d.ctx = ctx
	d.cloudCheck.run = func(runCtx context.Context, name string, _ []string, _ []string) error {
		shutdown()
		<-runCtx.Done()
		return fmt.Errorf("%s: signal: killed", name)
	}

	d.runCloudCheckPatrol()

	if len(f.escalationKeys) != 0 {
		t.Errorf("a run stopped by shutdown escalated under %q, want none", f.escalationKeys)
	}
	if len(f.clears) != 0 {
		t.Errorf("a run stopped by shutdown cleared %q, want none", f.clears)
	}
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, "cloud_check:") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "shutdown") {
		t.Errorf("cloud_check log lines = %q, want one line naming the shutdown", lines)
	}
}

// TestCloudCheckPassRecordsTheLastRun: only a pass that exited 0 and rewrote its
// status is recorded as cloud_check's last run, at the seam clock's time.
func TestCloudCheckPassRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	_, present := cloudCheckPresentKey()
	absent := func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
	tests := []struct {
		name       string
		keyFile    string
		stat       func(string) (fs.FileInfo, error)
		setup      func(d *Daemon, f *cloudCheckFakes)
		wantRecord bool
	}{
		{name: "exit 0 with a rewritten status", stat: present, wantRecord: true},
		{name: "exit 0 with no status change", stat: present, setup: func(_ *Daemon, f *cloudCheckFakes) { f.noStatus = true }},
		{name: "non-zero exit", stat: present, setup: func(_ *Daemon, f *cloudCheckFakes) { f.err = cloudCheckExitErr(3) }},
		{name: "run canceled by shutdown", stat: present, setup: func(d *Daemon, _ *cloudCheckFakes) {
			ctx, shutdown := context.WithCancel(context.Background())
			d.ctx = ctx
			d.cloudCheck.run = func(context.Context, string, []string, []string) error {
				shutdown()
				return errors.New("signal: killed")
			}
		}},
		{name: "named key file missing", keyFile: "/keys/absent-gcp-key", stat: absent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _, f := cloudCheckTestDaemon(t, cloudCheckConfig(true, "10m", "", tt.keyFile),
				func(c *agentconfig.CloudCheckConfig) string { return c.KeyFilePath() }, tt.stat)
			if tt.setup != nil {
				tt.setup(d, f)
			}
			d.runCloudCheckPatrol()
			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			at, recorded := runs["cloud_check"]
			if recorded != tt.wantRecord {
				t.Fatalf("cloud_check recorded = %t, want %t (record %v)", recorded, tt.wantRecord, runs)
			}
			if recorded && !at.Equal(cloudCheckNow) {
				t.Errorf("cloud_check recorded at %v, want the seam clock's %v", at, cloudCheckNow)
			}
		})
	}
}

// LatestPatrolReport answers the report read with the fake's error and no findings.
func (f fakeCloudLedgerSource) LatestPatrolReport(context.Context) (cloudledger.Report, error) {
	return cloudledger.Report{}, f.err
}

// TestCloudCheckRunnerStopped: a runner_restart_stopped finding raises
// cloud_check:runner_stopped once per tick naming at most 10 cleaned projects
// and resources and counting the rest; a source or report that cannot be read
// raises nothing under that key, logs its cause and raises
// cloud_check:runner_stopped_check, which a later good read clears.
func TestCloudCheckRunnerStopped(t *testing.T) {
	t.Parallel()
	var twelve strings.Builder
	twelve.WriteString(`{"Findings":[`)
	for i := 1; i <= 12; i++ {
		if i > 1 {
			twelve.WriteString(",")
		}
		fmt.Fprintf(&twelve, `{"Kind":"runner_restart_stopped","Severity":"normal","Project":"alpha","Resource":"res-%02d"}`, i)
	}
	twelve.WriteString(`]}`)
	wantTen := []string{"and 2 more"}
	for i := 1; i <= 10; i++ {
		wantTen = append(wantTen, fmt.Sprintf("alpha/res-%02d", i))
	}
	const one = `{"Findings":[{"Kind":"runner_restart_stopped","Severity":"normal","Project":"alpha","Resource":"r1"}]}`
	cases := []struct {
		name          string
		report        string
		goodReport    string // written over report for the second tick when set
		sourceErr     error
		deliverErr    error
		want          []string
		unwanted      []string
		wantCause     string
		checkEscalate int
		checkClears   int
		wantClearLog  bool
		wantCheckLog  bool
	}{
		{"one finding raises once per tick naming project and resource", `{"Findings":[{"Kind":"runner_restart_stopped","Severity":"normal","Project":"alpha","Resource":"runner/api"}]}`, "", nil, nil, []string{"alpha/runner/api"}, nil, "", 0, 2, false, false},
		{"each finding is named once", `{"Findings":[{"Kind":"runner_restart_stopped","Project":"alpha","Resource":"r1"},{"Kind":"runner_restart_stopped","Project":"beta","Resource":"r2"}]}`, "", nil, nil, []string{"alpha/r1", "beta/r2"}, nil, "", 0, 2, false, false},
		{"project and resource are cleaned and capped", `{"Findings":[{"Kind":"runner_restart_stopped","Project":"alpha\u0001beta","Resource":"` + strings.Repeat("x", 45) + `"}]}`, "", nil, nil, []string{"alphabeta/" + strings.Repeat("x", 40) + "…"}, nil, "", 0, 2, false, false},
		{"twelve findings name ten and count the rest", twelve.String(), "", nil, nil, wantTen, []string{"res-11", "res-12"}, "", 0, 2, false, false},
		{"a refused escalation is logged", one, "", nil, errors.New("refused"), []string{"alpha/r1"}, nil, "", 0, 2, false, false},
		{"another kind raises nothing", `{"Findings":[{"Kind":"state_missing","Severity":"normal","Project":"alpha","Resource":"r1"}]}`, "", nil, nil, nil, nil, "", 0, 2, false, false},
		{"a failing source logs its cause and raises the check key", one, "", errors.New("reading town settings"), nil, nil, nil, "reading town settings", 2, 0, false, false},
		{"an unreadable report logs its cause and raises the check key", `{"Findings":[`, "", nil, nil, nil, nil, "report is not valid JSON", 2, 0, false, false},
		{"a refused check escalation is logged", one, "", errors.New("reading town settings"), errors.New("refused"), nil, nil, "reading town settings", 2, 0, false, true},
		{"a later good read clears the check key", one, `{"Findings":[]}`, errors.New("reading town settings"), nil, nil, nil, "reading town settings", 1, 1, false, false},
		{"a refused clear is logged", `{"Findings":[]}`, "", nil, errors.New("refused"), nil, nil, "", 0, 2, true, false},
		{"an unconfigured source raises and clears nothing", one, "", cloudledger.ErrNotConfigured, nil, nil, nil, "", 0, 0, false, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			reportPath := filepath.Join(dir, cloudReportFile)
			if err := os.WriteFile(reportPath, []byte(tt.report), 0o600); err != nil {
				t.Fatalf("writing the report: %v", err)
			}
			d, logs, f := cloudCheckKeyedDaemon(t)
			f.source, f.sourceErr, f.deliverErr = cloudledger.NewFileSource(dir, ""), tt.sourceErr, tt.deliverErr
			var raised, checks []string
			for tick := 0; tick < 2; tick++ {
				if tick == 1 && tt.goodReport != "" {
					if err := os.WriteFile(reportPath, []byte(tt.goodReport), 0o600); err != nil {
						t.Fatalf("writing the second report: %v", err)
					}
					f.sourceErr = nil
				}
				d.runCloudCheckPatrol()
				f.now = f.now.Add(10 * time.Minute)
			}
			for i, k := range f.escalationKeys {
				switch k {
				case cloudCheckRunnerStoppedAlertKey:
					raised = append(raised, f.escalations[i])
				case cloudCheckRunnerStoppedCheckKey:
					checks = append(checks, f.escalations[i])
				}
			}
			if tt.wantCause != "" && !strings.Contains(logs.String(), tt.wantCause) {
				t.Errorf("log = %q, want the cause %q", logs.String(), tt.wantCause)
			}
			if len(checks) != tt.checkEscalate {
				t.Errorf("check escalations = %q, want %d", checks, tt.checkEscalate)
			}
			if tt.checkEscalate > 0 && (!strings.Contains(checks[0], "cloud report unreadable: ") || !strings.Contains(checks[0], tt.wantCause)) {
				t.Errorf("check escalation = %q, want the unreadable summary naming %q", checks[0], tt.wantCause)
			}
			clears := 0
			for _, k := range f.clears {
				if k == cloudCheckRunnerStoppedCheckKey {
					clears++
				}
			}
			if clears != tt.checkClears {
				t.Errorf("cleared the check key %d times, want %d; clears = %q", clears, tt.checkClears, f.clears)
			}
			if tt.wantClearLog && !strings.Contains(logs.String(), "clearing "+cloudCheckRunnerStoppedCheckKey) {
				t.Errorf("log = %q, want the refused clear named", logs.String())
			}
			if tt.wantCheckLog && !strings.Contains(logs.String(), "escalating "+cloudCheckRunnerStoppedCheckKey) {
				t.Errorf("log = %q, want the refused check escalation named", logs.String())
			}
			if tt.want == nil {
				if len(raised) != 0 {
					t.Errorf("two ticks raised %q, want no runner escalation", raised)
				}
				return
			}
			if len(raised) != 2 {
				t.Fatalf("two ticks raised %q under the key, want once per tick", raised)
			}
			joined := strings.Join(raised, "\n")
			for _, w := range tt.want {
				if !strings.Contains(joined, w) {
					t.Errorf("escalations = %q, want each to name %q", raised, w)
				}
			}
			for _, u := range tt.unwanted {
				if strings.Contains(joined, u) {
					t.Errorf("escalations = %q, want no %q", raised, u)
				}
			}
			if tt.deliverErr != nil && !strings.Contains(logs.String(), "escalating "+cloudCheckRunnerStoppedAlertKey) {
				t.Errorf("log = %q, want the failed delivery named", logs.String())
			}
		})
	}
}

// TestCloudCheckRunnerStoppedClearsWhenReportHoldsNoKind: a read report with no
// runner_restart_stopped finding clears cloud_check:runner_stopped; a source or
// report that cannot be read, or an unconfigured source, leaves it open.
func TestCloudCheckRunnerStoppedClearsWhenReportHoldsNoKind(t *testing.T) {
	t.Parallel()
	const one = `{"Findings":[{"Kind":"runner_restart_stopped","Severity":"normal","Project":"alpha","Resource":"r1"}]}`
	cases := []struct {
		name       string
		report     string
		sourceErr  error
		deliverErr error
		wantClears int
		wantLog    bool
	}{
		{"a report without the kind clears the key", `{"Findings":[]}`, nil, nil, 1, false},
		{"a report with another kind clears the key", `{"Findings":[{"Kind":"state_missing","Severity":"normal","Project":"alpha","Resource":"r1"}]}`, nil, nil, 1, false},
		{"a report with the kind does not clear the key", one, nil, nil, 0, false},
		{"a failing source does not clear the key", one, errors.New("reading town settings"), nil, 0, false},
		{"an unreadable report does not clear the key", `{"Findings":[`, nil, nil, 0, false},
		{"an unconfigured source does not clear the key", one, cloudledger.ErrNotConfigured, nil, 0, false},
		{"a refused clear is logged", `{"Findings":[]}`, nil, errors.New("refused"), 1, true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, cloudReportFile), []byte(tt.report), 0o600); err != nil {
				t.Fatalf("writing the report: %v", err)
			}
			d, logs, f := cloudCheckKeyedDaemon(t)
			f.source, f.sourceErr, f.deliverErr = cloudledger.NewFileSource(dir, ""), tt.sourceErr, tt.deliverErr
			d.runCloudCheckPatrol()
			clears := 0
			for _, k := range f.clears {
				if k == cloudCheckRunnerStoppedAlertKey {
					clears++
				}
			}
			if clears != tt.wantClears {
				t.Errorf("cleared %s %d times, want %d; clears = %q", cloudCheckRunnerStoppedAlertKey, clears, tt.wantClears, f.clears)
			}
			if tt.wantLog && !strings.Contains(logs.String(), "clearing "+cloudCheckRunnerStoppedAlertKey+": ") {
				t.Errorf("log = %q, want the refused clear named", logs.String())
			}
		})
	}
}
