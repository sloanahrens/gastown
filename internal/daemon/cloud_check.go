package daemon

// cloud_check is the town's interval cloud check: the devops `cloudcheck`
// binary runs in the daemon's process tree, writes the status file the
// dashboard's Cloud pane reads, and raises one attention item while it fails.
//
// The check runs only in the daemon pod, and every run's child carries
// CLOUD_CHECK_HOST=pod in its environment, which the binary reads to run only
// the checks that make sense there. A binary that does not know the variable
// ignores it, so the patrol and the image land in either order.
//
// The apps that are off on purpose reach the check as off markers: before each
// run the patrol refreshes <town root>/.runtime/cloud-check/off from the cloud
// ledger and names that directory in the child's GT_OFF_DIR, which the binary
// already reads. A source that cannot be built, or a refresh that cannot write,
// leaves the variable off so every app is probed, and logs one cloud_check line.
//
// The patrol is opt-in. It runs a program on a timer, so only an explicit
// daemon.patrols.cloud_check.enabled turns it on. The GCP service-account key
// is read from the file the daemon-gcp-key Secret mounts; the patrol stats the
// file and passes its path to the child's environment, and never reads, logs or
// reports the key itself.
//
// The key is optional. The binary in the daemon pod does not call GCP, so when
// key_file is empty and the default file is absent the patrol runs the check
// with no key entry and says so once. A key_file that names a path must exist:
// an operator who named a key meant it, so a missing or unreadable one runs
// nothing and says so.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/cloudledger"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/land"
)

const (
	// cloudCheckRunTimeout bounds one check. The binary probes one URL per app
	// and reads the control cluster through kubectl, each with its own timeout,
	// so a run still going after five minutes is stuck rather than slow.
	cloudCheckRunTimeout = 5 * time.Minute

	// cloudCheckStatusRelPath is the status file's path inside the town root:
	// the path the dashboard's CLOUD pane reads (internal/cmd/dashboard.go
	// dashboardCloudChecksPath). The binary writes it through --json, so the
	// schema stays the one the readers already trust.
	cloudCheckStatusRelPath = ".runtime/cloud-check/status.json"

	// cloudCheckJSONArg is the binary's flag naming the status file.
	cloudCheckJSONArg = "--json"

	// cloudCheckQuietArg keeps the run's own report off stdout: the patrol
	// reads the status file, not the printed report.
	cloudCheckQuietArg = "--quiet"

	// cloudCheckKeyEnv is the variable the child reads its GCP service-account
	// key from. The key's path is the only thing set; the file's contents stay
	// in the file.
	cloudCheckKeyEnv = "GOOGLE_APPLICATION_CREDENTIALS"

	// cloudCheckHostEnv is the variable that says the check is in the daemon
	// pod. The daemon never runs elsewhere, so every run carries it.
	cloudCheckHostEnv = "CLOUD_CHECK_HOST=pod"

	// cloudCheckRunsCredentialEnv gives the child the viewer's read-only runs
	// credential path; the file is never read or logged.
	cloudCheckRunsCredentialEnv = "CLOUD_CHECK_RUNS_CREDENTIAL_FILE"

	// cloudCheckDevopsEnv names the town's devops repository: the child reads
	// its workflow templates from the bare repository under the town root.
	cloudCheckDevopsEnv = "CLOUD_CHECK_DEVOPS"

	// cloudCheckOffDirRelPath is the off-marker directory inside the town root:
	// one <app>.off marker per app that is off on purpose.
	cloudCheckOffDirRelPath = ".runtime/cloud-check/off"

	// cloudCheckOffEnv is the variable naming that directory. The devops
	// cloudcheck already reads it, so the marker shape is not this code's.
	cloudCheckOffEnv = "GT_OFF_DIR"

	// cloudCheckLogRelPath is the last-run output file inside the town root,
	// cloudCheckLogMax the bytes of each stream it keeps, cloudCheckLogNote the
	// escalation ending that names it, and cloudCheckLogMissingNote that ending
	// when this run's write failed.
	cloudCheckLogRelPath     = ".runtime/cloud-check/last-run.log"
	cloudCheckLogMax         = 64 << 10
	cloudCheckLogNote        = "; the last run output is in " + cloudCheckLogRelPath
	cloudCheckLogMissingNote = "; the last run output could not be kept"

	// cloudCheckAlertKey is the one escalation a failing run raises. A repeated
	// failure refreshes it, not a second one; a run exiting 0 that wrote clears it.
	cloudCheckAlertKey = "cloud_check:failed"

	// cloudCheckLedgerAlertKey is raised while the ledger receives no rows.
	cloudCheckLedgerAlertKey = "cloud_check:ledger_stale"

	// cloudCheckWorkflowDriftSection is the status section the drift alerts read.
	// The status writer cuts a section header at its first " (", so the section
	// is the short form.
	cloudCheckWorkflowDriftSection = "The app workflows"
	// cloudCheckWorkflowDriftAlertKey is raised while the section holds a drift
	// text: a warn or fail text other than a not-checked one, which raises
	// cloudCheckWorkflowUncheckedAlertKey instead.
	cloudCheckWorkflowDriftAlertKey = "cloud_check:workflow_drift"
	// cloudCheckWorkflowUncheckedAlertKey is raised while the drift section
	// holds a warn or fail text saying the comparison did not run. That text is
	// not a drift, so it does not raise the drift key under a false title.
	cloudCheckWorkflowUncheckedAlertKey = "cloud_check:workflow_unchecked"
	cloudCheckWorkflowUncheckedPrefix   = "app workflows not checked:"
	cloudCheckWorkflowDriftMax          = 10 // drifted workflows a raise names
	// cloudCheckWorkflowDriftTextMax bounds one status text the raise repeats:
	// the status file is another program's output.
	cloudCheckWorkflowDriftTextMax = 240
	// cloudCheckStatusItemCutoff is how many items the status writer lists; a
	// status listing this many was cut, so the section may be missing.
	cloudCheckStatusItemCutoff = 60
)

// cloudCheckSeams are the patrol's clock, runner and side effects, replaceable
// in tests through Daemon.cloudCheck. Each nil field is the production
// behavior (see cloudCheckSeamsOf).
type cloudCheckSeams struct {
	// now is the clock that decides when the interval has passed and how long a
	// run took.
	now func() time.Time
	// run runs the configured program with argv and the extra environment
	// entries; nil is cloudCheckRun.
	run func(ctx context.Context, name string, args, env []string) error
	// stat reports the key file; nil is os.Stat.
	stat func(name string) (fs.FileInfo, error)
	// keyFile resolves the key path from the setting; nil is KeyFilePath.
	keyFile func(c *agentconfig.CloudCheckConfig) string
	// tokenDir resolves the viewer's token directory; nil is the landing worker's.
	tokenDir func() (string, error)
	// dispatch runs a check off the loop goroutine, so a slow run does not hold
	// the heartbeat. Nil means one goroutine per check.
	dispatch func(fn func())
	// escalate raises or refreshes the failure item; nil is the daemon's alert
	// helper.
	escalate func(key, message string) error
	// clear closes the failure item; nil is the daemon's alert helper.
	clear func(key string) error
	// source opens the ledger reader; nil is d.cloudSource.
	source func() (cloudledger.Source, error)
}

// cloudCheckSeamsOf returns d's patrol seams with every unset one filled in with
// its production behavior.
func (d *Daemon) cloudCheckSeamsOf() cloudCheckSeams {
	s := d.cloudCheck
	if s.now == nil {
		s.now = func() time.Time { return d.clk().Now() }
	}
	if s.run == nil {
		s.run = d.cloudCheckRun
	}
	if s.stat == nil {
		s.stat = os.Stat
	}
	if s.keyFile == nil {
		s.keyFile = func(c *agentconfig.CloudCheckConfig) string { return c.KeyFilePath() }
	}
	if s.tokenDir == nil {
		s.tokenDir = func() (string, error) { return landingWorkerConfig(d.patrol()).ForgejoTokenDir() }
	}
	if s.dispatch == nil {
		s.dispatch = func(fn func()) { go fn() }
	}
	if s.escalate == nil {
		s.escalate = func(key, message string) error { return d.escalateAlertErr(key, "cloud_check", message) }
	}
	if s.clear == nil {
		s.clear = func(key string) error { return d.clearAlertsErr("cloud check recovered", key) }
	}
	if s.source == nil {
		s.source = d.cloudSource
	}
	return s
}

// cloudCheckRun runs one check through the daemon's exec seam, so a unit test
// never starts the program. The child inherits the daemon's environment and
// gets the key path as its one extra entry: the key's value never leaves the
// mounted file. Every run's output goes, redacted, to the last-run log; a
// failure carries the program's exit status, never its output.
func (d *Daemon) cloudCheckRun(ctx context.Context, name string, args, env []string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the program is the operator's configured command
	cmd.Env = append(os.Environ(), env...)
	stdout, stderr, err := d.runCmd(cmd)
	d.cloudCheckWriteLastRun(stdout, stderr)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// cloudCheckLastRunPath is the last-run log for a town.
func cloudCheckLastRunPath(townRoot string) string {
	return filepath.Join(townRoot, filepath.FromSlash(cloudCheckLogRelPath))
}

// cloudCheckWriteLastRun replaces the town's last-run log with stdout and
// stderr, each under a line naming it and each cut to its last cloudCheckLogMax
// bytes after redaction. A failed write is one log line, marks this run's log
// as not kept, and leaves the run's result alone; a good write clears the mark.
func (d *Daemon) cloudCheckWriteLastRun(stdout, stderr []byte) {
	path := cloudCheckLastRunPath(d.config.TownRoot)
	body := cloudCheckLogSection("stdout", stdout) + cloudCheckLogSection("stderr", stderr)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		d.cloudCheckLogFailed.Store(true)
		d.logger.Printf("cloud_check: writing the last run log %s: %v", path, err)
		return
	}
	if err := atomicfile.WriteFile(path, []byte(body), 0o600); err != nil {
		d.cloudCheckLogFailed.Store(true)
		d.logger.Printf("cloud_check: writing the last run log %s: %v", path, err)
		return
	}
	d.cloudCheckLogFailed.Store(false)
}

// cloudCheckLogEnding is the ending both escalations that name the last-run log
// carry: the file's path after a good write, or cloudCheckLogMissingNote when
// this run's write failed, so the reader is not sent to an earlier run's file.
func (d *Daemon) cloudCheckLogEnding() string {
	if d.cloudCheckLogFailed.Load() {
		return cloudCheckLogMissingNote
	}
	return cloudCheckLogNote
}

// cloudCheckLogSection renders one stream under its header. Each line is
// redacted and scrubbed first, so a cut cannot split a URL's userinfo and leave
// its password behind; then the text keeps at most its last cloudCheckLogMax
// bytes, starting at a line start. A line longer than the bound keeps nothing.
func cloudCheckLogSection(name string, b []byte) string {
	lines := strings.Split(string(b), "\n")
	for i, line := range lines {
		lines[i] = land.ScrubText(tierSweepRedactURLs(line))
	}
	text := strings.Join(lines, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if len(text) > cloudCheckLogMax {
		cut := len(text) - cloudCheckLogMax
		if text[cut-1] != '\n' {
			if nl := strings.IndexByte(text[cut:], '\n'); nl < 0 {
				cut = len(text)
			} else {
				cut += nl + 1
			}
		}
		text = text[cut:]
	}
	return name + " (last 64 KiB):\n" + text
}

// cloudCheckSettings returns the patrol's config block, or nil when the town
// declares none.
func cloudCheckSettings(cfg *DaemonPatrolConfig) *agentconfig.CloudCheckConfig {
	if cfg == nil || cfg.Patrols == nil {
		return nil
	}
	return cfg.Patrols.CloudCheck
}

// cloudCheckInterval returns how often the patrol runs, or the refusal for a
// setting it cannot schedule. The default and the refusal are the config
// block's, so a config built in code is judged the way a decoded file is.
func cloudCheckInterval(cfg *DaemonPatrolConfig) (time.Duration, error) {
	return cloudCheckSettings(cfg).IntervalDuration()
}

// cloudCheckCommand returns the program the patrol runs, or the default when the
// town names none.
func cloudCheckCommand(cfg *DaemonPatrolConfig) string {
	if c := cloudCheckSettings(cfg); c != nil && c.Command != "" {
		return c.Command
	}
	return agentconfig.CloudCheckDefaultCommand
}

// errCloudCheckNoStatus marks a run that exited 0 without writing its status file.
var errCloudCheckNoStatus = errors.New("exit 0 without writing the status file")

// cloudCheckStatusFile is the status file's state at one moment: its info and
// bytes when it is readable, or the error that says it is absent or unreadable.
type cloudCheckStatusFile struct {
	info fs.FileInfo
	body string
	err  error
}

// cloudCheckStatusFileOf reads the state of the status file at path.
func cloudCheckStatusFileOf(path string) cloudCheckStatusFile {
	info, err := os.Stat(path)
	if err != nil {
		return cloudCheckStatusFile{err: err}
	}
	body, err := os.ReadFile(path)
	return cloudCheckStatusFile{info: info, body: string(body), err: err}
}

// cloudCheckWritten reports whether the run wrote the status file, from its
// state before the run and after it. The file is written when it is present
// afterward and was absent before, or when its modification time, size or bytes
// changed. The bytes are compared because a same-size rewrite within one
// modification-time tick leaves the first two unchanged. A rewrite that leaves
// all three as they were reads as not written, so the alert stays. A file
// unreadable before the run is unknown, not written.
func cloudCheckWritten(before, after cloudCheckStatusFile) bool {
	if after.err != nil {
		return false
	}
	if errors.Is(before.err, fs.ErrNotExist) {
		return true
	}
	if before.err != nil {
		return false
	}
	return !after.info.ModTime().Equal(before.info.ModTime()) ||
		after.info.Size() != before.info.Size() ||
		before.body != after.body
}

// cloudCheckStatusPath is the status file for a town: the path the dashboard
// reads.
func cloudCheckStatusPath(townRoot string) string {
	return filepath.Join(townRoot, filepath.FromSlash(cloudCheckStatusRelPath))
}

// cloudCheckOffDir is the off-marker directory for a town: the path the child
// reads through GT_OFF_DIR.
func cloudCheckOffDir(townRoot string) string {
	return filepath.Join(townRoot, filepath.FromSlash(cloudCheckOffDirRelPath))
}

// cloudCheckOffEntries refreshes the off-marker directory from the cloud ledger
// and returns the child's GT_OFF_DIR entry once the directory is ready. A
// failure costs only that entry, logged in one line; the check still runs.
func (d *Daemon) cloudCheckOffEntries(ctx context.Context, s cloudCheckSeams) []string {
	dir := cloudCheckOffDir(d.config.TownRoot)
	source, err := d.cloudSource()
	if err != nil {
		d.logger.Printf("cloud_check: off apps: %v; running without %s", err, cloudCheckOffEnv)
		return nil
	}
	defer d.closeCloudSource(source)
	// The refresh replaces dir, so its parent (the status file's directory)
	// has to exist first.
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		d.logger.Printf("cloud_check: off apps: %v; running without %s", err, cloudCheckOffEnv)
		return nil
	}
	ready, err := cloudledger.RefreshOffDir(ctx, source, dir, s.now())
	if err != nil {
		d.logger.Printf("cloud_check: off apps: %v", err)
	}
	if !ready {
		return nil
	}
	return []string{cloudCheckOffEnv + "=" + dir}
}

// runCloudCheckPatrol is the tick: it runs the check once per interval, off the
// loop goroutine, and does nothing while the previous check is still running.
func (d *Daemon) runCloudCheckPatrol() {
	if !d.isPatrolActive("cloud_check") {
		return
	}
	s := d.cloudCheckSeamsOf()
	now := s.now()

	every, err := cloudCheckInterval(d.patrol())
	if err != nil {
		// A setting the patrol cannot schedule runs nothing: checking on the
		// default would use a cadence the town never asked for.
		d.logger.Printf("cloud_check: not running: %v", err)
		return
	}

	// Due-ness is measured from the end of the last check, so a run that takes
	// most of an interval does not run back to back.
	if last := d.cloudCheckLastRunAt(); !last.IsZero() && now.Sub(last) < every {
		return
	}
	if !d.cloudCheckRunning.CompareAndSwap(false, true) {
		return // a check is still running
	}
	s.dispatch(func() {
		defer d.cloudCheckRunning.Store(false)
		d.cloudCheckPass(s, now)
	})
}

// cloudCheckPass runs one check and logs its outcome: after a run, one line with
// the exit status and the duration. The completion time is recorded whether the
// check succeeded or not, so a failing run is retried at the next interval
// rather than on every check tick. An exit 0 that wrote no status is a failed
// run: the status the dashboard shows is then an earlier run's, not this one's.
// Only a pass that exited 0 and wrote its status is recorded as a last run.
func (d *Daemon) cloudCheckPass(s cloudCheckSeams, started time.Time) {
	d.cloudCheckLedger(s)
	d.cloudCheckRunnerStopped(s)

	pc := d.patrol()
	settings := cloudCheckSettings(pc)
	keyFile := s.keyFile(settings)
	// Only an entry the operator set names a key: an empty setting is the
	// default path the pod mounts, which the check in the pod can run without.
	named := settings != nil && settings.KeyFile != ""

	// Every run's child says it is in the daemon pod. The key entry is passed
	// only when a key file is there: the binary never calls GCP, so an absent
	// default key is no reason to skip the check; a key the operator named must
	// exist, because naming one meant it.
	extraEnv := []string{cloudCheckHostEnv}
	_, statErr := s.stat(keyFile)
	switch {
	case statErr == nil:
		extraEnv = append(extraEnv, cloudCheckKeyEnv+"="+keyFile)
	case errors.Is(statErr, fs.ErrNotExist) && named:
		d.cloudCheckUnconfigured(fmt.Sprintf("no key file at %s; not running (mount the daemon-gcp-key Secret, or set patrols.cloud_check.key_file)", keyFile))
		return
	case errors.Is(statErr, fs.ErrNotExist):
		d.cloudCheckUnconfigured(fmt.Sprintf("no key file at %s; running without %s (the check does not call GCP; set patrols.cloud_check.key_file to name another path)", keyFile, cloudCheckKeyEnv))
	default:
		d.cloudCheckUnconfigured(fmt.Sprintf("cannot read the key file %s: %v; not running", keyFile, statErr))
		return
	}

	// The child reads the templates' release calls from the town's devops
	// repository; absent, or a file rather than a directory, is fine, since the
	// binary warns. Another stat error is logged and the check still runs.
	devopsRepo := constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, "devops"))
	if info, err := s.stat(devopsRepo); err == nil && info != nil && info.IsDir() {
		extraEnv = append(extraEnv, cloudCheckDevopsEnv+"="+devopsRepo)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.logger.Printf("cloud_check: cannot read the devops repository %s: %v; running without %s", devopsRepo, err, cloudCheckDevopsEnv)
	}

	// The child gets the credential's path only; gt never reads the file.
	extraEnv = append(extraEnv, d.cloudCheckRunsCredentialEntry(s)...)

	ctx, cancel := d.cloudCheckContext()
	defer cancel()

	// The child reads the off markers through GT_OFF_DIR, so they are refreshed
	// before it starts; a refresh that cannot land costs only that entry.
	extraEnv = append(extraEnv, d.cloudCheckOffEntries(ctx, s)...)

	statusPath := cloudCheckStatusPath(d.config.TownRoot)
	command := cloudCheckCommand(pc)
	before := cloudCheckStatusFileOf(statusPath)
	err := s.run(ctx, command, []string{cloudCheckQuietArg, cloudCheckJSONArg, statusPath}, extraEnv)
	elapsed := s.now().Sub(started).Round(time.Millisecond)
	d.cloudCheckLastRun.Store(s.now().UnixNano())

	// Shutdown cancels the run's context through its parent, which kills the
	// child. The check did not fail, and the daemon is leaving, so the run
	// raises nothing and clears nothing: the next daemon run checks again.
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		d.logger.Printf("cloud_check: %s: stopped by daemon shutdown after %v", command, elapsed)
		return
	}

	status := runExitStatus(err)
	var after cloudCheckStatusFile
	if err == nil {
		after = cloudCheckStatusFileOf(statusPath)
		if !cloudCheckWritten(before, after) {
			err = errCloudCheckNoStatus
			status = "exit 0 without a new status"
		}
	}
	if err != nil {
		// The message names the command, its exit status and the status file.
		// It never carries the child's output, which is the check's report and
		// can name an app URL that carries a credential.
		if raiseErr := s.escalate(cloudCheckAlertKey,
			fmt.Sprintf("cloud_check: %s %s in %v; the status is in %s%s", command, status, elapsed, statusPath, d.cloudCheckLogEnding())); raiseErr == nil {
			d.cloudCheckAlertRaised.Store(true)
		}
		d.logger.Printf("cloud_check: %s: %s in %v", command, status, elapsed)
		return
	}
	d.logger.Printf("cloud_check: %s: %s in %v", command, status, elapsed)
	d.recordPatrolRun(&patrolLastRunMemory{}, "cloud_check", s.now())
	if d.cloudCheckAlertRaised.CompareAndSwap(true, false) {
		if clearErr := s.clear(cloudCheckAlertKey); clearErr != nil {
			// The alert is still open; keep the marker so the next good run
			// clears it.
			d.cloudCheckAlertRaised.Store(true)
		}
	}
	d.cloudCheckWorkflowDrift(s, statusPath, after.body)
}

// cloudCheckRunsCredentialEntry returns the child's
// CLOUD_CHECK_RUNS_CREDENTIAL_FILE entry for the viewer's read-only credential
// file, or nil. An absent file says nothing; a resolution or stat failure logs
// one line, because the check still runs.
func (d *Daemon) cloudCheckRunsCredentialEntry(s cloudCheckSeams) []string {
	tokenDir, err := s.tokenDir()
	if err != nil {
		d.logger.Printf("cloud_check: the viewer token directory: %v; running without %s", err, cloudCheckRunsCredentialEnv)
		return nil
	}
	path := filepath.Join(tokenDir, "forgejo-"+agentconfig.ForgejoRoleViewer+".env")
	info, err := s.stat(path)
	switch {
	case err == nil && info != nil && info.Mode().IsRegular():
		return []string{cloudCheckRunsCredentialEnv + "=" + path}
	case err == nil || errors.Is(err, fs.ErrNotExist):
		return nil
	}
	d.logger.Printf("cloud_check: cannot read the viewer credential file %s: %v; running without %s", path, err, cloudCheckRunsCredentialEnv)
	return nil
}

// cloudCheckStatusItem is one item of the status file the dashboard shows.
type cloudCheckStatusItem struct {
	Level   string `json:"level"`
	Section string `json:"section"`
	Text    string `json:"text"`
}

// cloudCheckStatusReport is the part of the status file the drift alert reads.
// Items and Sections stay raw so a missing or null value is told from an empty one.
type cloudCheckStatusReport struct {
	Items    json.RawMessage `json:"items"`
	Sections json.RawMessage `json:"sections"`
}

// cloudCheckWorkflowDrift raises cloud_check:workflow_drift for warn or fail
// items in the app workflow status section, naming at most
// cloudCheckWorkflowDriftMax texts, each redacted and cut to
// cloudCheckWorkflowDriftTextMax characters, and counting the rest. A text
// beginning cloudCheckWorkflowUncheckedPrefix raises
// cloud_check:workflow_unchecked instead and leaves drift as it is. The keys
// fail toward keeping the alert: a file that does not parse, has no items
// list, holds an off item of the section, lists the full cutoff without a
// warn or fail item shown, or lacks the section in its sections list keeps
// them. A short clean list whose sections list holds the section clears drift;
// unchecked clears only without off or not-checked text, when drift was raised
// or drift clears.
func (d *Daemon) cloudCheckWorkflowDrift(s cloudCheckSeams, path, body string) {
	var rep cloudCheckStatusReport
	if err := json.Unmarshal([]byte(body), &rep); err != nil {
		d.logger.Printf("cloud_check: %s: status is not valid JSON", path)
		return
	}
	raw := strings.TrimSpace(string(rep.Items))
	if raw == "" || raw == "null" {
		d.logger.Printf("cloud_check: %s: status has no items list; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	var items []cloudCheckStatusItem
	if err := json.Unmarshal(rep.Items, &items); err != nil {
		d.logger.Printf("cloud_check: %s: status items is not a list; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	off := false
	var texts, unchecked []string
	for _, item := range items {
		if item.Section != cloudCheckWorkflowDriftSection {
			continue
		}
		switch strings.TrimSpace(item.Level) {
		case "off":
			off = true
		case "warn", "fail":
			text := cloudCheckCutText(strings.TrimSpace(land.ScrubText(tierSweepRedactURLs(item.Text))), cloudCheckWorkflowDriftTextMax)
			if strings.HasPrefix(text, cloudCheckWorkflowUncheckedPrefix) {
				unchecked = append(unchecked, text)
				continue
			}
			texts = append(texts, text)
		}
	}
	if len(unchecked) > 0 {
		message := cloudCheckWorkflowMessage("cloud_check: the app workflows could not be compared: ", unchecked) + d.cloudCheckLogEnding()
		if raiseErr := s.escalate(cloudCheckWorkflowUncheckedAlertKey, message); raiseErr != nil {
			d.logger.Printf("cloud_check: escalating %s: %v", cloudCheckWorkflowUncheckedAlertKey, raiseErr)
		}
	}
	if off {
		d.logger.Printf("cloud_check: %s: app workflow check is off; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	if len(texts) > 0 {
		message := cloudCheckWorkflowMessage("cloud_check: an app workflow differs from the reviewed template: ", texts)
		if raiseErr := s.escalate(cloudCheckWorkflowDriftAlertKey, message); raiseErr != nil {
			d.logger.Printf("cloud_check: escalating %s: %v", cloudCheckWorkflowDriftAlertKey, raiseErr)
		}
		if len(unchecked) == 0 {
			if clearErr := s.clear(cloudCheckWorkflowUncheckedAlertKey); clearErr != nil {
				d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckWorkflowUncheckedAlertKey, clearErr)
			}
		}
		return
	}
	if len(unchecked) > 0 {
		d.logger.Printf("cloud_check: %s: app workflows not checked; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	if len(items) >= cloudCheckStatusItemCutoff {
		d.logger.Printf("cloud_check: %s: status lists %d items, cut at %d; keeping %s", path, len(items), cloudCheckStatusItemCutoff, cloudCheckWorkflowDriftAlertKey)
		return
	}
	rawSections := strings.TrimSpace(string(rep.Sections))
	if rawSections == "" || rawSections == "null" {
		d.logger.Printf("cloud_check: %s: status lists no sections; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	var sections []string
	if err := json.Unmarshal(rep.Sections, &sections); err != nil {
		d.logger.Printf("cloud_check: %s: status sections is not a list; keeping %s", path, cloudCheckWorkflowDriftAlertKey)
		return
	}
	if !slices.Contains(sections, cloudCheckWorkflowDriftSection) {
		d.logger.Printf("cloud_check: %s: section %q did not run; keeping %s", path, cloudCheckWorkflowDriftSection, cloudCheckWorkflowDriftAlertKey)
		return
	}
	if clearErr := s.clear(cloudCheckWorkflowDriftAlertKey); clearErr != nil {
		d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckWorkflowDriftAlertKey, clearErr)
	}
	if clearErr := s.clear(cloudCheckWorkflowUncheckedAlertKey); clearErr != nil {
		d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckWorkflowUncheckedAlertKey, clearErr)
	}
}

// cloudCheckWorkflowMessage names at most cloudCheckWorkflowDriftMax texts
// under lead and counts the rest.
func cloudCheckWorkflowMessage(lead string, texts []string) string {
	shown := min(len(texts), cloudCheckWorkflowDriftMax)
	message := lead + strings.Join(texts[:shown], "; ")
	if more := len(texts) - shown; more > 0 {
		message += fmt.Sprintf(" and %d more", more)
	}
	return message
}

// cloudCheckCutText returns text cut to at most limit characters, counting
// runes so a multi-byte character is never split.
func cloudCheckCutText(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// cloudCheckLedger raises an item while the ledger is stale and clears it when
// fresh again; an unconfigured source does neither, and a failure escalates.
func (d *Daemon) cloudCheckLedger(s cloudCheckSeams) {
	source, err := s.source()
	line, stale := "", false
	if err == nil {
		defer d.closeCloudSource(source)
		line, stale, err = cloudLedgerStale(context.Background(), source, s.now())
	}
	if err == nil && !stale {
		if clearErr := s.clear(cloudCheckLedgerAlertKey); clearErr != nil {
			d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckLedgerAlertKey, clearErr)
		}
		return
	}
	if err != nil {
		if errors.Is(err, cloudledger.ErrNotConfigured) {
			return
		}
		line = err.Error()
	}
	if raiseErr := s.escalate(cloudCheckLedgerAlertKey, line); raiseErr != nil {
		d.logger.Printf("cloud_check: escalating %s: %v", cloudCheckLedgerAlertKey, raiseErr)
	}
}

// cloudCheckRunnerStoppedKind is the patrol finding kind;
// cloudCheckRunnerStoppedAlertKey is raised while the report holds that kind,
// and cloudCheckRunnerStoppedCheckKey while the report cannot be read.
const (
	cloudCheckRunnerStoppedKind     = "runner_restart_stopped"
	cloudCheckRunnerStoppedAlertKey = "cloud_check:runner_stopped"
	cloudCheckRunnerStoppedCheckKey = "cloud_check:runner_stopped_check"
	cloudCheckRunnerStoppedMax      = 10
)

// cloudCheckRunnerStopped raises cloud_check:runner_stopped while the patrol's
// report holds a runner_restart_stopped finding, naming at most
// cloudCheckRunnerStoppedMax findings' project and resource through
// findingKind and counting any beyond them. A read report that holds none
// clears it. A source or report that cannot be read leaves it as it is: it
// logs its cause and raises cloud_check:runner_stopped_check, which a
// successful read clears; an unconfigured source says nothing.
func (d *Daemon) cloudCheckRunnerStopped(s cloudCheckSeams) {
	source, err := s.source()
	if err != nil {
		d.cloudCheckRunnerStoppedUnreadable(s, err)
		return
	}
	defer d.closeCloudSource(source)
	rep, err := readCloudReportFrom(source)
	if err != nil {
		d.cloudCheckRunnerStoppedUnreadable(s, err)
		return
	}
	if clearErr := s.clear(cloudCheckRunnerStoppedCheckKey); clearErr != nil {
		d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckRunnerStoppedCheckKey, clearErr)
	}
	var named []string
	for _, f := range rep.Findings {
		if strings.TrimSpace(f.Kind) == cloudCheckRunnerStoppedKind {
			named = append(named, findingKind(f.Project)+"/"+findingKind(f.Resource))
		}
	}
	if len(named) == 0 {
		if clearErr := s.clear(cloudCheckRunnerStoppedAlertKey); clearErr != nil {
			d.logger.Printf("cloud_check: clearing %s: %v", cloudCheckRunnerStoppedAlertKey, clearErr)
		}
		return
	}
	shown := len(named)
	if shown > cloudCheckRunnerStoppedMax {
		shown = cloudCheckRunnerStoppedMax
	}
	message := "cloud_check: the patrol stopped restarting a runner: " + strings.Join(named[:shown], "; ")
	if more := len(named) - shown; more > 0 {
		message += fmt.Sprintf(" and %d more", more)
	}
	if raiseErr := s.escalate(cloudCheckRunnerStoppedAlertKey, message); raiseErr != nil {
		d.logger.Printf("cloud_check: escalating %s: %v", cloudCheckRunnerStoppedAlertKey, raiseErr)
	}
}

// cloudCheckRunnerStoppedUnreadable handles a source or report the runner
// check could not read: an unconfigured source says nothing, and any other
// failure logs its cause and raises cloudCheckRunnerStoppedCheckKey.
func (d *Daemon) cloudCheckRunnerStoppedUnreadable(s cloudCheckSeams, err error) {
	if errors.Is(err, cloudledger.ErrNotConfigured) {
		return
	}
	d.logger.Printf("cloud_check: reading the patrol report for %s: %v", cloudCheckRunnerStoppedAlertKey, err)
	if raiseErr := s.escalate(cloudCheckRunnerStoppedCheckKey, cloudUnreadableSummary(err)); raiseErr != nil {
		d.logger.Printf("cloud_check: escalating %s: %v", cloudCheckRunnerStoppedCheckKey, raiseErr)
	}
}

// cloudCheckUnconfigured logs a key-file line once per daemon run, so a town
// whose default key is absent, or whose named key is missing, gets one line
// rather than one per interval.
func (d *Daemon) cloudCheckUnconfigured(reason string) {
	d.cloudCheckNoKeyOnce.Do(func() {
		d.logger.Printf("cloud_check: %s", reason)
	})
}

// cloudCheckContext bounds one check and stops it when the daemon shuts down.
// The caller must cancel it: that is what releases the timer.
func (d *Daemon) cloudCheckContext() (context.Context, context.CancelFunc) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, cloudCheckRunTimeout)
}

// cloudCheckLastRunAt is when the patrol last finished a check; the zero time
// when it has none, which reads as due.
func (d *Daemon) cloudCheckLastRunAt() time.Time {
	if at := d.cloudCheckLastRun.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}
