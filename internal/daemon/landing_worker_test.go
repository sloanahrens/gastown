package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// writeDaemonRigConfigFile writes body to <rigPath>/config.json, so a caller
// reads a real rig config file through the same strict loader production uses.
func writeDaemonRigConfigFile(t *testing.T, rigPath, body string) {
	t.Helper()
	if err := os.MkdirAll(rigPath, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rigPath, err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
}

// TestRigDefaultBranch_ValidConfigUnchanged is the positive half of gt-8xk9k:
// a config.json that decodes still supplies default_branch, and nothing is
// reported.
func TestRigDefaultBranch_ValidConfigUnchanged(t *testing.T) {
	t.Parallel()
	rigPath := filepath.Join(t.TempDir(), "testrig")
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branch":"develop"}`)

	got, err := rigDefaultBranch(rigPath)
	if err != nil {
		t.Fatalf("rigDefaultBranch() error = %v; want nil", err)
	}
	if got != "develop" {
		t.Errorf("rigDefaultBranch() = %q, want %q", got, "develop")
	}
	if rig.RigConfigWarned(rigPath) {
		t.Errorf("RigConfigWarned(%s) = true for a valid config", rigPath)
	}
}

// TestRigDefaultBranch_AbsentConfigFallsBackToMain pins the case that keeps
// today's behavior through the new error return: a rig with no config.json at
// all has no branch to be wrong about, so main stands (gt-v4r0x).
func TestRigDefaultBranch_AbsentConfigFallsBackToMain(t *testing.T) {
	t.Parallel()
	rigPath := filepath.Join(t.TempDir(), "testrig")
	if err := os.MkdirAll(rigPath, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rigPath, err)
	}

	got, err := rigDefaultBranch(rigPath)
	if err != nil {
		t.Fatalf("rigDefaultBranch(no config.json) error = %v; want nil", err)
	}
	if got != "main" {
		t.Errorf("rigDefaultBranch(no config.json) = %q, want the main fallback", got)
	}
}

// TestRigDefaultBranch_UnparseableConfigFailsClosed is the fail-closed half of
// gt-v4r0x: a typo'd key yields an error rather than a silent "main" with the
// operator's file looking authoritative.
func TestRigDefaultBranch_UnparseableConfigFailsClosed(t *testing.T) {
	t.Parallel()
	rigPath := filepath.Join(t.TempDir(), "testrig")
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branchh":"develop"}`)

	got, err := rigDefaultBranch(rigPath)
	if err == nil {
		t.Fatalf("rigDefaultBranch() = %q, nil; want an error for a config.json that does not decode", got)
	}
	if got != "" {
		t.Errorf("rigDefaultBranch() = %q with an error; want no branch, never the main fallback", got)
	}

	// The same seam on the next pass after the operator fixes the file: the
	// rig is readable again and names its branch (gt-v4r0x).
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branch":"develop"}`)
	got, err = rigDefaultBranch(rigPath)
	if err != nil || got != "develop" {
		t.Errorf("rigDefaultBranch() = %q, %v after the file was fixed; want %q, nil", got, err, "develop")
	}
}

// TestNewRigLandingWorker_RefusesARigWhoseConfigDoesNotDecode is the landing
// worker's half of gt-v4r0x: a rig whose config.json exists but does not
// decode gets no worker at all, so the pass never runs and nothing lands for
// it, and the operator gets one escalation naming the file. The rig resumes
// landing on the manager's next attempt once the file is fixed.
func TestNewRigLandingWorker_RefusesARigWhoseConfigDoesNotDecode(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	rigPath := filepath.Join(townRoot, rigName)
	if err := os.MkdirAll(filepath.Join(rigPath, ".repo.git"), 0o755); err != nil {
		t.Fatalf("mkdir .repo.git: %v", err)
	}
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branchh":"develop"}`)

	rec := notifyfake.New()
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: rec}
	// The worker resolves the rig's settings and landing remote through the
	// daemon's git seam, so the unit tier reads a fake world rather than
	// starting git.
	f := useGitfake(t, d)
	// The rig repo has to answer for the rig to reach the config this test is
	// about: one that does not fails closed earlier, on the repo (gt-yj6g1).
	f.InitBare(t, filepath.Join(rigPath, ".repo.git"))

	if _, err := d.newRigLandingWorker(rigName); err == nil {
		t.Fatal("newRigLandingWorker() = nil error for a config.json that does not decode; want the rig refused")
	} else if configPath := filepath.Join(rigPath, "config.json"); !strings.Contains(err.Error(), configPath) {
		t.Errorf("error %q does not name %s", err, configPath)
	}

	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", esc)
	}
	if key := "landing-rig-config:" + rigName; esc[0].Escalation.Fingerprint != key {
		t.Errorf("escalation fingerprint = %q, want %q", esc[0].Escalation.Fingerprint, key)
	}
	if !strings.Contains(esc[0].Escalation.Reason, filepath.Join(rigPath, "config.json")) {
		t.Errorf("escalation reason %q does not name the config file", esc[0].Escalation.Reason)
	}
}

// TestNewRigLandingWorker_RefusesAnEmptyGateLogDir is gt-a8fg9: a rig whose
// gate log directory resolves empty would reject landings keeping no job log
// and saying nothing about it, so it gets no worker and the error names the
// cause.
func TestNewRigLandingWorker_RefusesAnEmptyGateLogDir(t *testing.T) {
	t.Parallel()
	d := &Daemon{logger: discardLogger, config: &Config{}, notifier: notifyfake.New()}

	_, err := d.newRigLandingWorker("testrig")
	if err == nil {
		t.Fatal("newRigLandingWorker() = nil error with no town root; want the rig refused rather than land keeping no gate log")
	}
	if !strings.Contains(err.Error(), "gate log") || !strings.Contains(err.Error(), "town root") {
		t.Fatalf("error %q does not name the gate log and the empty town root it follows from", err)
	}
}

// The Lander a rig's worker is built with carries that rig's resolved beads
// store: a landing's push runs the repository's tracked pre-push, and the beads
// rig's chains `bd hooks run pre-push`, which refuses a call that sets no
// BEADS_DIR (gt-s6gney). The redirect makes the resolved store differ from
// <rig>/.beads, so a plain join fails the test as an unset field does.
func TestLandingWorkerBeadsDirIsTheRigs(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := filepath.Join(townRoot, "gastown")
	store := filepath.Join(t.TempDir(), "gastown-beads")
	if err := os.MkdirAll(filepath.Join(rigPath, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, ".beads", "redirect"), []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}

	lander := newRigLander(rigPath, townRoot)

	if lander.BeadsDir != store {
		t.Fatalf("lander BeadsDir = %q, want the rig's resolved beads store %q", lander.BeadsDir, store)
	}
}

// The worker builds the lander's beads dir from the rig's own path rather than
// the town root: BEADS_DIR names the store a landing's pre-push runs against,
// and the town's store is not the rig's (gt-s6gney).
func TestLandingWorkerBeadsDirReachesTheRig(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	rigPath := promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	store := filepath.Join(t.TempDir(), "gastown-beads")
	if err := os.MkdirAll(filepath.Join(rigPath, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, ".beads", "redirect"), []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("worker Lander = %T, want *land.Lander", w.Lander)
	}
	if lander.BeadsDir != store {
		t.Fatalf("worker Lander BeadsDir = %q, want the rig's resolved beads store %q", lander.BeadsDir, store)
	}
}

// The daemon's workers publish into the one view the burst sampler reads, so a
// sample reports the count the rig's last pass listed (gt-hw6ih).
func TestNewRigLandingWorker_PublishesIntoTheDaemonsQueueView(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.Queue == nil {
		t.Fatal("the worker has no queue view; nothing it lists would reach the burst row")
	}
	if w.Queue != d.landingQueueView() {
		t.Fatal("the worker publishes into a view of its own; the burst sampler reads the daemon's one view")
	}
}

// The landing worker's OnPanic records a panic as patrol:landing_worker (gt-qi528g).
func TestLandingWorkerOnPanic(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.OnPanic == nil {
		t.Fatal("the worker has no OnPanic; a panic in one bead's landing would reach no heartbeat record")
	}
	w.OnPanic("landing boom")
	if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:landing_worker" || recs[0].value != "landing boom" {
		t.Fatalf("heartbeat panics = %+v, want one patrol:landing_worker record holding %q", recs, "landing boom")
	}
}

// seatAssignee is what binds a submission's Worker to the host's record: it
// answers the sling's assignee, and a bead it cannot read is an error the
// recorder fails closed on rather than an empty name it might write.
func TestSeatAssignee(t *testing.T) {
	t.Parallel()
	if got, err := seatAssignee(fakeBeadReader{issues: map[string]*beads.Issue{"gt-1": {ID: "gt-1", Assignee: "gastown/polecats/opal"}}})("gt-1"); err != nil || got != "gastown/polecats/opal" {
		t.Fatalf("seatAssignee = %q, %v; want the sling's assignee", got, err)
	}
	if _, err := seatAssignee(fakeBeadReader{err: errors.New("dolt is down")})("gt-1"); err == nil {
		t.Fatal("seatAssignee = nil error for a bead that cannot be read; the recorder would then guess the seat")
	}
	if _, err := seatAssignee(nilBeadReader{})("gt-1"); err == nil {
		t.Fatal("seatAssignee = nil error for a reader that answers no bead; want it refused")
	}
}

// nilBeadReader answers every read with no bead and no error, the shape a
// client returns for an id the store does not know.
type nilBeadReader struct{}

func (nilBeadReader) Show(string) (*beads.Issue, error) { return nil, nil }

// The worker's one first-sight hook carries both records a submission is owed:
// the submission's first-sight record and the done event a sandbox seat could
// not write into this town's log (gt-1m9gr). The done recorder is built with
// the daemon's town root and an assignee reader, so the seat's own word for who
// it is never reaches the actor unbound.
func TestNewRigLandingWorker_WiresTheDoneEventRecorder(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	composite, ok := w.FirstSight.(*land.FirstSightComposite)
	if !ok {
		t.Fatalf("FirstSight = %T, want *land.FirstSightComposite", w.FirstSight)
	}
	var done *land.DoneEventRecorder
	var submission *land.SubmissionRecorder
	for _, rec := range composite.Recorders {
		switch r := rec.(type) {
		case *land.DoneEventRecorder:
			done = r
		case *land.SubmissionRecorder:
			submission = r
		}
	}
	if submission == nil {
		t.Error("the composite has no submission recorder; the first-sight record would be lost")
	}
	if done == nil {
		t.Fatal("the composite has no done-event recorder; a sandbox seat's submission would leave no done event")
	}
	if done.TownRoot != townRoot {
		t.Errorf("done recorder town root = %q, want the daemon's %q", done.TownRoot, townRoot)
	}
	if done.Assignee == nil {
		t.Error("the done recorder has no assignee reader, so every seat's submission would be refused")
	}
}

// TestNewRigLandingWorker_WiresTheTrimWarnToTheDaemonLog: the submission
// recorder's Warn hook writes the failed-trim warning into the daemon log
// naming the rig. A nil Warn would drop the alarm silently.
func TestNewRigLandingWorker_WiresTheTrimWarnToTheDaemonLog(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	composite, ok := w.FirstSight.(*land.FirstSightComposite)
	if !ok {
		t.Fatalf("FirstSight = %T, want *land.FirstSightComposite", w.FirstSight)
	}
	var rec *land.SubmissionRecorder
	for _, r := range composite.Recorders {
		if s, ok := r.(*land.SubmissionRecorder); ok {
			rec = s
		}
	}
	if rec == nil {
		t.Fatal("the composite has no submission recorder; the first-sight record would be lost")
	}
	if rec.Warn == nil {
		t.Fatal("the submission recorder has no Warn; a failed trim would be dropped silently")
	}
	var out bytes.Buffer
	d.logger = log.New(&out, "", 0)
	rec.Warn("%s: probe", "gt-x")
	if got := out.String(); !strings.Contains(got, "gastown") || !strings.Contains(got, "gt-x: probe") {
		t.Errorf("daemon log = %q, want the trim warning naming gastown and gt-x: probe", got)
	}
}

// TestNewRigLandingWorker_WiresTheWritersTownRoot: every writer of the
// ready-to-land label - gt done, gt land requeue and the red-main revert queue
// - touches the rig's ready stamp under the town root it resolves, and the
// worker skips its ready list only while no stamp is newer than its last list.
// Construction must therefore hand both the worker and the red-main owner the
// daemon's town root: wired to any other root, the idle skip reads no stamp and
// every submission waits out the three-minute ceiling (gt-ortgn).
func TestNewRigLandingWorker_WiresTheWritersTownRoot(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.TownRoot != townRoot {
		t.Errorf("worker TownRoot = %q, want the daemon's town root %q", w.TownRoot, townRoot)
	}
	if rm := redMainOf(t, w); rm.TownRoot != townRoot {
		t.Errorf("red-main TownRoot = %q, want the daemon's town root %q", rm.TownRoot, townRoot)
	}
	// The writers touch the stamp under the town root they resolve; reading it
	// back through the worker's own field is what proves the two roots name the
	// same directory rather than merely holding equal strings.
	now := time.Now()
	if err := land.TouchReadyStamp(townRoot, w.Rig, now); err != nil {
		t.Fatalf("TouchReadyStamp: %v", err)
	}
	stamp, err := land.ReadyStamp(w.TownRoot, w.Rig)
	if err != nil {
		t.Fatalf("ReadyStamp under the worker's TownRoot: %v", err)
	}
	if stamp.IsZero() {
		t.Fatal("the worker reads no stamp where the ready-label writers wrote one; its TownRoot is not the writers' town root")
	}
}

func TestLandingWorkerConfigDefaults(t *testing.T) {
	t.Parallel()
	if IsPatrolEnabled(nil, "landing_worker") {
		t.Fatal("landing_worker enabled with no config; it must be opt-in")
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}
	if IsPatrolEnabled(cfg, "landing_worker") {
		t.Fatal("landing_worker enabled with no entry")
	}
	if landingWorkerInterval(cfg) != defaultLandingWorkerInterval || landingRigLandTimeout(cfg) != 30*time.Minute {
		t.Fatal("defaults not applied")
	}
	cfg.Patrols.LandingWorker = &LandingWorkerConfig{Enabled: true, IntervalStr: "2m", Rigs: []string{"gastown"}}
	if !IsPatrolEnabled(cfg, "landing_worker") || landingWorkerInterval(cfg) != 2*time.Minute {
		t.Fatal("configured values not applied")
	}
	if got := landingWorkerRigs(cfg, []string{"beads", "gastown", "hm"}); len(got) != 1 || got[0] != "gastown" {
		t.Fatalf("rigs = %v", got)
	}
}

// TestCandidateWait: the default for an unset wait, the set value otherwise (gt-ob6nbx).
func TestCandidateWait(t *testing.T) {
	t.Parallel()
	unset := candidateWait(&land.CandidateGate{})
	set := candidateWait(&land.CandidateGate{WaitTimeout: 7 * time.Minute})
	if unset != land.DefaultCandidateWaitTimeout || set != 7*time.Minute {
		t.Fatalf("candidateWait = (%s unset, %s set); want the default %s and 7m", unset, set, land.DefaultCandidateWaitTimeout)
	}
}

// TestLandingRigLandTimeout: every rig lands through Forgejo CI, so its
// deadline is the whole pipeline — the CI wait, the om review and the merge —
// and follows the rig's om_timeout (gt-fn9e6.26, gt-fn9e6.32).
func TestLandingRigLandTimeout(t *testing.T) {
	t.Parallel()
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		LandingWorker: &LandingWorkerConfig{Enabled: true},
	}}
	if got, want := landingRigLandTimeout(cfg), 30*time.Minute; got != want {
		t.Fatalf("deadline = %s, want %s (CI 20m + om 5m + merge slack 5m)", got, want)
	}
	cfg.Patrols.LandingWorker.OMTimeoutStr = "12m"
	if got, want := landingRigLandTimeout(cfg), 37*time.Minute; got != want {
		t.Fatalf("with om_timeout 12m: deadline = %s, want %s", got, want)
	}
	// The candidate gate's stage budget follows the CI wait.
	if got, want := landingCIBudget(), 20*time.Minute+land.DefaultCandidateCallTimeout; got != want {
		t.Fatalf("landingCIBudget() = %s, want %s", got, want)
	}
}

func TestPruneLandingLogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	old, fresh := filepath.Join(root, "land-old"), filepath.Join(root, "land-new")
	for _, d := range []string{old, fresh} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-landingLogRetention - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	pruneLandingLogs(root, time.Now())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old log dir kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh log dir removed")
	}
}

func TestLandingReviewOnByDefault(t *testing.T) {
	t.Parallel()
	if !landingReviewEnabled(nil) || !landingReviewEnabled(&DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{Enabled: true}}}) {
		t.Fatal("om review must be on unless explicitly disabled")
	}
	off := false
	if landingReviewEnabled(&DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{Review: &off}}}) {
		t.Fatal("review:false did not disable the review")
	}
}

func TestResolveOMPath(t *testing.T) {
	t.Parallel()
	missing := func(string) (string, error) { return "", os.ErrNotExist }
	onPath := func(string) (string, error) { return "/usr/local/bin/om", nil }
	if got := resolveOMPath("/opt/om", onPath, "/Users/x"); got != "/opt/om" {
		t.Errorf("configured: %s", got)
	}
	if got := resolveOMPath("", onPath, "/Users/x"); got != "/usr/local/bin/om" {
		t.Errorf("on PATH: %s", got)
	}
	if got := resolveOMPath("", missing, "/Users/x"); got != "/Users/x/go/bin/om" {
		t.Errorf("fallback: %s", got)
	}
}

func TestRigPostLandCommandReadsRigSettingsOnly(t *testing.T) {
	t.Parallel()
	rigPath := t.TempDir()
	if got := rigPostLandCommand(rigPath); got != "" {
		t.Fatalf("no settings: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`
	if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := rigPostLandCommand(rigPath); got != "make test-slow" {
		t.Fatalf("post_land_command = %q", got)
	}
}

// TestRigPostLandStatusContextReadsRigSettingsOnly: the setting decides what
// counts as red main, so it comes from the rig's own settings/config.json and
// never from repo-committed content (gt-gg9hv.7.1).
func TestRigPostLandStatusContextReadsRigSettingsOnly(t *testing.T) {
	t.Parallel()
	rigPath := t.TempDir()
	if got := rigPostLandStatusContext(rigPath); got != "" {
		t.Fatalf("no settings: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"rig-settings","version":1,"merge_queue":{"post_land_status_context":" ci / post-land (push) "}}`
	if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := rigPostLandStatusContext(rigPath); got != "ci / post-land (push)" {
		t.Fatalf("post_land_status_context = %q", got)
	}
}

func TestApplyUpstreamSetsTheUpstreamAndTheSkippingCheck(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeRigSettingsFile(t, town, "rig", `{"type":"rig-settings","version":1,"merge_queue":{"upstream":{"url":"https://git.example.com/org/repo.git","branch":"main"}}}`)
	lander := newRigLander(filepath.Join(town, "rig"), town)
	applyUpstream(lander, filepath.Join(town, "rig"), func(string, ...any) { t.Error("logged a valid upstream") })
	if lander.Upstream == nil || *lander.Upstream != (land.Upstream{URL: "https://git.example.com/org/repo.git", Branch: "main"}) || len(lander.RangeChecks) != 2 {
		t.Fatalf("Upstream = %+v, %d range checks; want the rig's url and branch and 2", lander.Upstream, len(lander.RangeChecks))
	}
}

func TestApplyUpstreamKeepsTheLanderWithNoUpstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"no settings file", ""},
		{"no upstream key", `{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test"}}`},
	} {
		town := t.TempDir()
		if tc.body != "" {
			writeRigSettingsFile(t, town, "rig", tc.body)
		}
		lander := newRigLander(filepath.Join(town, "rig"), town)
		applyUpstream(lander, filepath.Join(town, "rig"), func(string, ...any) { t.Errorf("%s: logged with no upstream", tc.name) })
		if lander.Upstream != nil || len(lander.RangeChecks) != 2 {
			t.Fatalf("%s: Upstream = %+v, %d range checks; want nil and 2", tc.name, lander.Upstream, len(lander.RangeChecks))
		}
	}
}

func TestRigUpstreamInvalidSettingsFileIsLoggedOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeRigSettingsFile(t, town, "rig", `{not json`)
	lander := newRigLander(filepath.Join(town, "rig"), town)
	var logs []string
	applyUpstream(lander, filepath.Join(town, "rig"), func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	if lander.Upstream != nil || len(lander.RangeChecks) != 2 {
		t.Fatalf("Upstream = %+v, %d range checks; want nil and 2", lander.Upstream, len(lander.RangeChecks))
	}
	if n := strings.Count(strings.Join(logs, "\n"), "merge_queue.upstream ignored"); n != 1 {
		t.Fatalf("merge_queue.upstream ignored logged %d times; want once: %q", n, logs)
	}
}

// TestRigFollowupsEnabledReadsRigSettingsOnly: the follow-up feed files beads,
// so it is off unless the rig's own settings/config.json turns it on (gt-s01pn).
func TestRigFollowupsEnabledReadsRigSettingsOnly(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, rigPath, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("no settings file", func(t *testing.T) {
		t.Parallel()
		on, err := rigFollowupsEnabled(t.TempDir())
		if err != nil || on {
			t.Fatal("the feed is on, or unreadable, with no settings file")
		}
	})
	t.Run("settings without a landing block", func(t *testing.T) {
		t.Parallel()
		rigPath := t.TempDir()
		write(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_command":"make test-slow"}}`)
		if on, err := rigFollowupsEnabled(rigPath); err != nil || on {
			t.Fatal("the feed is on, or unreadable, without a landing block")
		}
	})
	t.Run("an empty landing block", func(t *testing.T) {
		t.Parallel()
		rigPath := t.TempDir()
		write(t, rigPath, `{"type":"rig-settings","version":1,"landing":{}}`)
		if on, err := rigFollowupsEnabled(rigPath); err != nil || on {
			t.Fatal("the feed is on, or unreadable, with landing.followups unset")
		}
	})
	t.Run("landing.followups true", func(t *testing.T) {
		t.Parallel()
		rigPath := t.TempDir()
		write(t, rigPath, `{"type":"rig-settings","version":1,"landing":{"followups":true}}`)
		if on, err := rigFollowupsEnabled(rigPath); err != nil || !on {
			t.Fatal("the feed is off, or unreadable, with landing.followups true")
		}
	})
}

// TestRigFollowupBackpressureReadsRigSettingsOnly: the bound decides when the
// feed stops filing beads, so it comes from the rig's own settings/config.json
// and an unset one is the feed's default rather than a value from merged repo
// content (gt-4ty22).
func TestRigFollowupBackpressureReadsRigSettingsOnly(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, rigPath, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{name: "no settings file", want: 0},
		{name: "settings without a merge queue block", body: `{"type":"rig-settings","version":1,"landing":{"followups":true}}`, want: 0},
		{name: "an empty merge queue block", body: `{"type":"rig-settings","version":1,"merge_queue":{}}`, want: 0},
		{name: "a bound", body: `{"type":"rig-settings","version":1,"merge_queue":{"followup_backpressure":12}}`, want: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rigPath := t.TempDir()
			if tc.body != "" {
				write(t, rigPath, tc.body)
			}
			got := rigFollowupBackpressure(rigPath)
			if got != tc.want {
				t.Errorf("rigFollowupBackpressure() = %d, want %d", got, tc.want)
			}
			// Whatever the file says, the feed reads a bound that stops it.
			if land.FollowupBackpressureOrDefault(got) <= 0 {
				t.Errorf("the feed resolves %d to no bound at all", got)
			}
		})
	}
}

// TestRigFollowupBudgetPercentReadsRigSettingsOnly: the weekly budget decides
// how many beads the feed files, so it comes from the rig's own
// settings/config.json and an unset one is the feed's default rather than a
// value from merged repo content (gt-wwpfo7).
func TestRigFollowupBudgetPercentReadsRigSettingsOnly(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, rigPath, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(rigPath, "settings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rigPath, "settings", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{name: "no settings file", want: 0},
		{name: "settings without a merge queue block", body: `{"type":"rig-settings","version":1,"landing":{"followups":true}}`, want: 0},
		{name: "an empty merge queue block", body: `{"type":"rig-settings","version":1,"merge_queue":{}}`, want: 0},
		{name: "a share", body: `{"type":"rig-settings","version":1,"merge_queue":{"followup_budget_percent":12}}`, want: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rigPath := t.TempDir()
			if tc.body != "" {
				write(t, rigPath, tc.body)
			}
			got, err := rigFollowupBudgetPercent(rigPath)
			if err != nil {
				t.Fatalf("rigFollowupBudgetPercent() error = %v; want nil", err)
			}
			if got != tc.want {
				t.Errorf("rigFollowupBudgetPercent() = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestNewRigLandingWorker_WiresTheFollowupBudget drives the budget through
// worker construction; a share the loader refuses leaves the feed off with one
// escalation naming the settings file (gt-sgy4a9).
func TestNewRigLandingWorker_WiresTheFollowupBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, settings string
		want           int // 0 means the loader refuses the share
	}{
		{"a configured share", `{"type":"rig-settings","version":1,"landing":{"followups":true},"merge_queue":{"followup_budget_percent":12}}`, 12},
		{"a share the loader refuses", `{"type":"rig-settings","version":1,"landing":{"followups":true},"merge_queue":{"followup_budget_percent":101}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
			writeRigsJSON(t, townRoot, []string{"gastown"})
			settingsPath := writeRigSettingsFile(t, townRoot, "gastown", tc.settings)
			d := newForgejoPromoteDaemon(t, townRoot, "")
			w, err := d.newRigLandingWorker("gastown")
			if err != nil {
				t.Fatalf("newRigLandingWorker: %v; the budget governs only the feed, so landing keeps running", err)
			}
			lander, ok := w.Lander.(*land.Lander)
			if !ok {
				t.Fatalf("worker Lander = %T, want *land.Lander", w.Lander)
			}
			if tc.want != 0 {
				if lander.FollowupBudgetPercent != tc.want {
					t.Errorf("worker Lander FollowupBudgetPercent = %d, want the rig's configured %d", lander.FollowupBudgetPercent, tc.want)
				}
				return
			}
			if lander.Followups != nil {
				t.Fatal("the feed is wired on a budget the loader refused; it would file under the default share")
			}
			rec, ok := d.notifier.(*notifyfake.Recorder)
			if !ok {
				t.Fatalf("daemon notifier = %T, want *notifyfake.Recorder", d.notifier)
			}
			if esc := rec.Escalations(); len(esc) != 1 {
				t.Fatalf("escalations = %+v, want exactly one naming the unreadable settings file", esc)
			} else if !strings.Contains(esc[0].Escalation.Reason, settingsPath) {
				t.Errorf("escalation reason %q does not name %s", esc[0].Escalation.Reason, settingsPath)
			}
		})
	}
}

// followupSwitchWorker starts the gastown rig's landing worker over a settings
// file holding settings, and returns the town root and the worker's Lander.
func followupSwitchWorker(t *testing.T, settings string) (string, *land.Lander) {
	t.Helper()
	townRoot := t.TempDir()
	promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	writeRigSettingsFile(t, townRoot, "gastown", settings)
	w, err := newForgejoPromoteDaemon(t, townRoot, "").newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("worker Lander = %T, want *land.Lander", w.Lander)
	}
	return townRoot, lander
}

// TestNewRigLandingWorker_WiresTheFollowupSwitch: a worker started with
// landing.followups off is still wired, and its switch rereads the settings,
// so a change takes effect at the next landing with no restart (gt-s01pn).
func TestNewRigLandingWorker_WiresTheFollowupSwitch(t *testing.T) {
	t.Parallel()
	const off = `{"type":"rig-settings","version":1,"landing":{"followups":false}}`
	const on = `{"type":"rig-settings","version":1,"landing":{"followups":true}}`
	townRoot, lander := followupSwitchWorker(t, off)
	if lander.Followups == nil || lander.FollowupSwitch == nil {
		t.Fatal("the feed is unwired with landing.followups off at start; a later change could not reach it")
	}
	for _, step := range []struct {
		settings string
		want     bool
	}{{on, true}, {off, false}} {
		writeRigSettingsFile(t, townRoot, "gastown", step.settings)
		if got, err := lander.FollowupSwitch(); err != nil || got != step.want {
			t.Errorf("FollowupSwitch() = %v, %v; want %v, nil", got, err, step.want)
		}
	}
}

// TestNewRigLandingWorker_WiresSourceSections: the wired worker's
// SourceSections returns a fake bead's Constraints and Gate, "" for a section
// the bead lacks, and the error of a failed Show (gt-tmdnp9).
func TestNewRigLandingWorker_WiresSourceSections(t *testing.T) {
	t.Parallel()
	const constraints = "Keep the nil check in place."
	const gate = "go vet ./internal/daemon"
	for _, tc := range []struct {
		name, description, wantConstraints, wantGate, wantErr string
		fail                                                  bool
	}{
		{"both sections", "## Goal\nship it\n\n## Constraints\n" + constraints + "\n\n## Gate\n" + gate + "\n", constraints, gate, "", false},
		{"no gate section", "## Goal\nship it\n\n## Constraints\n" + constraints + "\n", constraints, "", "", false},
		{"a failed show", "", "", "", "bead gone", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
			writeRigsJSON(t, townRoot, []string{"gastown"})
			writeRigSettingsFile(t, townRoot, "gastown", `{"type":"rig-settings","version":1,"landing":{"followups":true}}`)
			d := newForgejoPromoteDaemon(t, townRoot, "")
			rig := beadsfake.New()
			rig.Seed(beads.Issue{ID: "gt-src", Title: "work", Description: tc.description, Status: "open", Type: "task"})
			d.landingBeads = rig
			if tc.fail {
				d.landingBeads = failedShow{rig}
			}
			w, err := d.newRigLandingWorker("gastown")
			if err != nil {
				t.Fatalf("newRigLandingWorker: %v", err)
			}
			lander, ok := w.Lander.(*land.Lander)
			if !ok || lander.SourceSections == nil {
				t.Fatalf("worker Lander = %T; want *land.Lander with SourceSections", w.Lander)
			}
			gotConstraints, gotGate, err := lander.SourceSections("gt-src")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("SourceSections error = %v; want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("SourceSections: %v", err)
			}
			if gotConstraints != tc.wantConstraints || gotGate != tc.wantGate {
				t.Errorf("SourceSections = (%q, %q); want (%q, %q)", gotConstraints, gotGate, tc.wantConstraints, tc.wantGate)
			}
		})
	}
}

// TestRigFollowupSwitchFailedReadKeepsLastValue: a failed read returns the last
// value read with its error, so an off feed never turns on because a settings
// file did not load (gt-s01pn).
func TestRigFollowupSwitchFailedReadKeepsLastValue(t *testing.T) {
	t.Parallel()
	const off = `{"type":"rig-settings","version":1,"landing":{"followups":false}}`
	const on = `{"type":"rig-settings","version":1,"landing":{"followups":true}}`
	const broken = `{"type":"rig-settings","version":1,"landing":`
	townRoot, lander := followupSwitchWorker(t, off)
	if lander.FollowupSwitch == nil {
		t.Fatal("the feed has no switch to read")
	}
	for _, step := range []struct {
		settings string
		want     bool
		wantErr  bool
	}{{off, false, false}, {broken, false, true}, {on, true, false}, {broken, true, true}, {off, false, false}} {
		writeRigSettingsFile(t, townRoot, "gastown", step.settings)
		if got, err := lander.FollowupSwitch(); got != step.want || (err != nil) != step.wantErr {
			t.Errorf("FollowupSwitch() = %v, %v; want %v, error %v", got, err, step.want, step.wantErr)
		}
	}
}

// TestFollowupBackpressureAlertOnceADay: the feed's backpressure item reaches
// the operator once a day per rig — the bound holds findings back on every
// landing until the open count falls, and a landing rate is not a news rate
// (gt-4ty22).
func TestFollowupBackpressureAlertOnceADay(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	clk := clockwork.NewFakeClockAt(now)
	d.clock = clk
	alert := d.followupBackpressureAlert("gastown")

	alert("40 om-followup beads are open")
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one", got)
	}
	if want := (notify.Escalation{Severity: "low", Description: "landing_worker: 40 om-followup beads are open",
		Reason: "40 om-followup beads are open", Fingerprint: "followup-backpressure:gastown"}); got[0].Escalation != want {
		t.Errorf("escalation = %+v\nwant            %+v", got[0].Escalation, want)
	}
	// The next landing the same day is held back the same way and says nothing
	// more; one a day is what keeps the item from being noise.
	alert("40 om-followup beads are open")
	if got := rec.Escalations(); len(got) != 1 {
		t.Fatalf("escalations for two landings in a day = %+v, want one", got)
	}
	clk.Advance(followupBackpressureAlertEvery)
	alert("40 om-followup beads are open")
	if got := rec.Escalations(); len(got) != 2 {
		t.Fatalf("escalations the next day = %+v, want two", got)
	}
}

// TestFollowupBackpressureAlertLogsADeliveryThatFailed: the item is the only
// place the findings the bound held back are visible, so an escalation that
// never arrived is logged rather than dropped (gt-4ty22).
func TestFollowupBackpressureAlertLogsADeliveryThatFailed(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (bd: database not found)"))
	var out lockedBuffer
	d.logger = log.New(&out, "", 0)
	clk := newFixedClock()
	d.clock = clk

	// A refused escalation retries with the daemon's own backoff.
	runOnClock(t, clk, time.Second, func() {
		d.followupBackpressureAlert("gastown")("40 om-followup beads are open")
	})

	if !strings.Contains(out.String(), "the follow-up backpressure item was not raised") {
		t.Errorf("log = %q, want the failed delivery named", out.String())
	}
}

// TestAcceptedRiskAlertRaisesAKeyedMediumItem: the overseer sees an accepted
// risk as a MEDIUM escalation keyed by the bead and head the review judged, so
// a repeat of that review keeps one item (gt-tvhg8).
func TestAcceptedRiskAlertRaisesAKeyedMediumItem(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	const key, message = "accepted-risk:gt-x:abc1234", "om review of gt-x at abc1234 used 1 accepted risk(s)"
	if err := d.acceptedRiskAlert()(key, message); err != nil {
		t.Fatalf("alert: %v", err)
	}
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one", got)
	}
	if got[0].Escalation.Severity != "MEDIUM" || got[0].Escalation.Fingerprint != key || got[0].Escalation.Reason != message {
		t.Errorf("escalation = %+v, want MEDIUM keyed %q with the message", got[0].Escalation, key)
	}
}

// TestAcceptedRiskAlertReturnsADeliveryThatFailed: the lander logs a failed
// attention item, so the adapter hands the delivery error back instead of
// swallowing it (gt-tvhg8).
func TestAcceptedRiskAlertReturnsADeliveryThatFailed(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (bd: database not found)"))
	clk := newFixedClock()
	d.clock = clk
	var err error
	runOnClock(t, clk, time.Second, func() {
		err = d.acceptedRiskAlert()("accepted-risk:gt-x:abc1234", "om review of gt-x used 1 accepted risk(s)")
	})
	if err == nil || !strings.Contains(err.Error(), "database not found") {
		t.Errorf("alert error = %v, want the refused delivery", err)
	}
}

// TestLandingWorkerRaisesAcceptedRiskToTheSink: a landing that used an accepted
// risk raises the MEDIUM attention item the overseer sees (gt-gskrk).
func TestLandingWorkerRaisesAcceptedRiskToTheSink(t *testing.T) {
	t.Parallel()
	const rigName = "testrig"
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC))
	rec := newSignalingNotifier()
	w := forgejoLandingWorker(t, rigName, clk, rec)
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("worker lander = %T, want *land.Lander", w.Lander)
	}
	if lander.AcceptedRiskAlert == nil {
		t.Fatal("worker lander has no AcceptedRiskAlert; an accepted risk raises no attention item")
	}
	const key, message = "accepted-risk:gt-x:abc1234", "om review of gt-x at abc1234 used 1 accepted risk(s)"
	if err := lander.AcceptedRiskAlert(key, message); err != nil {
		t.Fatalf("alert: %v", err)
	}
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one", got)
	}
	if got[0].Escalation.Severity != "MEDIUM" || got[0].Escalation.Fingerprint != key || got[0].Escalation.Reason != message {
		t.Errorf("escalation = %+v, want MEDIUM keyed %q with the message", got[0].Escalation, key)
	}
}

// TestFollowupBeadsFilesAndListsOverTheClient: the adapter is the whole bridge
// between the feed's own types and bd's — a spec becomes one create, and the
// list returns the labeled beads of every status, which is the set the next
// landing de-duplicates against (gt-s01pn).
func TestFollowupBeadsFilesAndListsOverTheClient(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	var feed land.FollowupBeads = followupBeads{client: bd}
	bd.Seed(
		beads.Issue{ID: "gt-closed", Title: "Found: an older finding", Status: "closed", Type: "task",
			Labels: []string{land.FollowUpLabel}},
		beads.Issue{ID: "gt-other", Title: "not a follow-up", Status: "open", Type: "task", Labels: []string{"gt:bug"}},
	)
	id, err := feed.CreateFollowup(land.FollowupSpec{
		Title: "Found: swap the nil check", Body: "## Goal\nthe nil check is swapped\n",
		Labels: []string{land.FollowUpLabel, land.Fingerprint("internal/land/note.go", "swap the nil check")}, Priority: 3,
	})
	if err != nil {
		t.Fatalf("CreateFollowup: %v", err)
	}
	issue, err := bd.Show(id)
	if err != nil {
		t.Fatalf("Show(%s): %v", id, err)
	}
	if issue.Title != "Found: swap the nil check" || issue.Priority != 3 || issue.Status != "open" {
		t.Errorf("filed bead = %+v, want the spec's title at priority 3, open", issue)
	}
	if !beads.HasLabel(issue, land.FollowUpLabel) {
		t.Errorf("filed bead labels = %v, want %s", issue.Labels, land.FollowUpLabel)
	}
	existing, err := feed.ListFollowups(land.FollowUpLabel)
	if err != nil {
		t.Fatalf("ListFollowups: %v", err)
	}
	var got []string
	for _, e := range existing {
		got = append(got, e.ID)
	}
	slices.Sort(got)
	if want := []string{"gt-closed", id}; !slices.Equal(got, want) {
		t.Errorf("ListFollowups ids = %v, want %v (open and closed, and nothing unlabeled)", got, want)
	}
	for _, e := range existing {
		if e.ID == "gt-closed" && e.Status != "closed" {
			t.Errorf("closed bead came back as %q", e.Status)
		}
	}
}

// TestFollowupBeadsListsCreatedAt: the feed carries when each existing follow-up
// bead was filed, parsed from its created_at; a created_at that does not parse
// leaves the zero time and the bead is still listed.
func TestFollowupBeadsListsCreatedAt(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	var feed land.FollowupBeads = followupBeads{client: bd}
	const filed = "2026-11-17T09:30:00.123456789Z"
	bd.Seed(
		beads.Issue{ID: "gt-filed", Title: "Found: a dated finding", Status: "open", Type: "task",
			CreatedAt: filed, Labels: []string{land.FollowUpLabel}},
		beads.Issue{ID: "gt-undated", Title: "Found: a finding with a bad stamp", Status: "closed", Type: "task",
			CreatedAt: "last tuesday", Labels: []string{land.FollowUpLabel}},
	)
	existing, err := feed.ListFollowups(land.FollowUpLabel)
	if err != nil {
		t.Fatalf("ListFollowups: %v", err)
	}
	if len(existing) != 2 {
		t.Fatalf("ListFollowups returned %d beads, want 2", len(existing))
	}
	want, err := time.Parse(time.RFC3339Nano, filed)
	if err != nil {
		t.Fatalf("parse fixture %q: %v", filed, err)
	}
	created := make(map[string]time.Time)
	for _, e := range existing {
		created[e.ID] = e.CreatedAt
	}
	if got := created["gt-filed"]; !got.Equal(want) {
		t.Errorf("gt-filed CreatedAt = %v, want %v", got, want)
	}
	if got := created["gt-undated"]; !got.IsZero() {
		t.Errorf("gt-undated CreatedAt = %v, want the zero time for an unparseable created_at", got)
	}
}

// TestFollowupBeadsAssigneeAndClose: ListFollowups carries Assignee and CloseFollowup records the reason through the store's close (gt-3wjmmr).
func TestFollowupBeadsAssigneeAndClose(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	bd.Seed(beads.Issue{ID: "gt-b", Status: "open", Type: "task", Labels: []string{land.FollowUpLabel}}, beads.Issue{ID: "gt-a", Status: "open", Type: "task", Assignee: "somepolecat", Labels: []string{land.FollowUpLabel}})
	feed := followupBeads{client: bd}
	existing, err := feed.ListFollowups(land.FollowUpLabel)
	if err != nil {
		t.Fatalf("ListFollowups: %v", err)
	}
	if len(existing) != 2 || existing[0].Assignee != "somepolecat" || existing[1].Assignee != "" {
		t.Fatalf("ListFollowups = %+v, want assignee somepolecat on gt-a and empty on gt-b", existing)
	}
	const reason = "no-changes: not vetted within 3 days; the finding stays in om's record"
	if err := feed.CloseFollowup("gt-b", reason); err != nil {
		t.Fatalf("CloseFollowup: %v", err)
	}
	issue, err := bd.Show("gt-b")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if issue.Status != "closed" || issue.CloseReason != reason {
		t.Errorf("gt-b = %s %q, want closed with the reason", issue.Status, issue.CloseReason)
	}
}

// TestFollowupBeadsFilesTheAcceptanceField: the filed bead's acceptance field is
// the spec's Acceptance, the box lines gt done reads, so a follow-up filed
// without it leaves the worker nothing to tick (gt-ejsl5v).
func TestFollowupBeadsFilesTheAcceptanceField(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	var feed land.FollowupBeads = followupBeads{client: bd}
	const acceptance = "- [ ] Finding resolved: swap the nil check (internal/land/note.go:230)\n" +
		"- [ ] Finding resolved: name the error (internal/land/note.go)"
	id, err := feed.CreateFollowup(land.FollowupSpec{
		Title: "Found: swap the nil check", Body: "## Acceptance\n" + acceptance + "\n",
		Acceptance: acceptance, Labels: []string{land.FollowUpLabel}, Priority: 3,
	})
	if err != nil {
		t.Fatalf("CreateFollowup: %v", err)
	}
	issue, err := bd.Show(id)
	if err != nil {
		t.Fatalf("Show(%s): %v", id, err)
	}
	if issue.AcceptanceCriteria != acceptance {
		t.Errorf("filed acceptance field = %q, want %q", issue.AcceptanceCriteria, acceptance)
	}
}

// TestFollowupFindingsReachTheStoredAcceptanceField: the findings a landing earns
// go through the feed's own spec path and the daemon's bead client, and the bead
// the store holds carries the acceptance field its body's Acceptance section
// lists. The two halves of gt-ejsl5v each have a test; this is the join between
// them (gt-4unmqk). It checks FollowupPlans' Spec, which is the bundleSpec the
// feed files (gt-4x669z).
func TestFollowupFindingsReachTheStoredAcceptanceField(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	var feed land.FollowupBeads = followupBeads{client: bd}
	work := land.Work{BeadID: "gt-abc", Rig: "gastown"}
	res := land.Result{LandedCommit: "0123abcd", Verdict: land.Verdict{Verdict: "approve", Score: 0.8}}
	findings := []land.FollowupCandidate{
		{ID: "3", Severity: "minor", Path: "internal/land/note.go", Line: 230, Title: "swap the nil check",
			Detail: "internal/land/note.go:230 swap the nil check"},
		{ID: "4", Severity: "minor", Path: "internal/land/note_test.go", Title: "document the hook",
			Detail: "internal/land/note_test.go document the hook"},
	}
	plans := land.FollowupPlans(work, res, time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), findings)
	if len(plans) != 1 {
		t.Fatalf("FollowupPlans built %d plans, want one for two findings in one package", len(plans))
	}
	id, err := feed.CreateFollowup(plans[0].Spec)
	if err != nil {
		t.Fatalf("CreateFollowup: %v", err)
	}
	issue, err := bd.Show(id)
	if err != nil {
		t.Fatalf("Show(%s): %v", id, err)
	}
	section := strings.TrimSpace(specdispatch.Sections(issue.Description)["acceptance"])
	if section == "" {
		t.Fatalf("the stored body has no acceptance section:\n%s", issue.Description)
	}
	if issue.AcceptanceCriteria != section {
		t.Errorf("stored acceptance field = %q, want the body's acceptance section %q", issue.AcceptanceCriteria, section)
	}
}

// The landing work root must never be under the town root: internal/git
// refuses worktree targets there, which failed every landing on 2026-09-30.
func TestLandingWorkRootIsOutsideTheTownRoot(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	root, err := landingWorkRoot("", town, "gastown")
	if err != nil {
		t.Fatalf("default work root: %v", err)
	}
	if landingPathWithin(root, town) {
		t.Fatalf("default work root %s is under the town root %s", root, town)
	}
	if filepath.Base(root) != "gastown" || !strings.Contains(root, fmt.Sprintf("gt-landing-%d", os.Getuid())) {
		t.Fatalf("default work root %s is not uid- and rig-scoped", root)
	}

	for _, bad := range []string{filepath.Join(town, ".runtime", "landing-work"), town} {
		if _, err := landingWorkRoot(bad, town, "gastown"); err == nil || !strings.Contains(err.Error(), "under the town root") {
			t.Errorf("work_root %s: err = %v; want a refusal naming the town root", bad, err)
		}
	}
	if _, err := landingWorkRoot("relative/dir", town, "gastown"); err == nil {
		t.Error("a relative work_root was accepted")
	}
	outside := t.TempDir()
	if got, err := landingWorkRoot(outside, town, "gastown"); err != nil || got != filepath.Join(outside, "gastown") {
		t.Errorf("work_root outside the town: %s, %v", got, err)
	}
}

// A work root spelled through a symlink into the town root is refused too.
func TestLandingWorkRootRefusesASymlinkIntoTheTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(town, link); err != nil {
		t.Fatal(err)
	}
	if _, err := landingWorkRoot(filepath.Join(link, "work"), town, "gastown"); err == nil {
		t.Fatal("a work_root reaching the town root through a symlink was accepted")
	}
}

// gitRemote reads the landing target on origin: the branch tip there, and
// whether a commit is on it after fetching the target.
func TestGitRemoteReadsTheTargetOnOrigin(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	root := t.TempDir()
	origin, bare := filepath.Join(root, "origin.git"), filepath.Join(root, ".repo.git")
	f.InitBare(t, origin)
	seed := f.Commit(t, origin, "main", "seed", map[string]string{"a.txt": "a\n"})
	if err := f.Open(root).CloneBareWithBranch(origin, bare, "main"); err != nil {
		t.Fatal(err)
	}
	landed := f.Commit(t, origin, "main", "landed", map[string]string{"b.txt": "b\n"})
	r := gitRemote{g: f.OpenBranchRepo(bare), remote: "origin"}

	if tip, err := r.BranchTip("main"); err != nil || tip != landed {
		t.Fatalf("BranchTip(main) = %q, %v; want origin's tip %s", tip, err, landed)
	}
	for _, c := range []string{seed, landed} {
		if on, err := r.Contains("main", c); err != nil || !on {
			t.Errorf("Contains(main, %s) = %v, %v; want true once the target is fetched", c, on, err)
		}
	}
	if on, err := r.Contains("main", strings.Repeat("e", 40)); err != nil || on {
		t.Errorf("Contains(main, unknown) = %v, %v; want false and no error", on, err)
	}
	if on, err := r.Contains("no-such-target", seed); err == nil || on {
		t.Errorf("Contains(missing target) = %v, %v; want an error, never a no", on, err)
	}
}

// BranchLandedOn is the leftover sweep's merge test on origin: it brings a
// polecat branch into the rig repo and reads its work as landed when the
// patch is on the target even though the commit id is not (a queue that
// rebases rewrites it), and as unproven when the repository lacks the
// commit (gt-xz4ir). The target is fetched once by the sweep, before its
// first merge test, so this test fetches it as the sweep would (gt-mcs1uj).
func TestGitRemoteBranchLandedOn(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	root := t.TempDir()
	origin, bare := filepath.Join(root, "origin.git"), filepath.Join(root, ".repo.git")
	f.InitBare(t, origin)
	seed := f.Commit(t, origin, "main", "seed", map[string]string{"a.txt": "a\n"})
	if err := f.Open(root).CloneBareWithBranch(origin, bare, "main"); err != nil {
		t.Fatal(err)
	}
	f.SetRef(t, origin, "refs/heads/polecat/opal/gt-abc+x1", seed)
	branchTip := f.Commit(t, origin, "polecat/opal/gt-abc+x1", "work on the branch", map[string]string{"b.txt": "b\n"})
	// The same work on the target, as the queue landed it: another commit id,
	// the same patch.
	f.Commit(t, origin, "main", "work, rebased by the queue", map[string]string{"b.txt": "b\n"})
	f.SetRef(t, origin, "refs/heads/polecat/opal/gt-xyz+x1", seed)
	f.Commit(t, origin, "polecat/opal/gt-xyz+x1", "work nobody landed", map[string]string{"c.txt": "c\n"})
	r := gitRemote{g: f.OpenBranchRepo(bare), remote: "origin"}
	if err := r.FetchTarget("main"); err != nil {
		t.Fatalf("FetchTarget = %v", err)
	}

	if on, err := r.BranchLandedOn("main", "polecat/opal/gt-abc+x1", branchTip); err != nil || !on {
		t.Fatalf("BranchLandedOn(landed patch) = %v, %v; want true", on, err)
	}
	if on, err := r.BranchLandedOn("main", "polecat/opal/gt-xyz+x1", f.Ref(origin, "refs/heads/polecat/opal/gt-xyz+x1")); err != nil || on {
		t.Fatalf("BranchLandedOn(unlanded branch) = %v, %v; want false and no error", on, err)
	}
	if on, err := r.BranchLandedOn("main", "polecat/opal/gt-abc+x1", strings.Repeat("e", 40)); err != nil || on {
		t.Fatalf("BranchLandedOn(commit the repository lacks) = %v, %v; want false and no error", on, err)
	}
	if at, err := r.CommitTime(branchTip); err != nil || at.IsZero() {
		t.Fatalf("CommitTime = %v, %v; want the fetched tip's committer time", at, err)
	}
}

const sweepBranch = "polecat/opal/gt-abc+x1"
const sweepTargetFetch = "+refs/heads/main:refs/remotes/origin/main"
const sweepBranchFetch = "+refs/heads/" + sweepBranch + ":refs/remotes/origin/" + sweepBranch

var errSweepExistenceRead = errors.New("rev-parse --verify failed")

// sweepRemote is BranchLandedOn's git surface: the refs the repository holds,
// what it fetched, and one existence read it fails.
type sweepRemote struct {
	landingRemoteGit
	held       map[string]bool
	fetches    []string
	lockHeld   bool
	unheld     bool
	failOnRead int // the 1-based existence read that fails, 0 for none
	reads      int
	fetchErr   error
}

func (p *sweepRemote) FetchRefspecWithTimeout(_, refspec string, _ time.Duration) error {
	p.fetches = append(p.fetches, refspec)
	p.unheld = p.unheld || !p.lockHeld
	return p.fetchErr
}

func (p *sweepRemote) RefExists(ref string) (bool, error) {
	if p.reads++; p.failOnRead != 0 && p.reads == p.failOnRead {
		return false, errSweepExistenceRead
	}
	return p.held[ref], nil
}

func (p *sweepRemote) CommitLandedOnTarget(string, string, string) bool { return true }

// BranchLandedOn fetches the branch for a commit the rig repository lacks,
// and nothing for one it holds: the sweep fetches the target itself, once per
// slice, so the merge test never does (gt-k3s82p, gt-mcs1uj). Each branch
// fetch runs under the git lock.
func TestGitRemoteBranchLandedOnFetchesOnlyAMissingBranch(t *testing.T) {
	t.Parallel()
	seed, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tt := range []struct {
		name, commit string
		held         map[string]bool
		want         []string
	}{
		{"held commit", seed, map[string]bool{seed + "^{commit}": true}, nil},
		{"missing commit", tip, nil, []string{sweepBranchFetch}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			probe := &sweepRemote{held: tt.held}
			r := gitRemote{g: probe, remote: "origin", lock: func(fn func() error) error {
				probe.lockHeld = true
				defer func() { probe.lockHeld = false }()
				return fn()
			}}
			if _, err := r.BranchLandedOn("main", sweepBranch, tt.commit); err != nil {
				t.Fatalf("BranchLandedOn = %v", err)
			}
			if !slices.Equal(probe.fetches, tt.want) || probe.unheld {
				t.Errorf("fetches = %v (unheld %v), want %v with the git lock held", probe.fetches, probe.unheld, tt.want)
			}
		})
	}
}

// BranchLandedOn returns a failing existence read as an error and fetches
// nothing before the first one; a commit the branch fetch still does not
// bring is not landed, and no error (gt-k3s82p).
func TestGitRemoteBranchLandedOnMissingCommit(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		failRead int
		wantErr  bool
		want     []string
	}{
		{"first read fails", 1, true, nil},
		{"read after the fetch fails", 2, true, []string{sweepBranchFetch}},
		{"absent after the fetch", 0, false, []string{sweepBranchFetch}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			probe := &sweepRemote{failOnRead: tt.failRead}
			on, err := gitRemote{g: probe, remote: "origin"}.BranchLandedOn("main", sweepBranch, strings.Repeat("e", 40))
			if errors.Is(err, errSweepExistenceRead) != tt.wantErr || (!tt.wantErr && (err != nil || on)) {
				t.Fatalf("BranchLandedOn = %v, %v; want the existence read's error %v", on, err, tt.wantErr)
			}
			if !slices.Equal(probe.fetches, tt.want) {
				t.Errorf("fetches = %v, want %v", probe.fetches, tt.want)
			}
		})
	}
}

// BranchLandedOn returns a failed branch fetch as an error naming the branch,
// never a silent "not landed" answer the sweep would remember and keep
// (gt-k3s82p, gt-mcs1uj).
func TestGitRemoteBranchLandedOnFetchFailure(t *testing.T) {
	t.Parallel()
	fetchErr := errors.New("could not read from remote")
	on, err := gitRemote{g: &sweepRemote{fetchErr: fetchErr}, remote: "origin"}.BranchLandedOn("main", sweepBranch, strings.Repeat("e", 40))
	if on || !errors.Is(err, fetchErr) || !strings.Contains(err.Error(), "fetching "+sweepBranch) {
		t.Fatalf("BranchLandedOn with a failed branch fetch = %v, %v; want false and an error naming %q", on, err, "fetching "+sweepBranch)
	}
}

// FetchTarget brings the target into the rig repository for a sweep of many
// branches: exactly one fetch of the target's refspec, under the git lock, and
// the fetch's error returned (gt-18ivaz).
func TestGitRemoteFetchTarget(t *testing.T) {
	t.Parallel()
	probe := &sweepRemote{}
	r := gitRemote{g: probe, remote: "origin", lock: func(fn func() error) error {
		probe.lockHeld = true
		defer func() { probe.lockHeld = false }()
		return fn()
	}}
	if err := r.FetchTarget("main"); err != nil {
		t.Fatalf("FetchTarget = %v", err)
	}
	if !slices.Equal(probe.fetches, []string{sweepTargetFetch}) || probe.unheld {
		t.Errorf("fetches = %v (unheld %v), want %v with the git lock held", probe.fetches, probe.unheld, sweepTargetFetch)
	}

	fetchErr := errors.New("fetch failed")
	if err := (gitRemote{g: &sweepRemote{fetchErr: fetchErr}, remote: "origin"}).FetchTarget("main"); !errors.Is(err, fetchErr) {
		t.Errorf("FetchTarget with a failing fetch = %v, want the fetch error", err)
	}
}

// gitRemote reaps a landed branch from the rig repository itself, and refuses
// the three it must: a branch that is not at the commit the reap proved, and
// the branches a worktree — or the repository's own HEAD — has checked out
// (gt-kne58, gt-xpmr7).
func TestGitRemoteDeleteLocalBranch(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	root := t.TempDir()
	origin, bare := filepath.Join(root, "origin.git"), filepath.Join(root, ".repo.git")
	wt := filepath.Join(root, "worktree")
	f.InitBare(t, origin)
	f.Commit(t, origin, "main", "seed", map[string]string{"a.txt": "a\n"})
	if err := f.Open(root).CloneBareWithBranch(origin, bare, "main"); err != nil {
		t.Fatal(err)
	}
	// The commit that landed, on the repository's own main as a landing
	// leaves it.
	landed := f.Commit(t, bare, "main", "landed work", map[string]string{"b.txt": "b\n"})
	f.SetRef(t, bare, "refs/heads/polecat/opal/gt-abc+x1", landed)
	// A branch that is not at the commit the reap proved.
	f.Commit(t, bare, "polecat/opal/gt-xyz+x1", "work nobody landed", map[string]string{"c.txt": "c\n"})
	g := f.OpenBranchRepo(bare)
	if err := g.WorktreeAddFromRef(wt, "polecat/opal/gt-wt+x1", "main"); err != nil {
		t.Fatal(err)
	}
	r := gitRemote{g: g, remote: "origin"}

	if tip, err := r.LocalBranchTip("polecat/opal/gt-abc+x1"); err != nil || tip != landed {
		t.Fatalf("LocalBranchTip = %q, %v; want %s", tip, err, landed)
	}
	if tip, err := r.LocalBranchTip("polecat/opal/gt-gone+x1"); err != nil || tip != "" {
		t.Errorf("LocalBranchTip of a branch the repository lacks = %q, %v; want empty", tip, err)
	}

	if deleted, err := r.DeleteLocalBranch("polecat/opal/gt-abc+x1", landed); err != nil || !deleted {
		t.Fatalf("DeleteLocalBranch(at the proven commit) = %v, %v; want the branch deleted", deleted, err)
	}
	if have, _ := g.RefExists("refs/heads/polecat/opal/gt-abc+x1"); have {
		t.Error("the reaped branch is still in the rig repository")
	}
	if deleted, err := r.DeleteLocalBranch("polecat/opal/gt-abc+x1", landed); err != nil || deleted {
		t.Errorf("DeleteLocalBranch(a branch already gone) = %v, %v; want a no-op, never an error", deleted, err)
	}
	// The branch's own tip, read before the delete, is the pin: a branch
	// that moved onto another commit is kept, not dropped.
	moved, err := r.LocalBranchTip("polecat/opal/gt-xyz+x1")
	if err != nil || moved == "" || moved == landed {
		t.Fatalf("LocalBranchTip of the moved branch = %q, %v", moved, err)
	}
	if deleted, err := r.DeleteLocalBranch("polecat/opal/gt-xyz+x1", landed); err == nil || deleted {
		t.Errorf("DeleteLocalBranch(not at the proven commit) = %v, %v; want it kept", deleted, err)
	}
	if have, _ := g.RefExists("refs/heads/polecat/opal/gt-xyz+x1"); !have {
		t.Error("a branch that is not at the proven commit was deleted")
	}
	if deleted, err := r.DeleteLocalBranch("polecat/opal/gt-xyz+x1", moved); err != nil || !deleted {
		t.Errorf("DeleteLocalBranch(at its own tip) = %v, %v; want it deleted", deleted, err)
	}
	if deleted, err := r.DeleteLocalBranch("main", landed); err == nil || deleted {
		t.Errorf("DeleteLocalBranch(main) = %v, %v; want the repository's own branch kept", deleted, err)
	}
	held, err := r.LocalBranchTip("polecat/opal/gt-wt+x1")
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := r.DeleteLocalBranch("polecat/opal/gt-wt+x1", held); err == nil || deleted {
		t.Errorf("DeleteLocalBranch(checked out) = %v, %v; want it kept", deleted, err)
	}
	if have, _ := g.RefExists("refs/heads/polecat/opal/gt-wt+x1"); !have {
		t.Error("a branch a worktree has checked out was deleted")
	}
}

// gitRemote lists the rig repository's local polecat branches contained in the
// fetched target, reading the remote-tracking ref FetchTarget wrote, and
// passes the git read's error through.
func TestGitRemoteMergedPolecatBranches(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	bare := filepath.Join(t.TempDir(), "repo.git")
	f.InitBare(t, bare)
	seed := f.Commit(t, bare, "main", "seed", map[string]string{"a.txt": "a\n"})
	f.SetRef(t, bare, "refs/remotes/origin/main", seed)
	f.SetRef(t, bare, "refs/heads/polecat/opal/gt-abc+x1", seed)
	r := gitRemote{g: f.OpenBranchRepo(bare), remote: "origin"}
	want := []git.LocalBranchTip{{Name: "polecat/opal/gt-abc+x1", Tip: seed}}
	if got, err := r.MergedPolecatBranches("main"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("MergedPolecatBranches = %+v, %v; want %+v", got, err, want)
	}
	if got, err := r.MergedPolecatBranches("nosuch"); err == nil {
		t.Errorf("MergedPolecatBranches(nosuch) = %+v, want an error", got)
	}
}

// The worker's remote is built as production builds it, by the runner reaching
// landingRemoteGitAtWith through newRigLandingWorkerWithExec rather than a
// handle the test builds itself. A branch delete it sends is a push: the
// delete's argv carries `-c core.hooksPath=/dev/null` ahead of push, so a rig's
// tracked pre-push that chains `bd hooks run` cannot fail every delete in a pod
// whose bd gateway refuses that verb (gt-kq221z).
func TestLandingWorkerRemoteBranchDeleteRunsWithHooksOff(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "promote-gastown.key")
	promoteRigConfig(t, townRoot, "gastown", keyFile)
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	var calls [][]string
	runGit := func(c git.ExecCall) (string, string, error) {
		calls = append(calls, c.Args())
		return "", "", nil
	}
	w, err := d.newRigLandingWorkerWithExec("gastown", runGit)
	if err != nil {
		t.Fatalf("newRigLandingWorkerWithExec: %v", err)
	}
	remote, ok := w.Remote.(gitRemote)
	if !ok {
		t.Fatalf("Remote = %T, want the daemon's gitRemote", w.Remote)
	}

	const branch, hash = "polecat/opal/gt-abc+x1", "1111"
	if err := remote.DeleteRemoteBranchIfAt(branch, hash); err != nil {
		t.Fatalf("DeleteRemoteBranchIfAt(%s): %v", branch, err)
	}
	want := []string{"-c", "core.hooksPath=/dev/null", "push",
		"--force-with-lease=refs/heads/" + branch + ":" + hash, remote.remote, ":refs/heads/" + branch}
	for _, got := range calls {
		if slices.Contains(got, "push") {
			if !slices.Equal(got, want) {
				t.Fatalf("the delete's push args = %q, want %q so the rig's pre-push never runs", got, want)
			}
			return
		}
	}
	t.Fatalf("no push recorded through the worker's remote; calls = %q", calls)
}

// A worker built with a test runner refuses the whole-handle seam beside it:
// landingRemoteGitFn returns a finished handle the runner never reaches, so
// honouring it would silently drop the runner and the test would assert on a
// construction production does not run.
func TestNewRigLandingWorkerRefusesARunnerBesideTheHandleSeam(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	d := newForgejoPromoteDaemon(t, townRoot, "")

	runGit := func(c git.ExecCall) (string, string, error) {
		return "", "", nil
	}
	d.landingRemoteGitFn = func(dir string) *git.Git {
		return git.NewGitWithExec(dir, runGit)
	}
	w, err := d.newRigLandingWorkerWithExec("gastown", runGit)
	if err == nil {
		t.Fatalf("newRigLandingWorkerWithExec with a runner beside landingRemoteGitFn = %v, nil; want the rig refused so the runner is not silently dropped", w)
	}
}

// A direct push is seen on origin only: the post-land run fetches the target
// so the worktree can be added at the pushed commit (gt-p2rs0).
func TestPostLandFetchBringsADirectPushIntoTheRigRepo(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	root := t.TempDir()
	origin, bare := filepath.Join(root, "origin.git"), filepath.Join(root, ".repo.git")
	f.InitBare(t, origin)
	seed := f.Commit(t, origin, "main", "seed", map[string]string{"a.txt": "a\n"})
	if err := f.Open(root).CloneBareWithBranch(origin, bare, "main"); err != nil {
		t.Fatal(err)
	}
	pushed := f.Commit(t, origin, "main", "direct push", map[string]string{"b.txt": "b\n"})
	g := f.OpenBranchRepo(bare)
	if have, _ := g.RefExists(pushed + "^{commit}"); have {
		t.Fatal("fixture: the rig repo already has the pushed commit")
	}

	if err := postLandFetch(g, "origin", landworker.PostLand{Commit: pushed, Target: "main", Direct: true, From: seed}); err != nil {
		t.Fatalf("postLandFetch: %v", err)
	}
	if have, err := g.RefExists(pushed + "^{commit}"); err != nil || !have {
		t.Fatalf("pushed commit in the rig repo after the fetch = %v, %v", have, err)
	}
	if err := g.WorktreeAddDetached(filepath.Join(root, "wt"), pushed); err != nil {
		t.Fatalf("worktree at the pushed commit: %v", err)
	}
	if err := postLandFetch(g, "origin", landworker.PostLand{Commit: seed, Target: "no-such-branch"}); err != nil {
		t.Errorf("a commit already present fetched anyway: %v", err)
	}
	if err := postLandFetch(g, "origin", landworker.PostLand{Commit: strings.Repeat("e", 40), Target: "main"}); err == nil {
		t.Error("a commit not on origin after the fetch was accepted")
	}
}

func TestPostLandRerunCommandMatchesTheTier(t *testing.T) {
	t.Parallel()
	const pkg = "github.com/steveyegge/gastown/internal/cmd"
	for cmd, want := range map[string]string{
		"make test-slow":                        "GT_TEST_DOCKER=0 go test -count=1 -timeout 20m " + pkg,
		"make test-slow; make test-integration": "GT_TEST_DOCKER=1 go test -count=1 -tags integration -timeout 20m " + pkg,
	} {
		if got, err := postLandRerunCommand(cmd, pkg); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", cmd, got, err, want)
		}
	}
	for _, bad := range []string{"pkg;rm -rf x", "$(id)", "-exec=sh"} {
		if got, err := postLandRerunCommand("make test-slow", bad); err == nil {
			t.Errorf("package %q accepted as %q", bad, got)
		}
	}
}

func TestRerunCommandRerunsOnlyThePackagesInTheTier(t *testing.T) {
	t.Parallel()
	const a, b = "github.com/x/a", "github.com/x/b"
	if got, err := rerunCommand(false, a, b); err != nil || got != "GT_TEST_DOCKER=0 go test -count=1 -timeout 20m "+a+" "+b {
		t.Errorf("unit tier: %q, %v", got, err)
	}
	if got, err := rerunCommand(true, a); err != nil || got != "GT_TEST_DOCKER=1 go test -count=1 -tags integration -timeout 20m "+a {
		t.Errorf("full tier: %q, %v", got, err)
	}
	if got, err := rerunCommand(false, a, "$(id)"); err == nil {
		t.Errorf("a bad package among good ones accepted as %q", got)
	}
	if got, err := rerunCommand(false); err == nil {
		t.Errorf("no package accepted as %q", got)
	}
}

func TestWriteRedMainStatusReplacesTheLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	for _, line := range []string{"main RED at c1 (landed by gt-1): pkg [gt-2]", "main GREEN at c2 (landed by gt-3)"} {
		if err := writeRedMainStatus(town, "gastown", line, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(RedMainStatusPath(town, "gastown"))
	if err != nil || string(got) != "2026-09-30T12:00:00Z main GREEN at c2 (landed by gt-3)\n" {
		t.Fatalf("status file %q, %v", got, err)
	}
}

func TestFileMainStateRoundTrips(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	f := fileMainState{path: RedMainStatePath(town, "gastown")}
	if st, err := f.Load(); err != nil || !reflect.DeepEqual(st, landworker.MainState{}) {
		t.Fatalf("missing file: %+v %v; want the zero state", st, err)
	}
	want := landworker.MainState{LastGreen: "g1", LastRun: "r1"}
	if err := f.Save(want); err != nil {
		t.Fatal(err)
	}
	if st, err := f.Load(); err != nil || !reflect.DeepEqual(st, want) {
		t.Fatalf("loaded %+v %v; want %+v", st, err, want)
	}
}

// The state file is an interface between the landing worker that writes the
// revert in flight and the spec dispatcher that reads it to hold a rig's
// red-main beads (gt-zkdwt). This pins the two halves together, so a rename
// on either side breaks here rather than silently dispatching the fix
// forward a revert supersedes.
func TestFileMainStateCarriesTheRevertTheDispatcherReads(t *testing.T) {
	t.Parallel()
	if specdispatch.LabelRedMain != landworker.LabelRedMain {
		t.Fatalf("dispatcher label %q, red-main owner's %q", specdispatch.LabelRedMain, landworker.LabelRedMain)
	}
	town := t.TempDir()
	f := fileMainState{path: RedMainStatePath(town, "gastown")}
	started := time.Date(2026, 9, 30, 11, 55, 0, 0, time.UTC)
	if err := f.Save(landworker.MainState{LastGreen: "g1", Revert: &landworker.PendingRevert{Culprit: "gt-cul", Bead: "gt-rv", StartedAt: started}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	rv := specdispatch.ParseRevert(raw)
	if rv == nil || rv.Culprit != "gt-cul" || rv.Bead != "gt-rv" {
		t.Fatalf("dispatcher read %+v from %s; want the revert of gt-cul as gt-rv", rv, raw)
	}
	// The build's start time crosses the wire too: it is what lets the
	// dispatcher expire a record a crash left with no bead (gt-wgyca).
	if !rv.StartedAt.Equal(started) {
		t.Fatalf("dispatcher read started_at %v, want %v", rv.StartedAt, started)
	}
	// And the beads this hold is about are the ones the owner labels.
	if specdispatch.RedMainHold(specdispatch.Spec{Labels: []string{landworker.LabelRedMain}}, rv) == "" {
		t.Fatal("a bead the red-main owner filed is not held while its revert is in flight")
	}
}

// TestLandingLogDirIsPerLanding is gt-2ycne.2's log half: every landing
// checks out at the same <work root>/wt, so a log directory named from the
// worktree path would put every landing's gate.log in one place. It is named
// by the landing's ID; a context without one keeps the old path-derived name.
func TestLandingLogDirIsPerLanding(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("/work", "gastown", "wt")
	a := landingLogDir(land.WithLandingID(context.Background(), "land-111"), "/logs", dir)
	b := landingLogDir(land.WithLandingID(context.Background(), "land-222"), "/logs", dir)
	if a != filepath.Join("/logs", "land-111") || b != filepath.Join("/logs", "land-222") {
		t.Fatalf("log dirs = %q, %q; want /logs/land-111 and /logs/land-222", a, b)
	}
	if got := landingLogDir(context.Background(), "/logs", filepath.Join("/work", "gastown", "land-9", "wt")); got != filepath.Join("/logs", "land-9") {
		t.Fatalf("log dir without a LandingID = %q, want /logs/land-9", got)
	}
}

// landingWorkerDaemon is a daemon whose landing worker runs without a rig on
// disk: the identity-bead read is answered in process for the fixture's
// "testrig" (rig_status_test.go).
func landingWorkerDaemon(t *testing.T) (*Daemon, *landingLoopSet) {
	t.Helper()
	f := newRigStatusFakeFixture(t, rigShowOperational)
	ctx, cancel := context.WithCancel(context.Background())
	f.daemon.ctx = ctx
	loops := &landingLoopSet{d: f.daemon}
	// Registered before the fixture check below, so a Fatal there still stops
	// the context. It also runs last: the tests' own cleanups release the
	// channel a pass may be blocked on before the loops are joined, and the
	// join finishes before t.TempDir deletes the tree (gt-zv3ndb).
	t.Cleanup(func() {
		cancel()
		loops.wait(t)
	})
	f.daemon.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		LandingWorker: &LandingWorkerConfig{Enabled: true},
	}}
	if ok, why := f.daemon.isRigOperational(f.rigName); !ok {
		t.Fatalf("fixture rig is not operational (%s); the worker would skip its pass", why)
	}
	return f.daemon, loops
}

// gt-fzwcd: the worker passes at once instead of waiting out an interval, so
// a daemon restarted for an upgrade resumes landing the moment it is up.
func TestLandingWorkerPassesAtStart(t *testing.T) {
	t.Parallel()
	_, loops := landingWorkerDaemon(t)
	passed := make(chan struct{})
	pass := func(context.Context) landworker.Report { close(passed); return landworker.Report{} }
	loops.start("testrig", time.Hour, pass)
	// The interval is an hour: a worker that waited it out would never pass,
	// and the test binary's timeout reports that with every stack.
	<-passed
}

// gt-fzwcd: the pass that was in flight when the restart went pending is the
// last thing it waits for, so its end wakes the run loop to restart now
// rather than at the next heartbeat (up to 3 min).
func TestLandingWorkerWakesTheRunLoopWhenADrainedPassEnds(t *testing.T) {
	t.Parallel()
	d, loops := landingWorkerDaemon(t)
	started, release := make(chan struct{}), make(chan struct{})
	pass := func(context.Context) landworker.Report {
		close(started)
		<-release
		return landworker.Report{Landed: 1}
	}
	loops.start("testrig", time.Hour, pass)
	<-started
	// The heartbeat drains the workers while this pass is in flight.
	d.landingHolds.hold(landingHoldUpgradeRestart)
	close(release)
	// Never woken = the run loop restarts only at the next heartbeat; the
	// test binary's timeout reports that.
	<-d.landingDrained()
}

// A pass ending with no restart pending must stay silent: a wake per pass
// would run the run loop's restart check over and over.
func TestLandingWorkerDoesNotWakeTheRunLoopWithoutAPendingRestart(t *testing.T) {
	t.Parallel()
	d, loops := landingWorkerDaemon(t)
	// The loop handles one pass's end before it starts the next, so once the
	// second pass has started, a wake for the first would already be sent.
	second, hold := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(hold) })
	var calls atomic.Int32
	pass := func(context.Context) landworker.Report {
		if calls.Add(1) == 2 {
			close(second)
			<-hold
		}
		return landworker.Report{}
	}
	loops.start("testrig", time.Nanosecond, pass)
	<-second
	select {
	case <-d.landingDrained():
		t.Fatal("woke the run loop with no restart pending")
	default:
	}
}

// A pass that landed something is followed at once by another, so a bead
// submitted while it ran is not idled for a whole interval.
func TestLandingWorkerPassesAgainAtOnceAfterABusyPass(t *testing.T) {
	t.Parallel()
	_, loops := landingWorkerDaemon(t)
	second, hold := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(hold) })
	var calls atomic.Int32
	pass := func(context.Context) landworker.Report {
		if calls.Add(1) == 2 {
			close(second)
			<-hold
			return landworker.Report{}
		}
		return landworker.Report{Landed: 1}
	}
	// The interval is an hour: a worker that waited it out after the busy
	// first pass would never start the second, and the test binary's timeout
	// reports that with every stack.
	loops.start("testrig", time.Hour, pass)
	<-second
}

// A pass that only skipped or failed waits the interval: re-passing at once
// would spin on a queue that cannot land.
func TestLandingWorkerWaitsAfterAFailedOnlyPass(t *testing.T) {
	t.Parallel()
	_, loops := landingWorkerDaemon(t)
	first := make(chan struct{})
	var calls atomic.Int32
	pass := func(context.Context) landworker.Report {
		if calls.Add(1) == 1 {
			close(first)
		}
		return landworker.Report{Failed: 1, Skipped: 1}
	}
	loops.start("testrig", time.Hour, pass)
	<-first
	// The loop is now in its hour-long wait or about to enter it; it can only
	// pass again if it skipped the wait, which it does within one scheduling
	// round. Yield a few rounds, then check nothing ran a second pass.
	for i := 0; i < 1000; i++ {
		runtime.Gosched()
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("passes = %d after a failed-only pass, want 1 (it must wait the interval)", n)
	}
}

// TestLandingSlowAlarmWiring: alarm_after sets the threshold (8m when unset or
// invalid), a slow stage files a low-severity escalation keyed by bead and
// stage, and the evidence goes in the landing's own log directory (gt-lcu5p).
func TestLandingSlowAlarmWiring(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)

	for in, want := range map[string]time.Duration{"": 8 * time.Minute, "3m": 3 * time.Minute, "soon": 8 * time.Minute} {
		if got := d.landingSlowAlarm("gastown", &LandingWorkerConfig{AlarmAfterStr: in}).After; got != want {
			t.Errorf("alarm_after %q = %s, want %s", in, got, want)
		}
	}

	alarm := d.landingSlowAlarm("gastown", &LandingWorkerConfig{})
	alarm.Escalate("gt-abc", "om", "Landing of gt-abc is slow")
	got := rec.Escalations()
	if len(got) != 1 || got[0].Escalation.Severity != "low" || got[0].Escalation.Fingerprint != "landing-slow:gt-abc:om" {
		t.Fatalf("escalations = %+v, want one low-severity alert keyed landing-slow:gt-abc:om", got)
	}

	ctx := land.WithLandingID(context.Background(), "land-123")
	want := filepath.Join(d.config.TownRoot, ".runtime", "landing-logs", "gastown", "land-123")
	if dir := alarm.EvidenceDir(ctx, "/work/wt"); dir != want {
		t.Errorf("evidence dir = %q, want %q", dir, want)
	}
}

// forgejoRigConfig is a rig root config.json naming the rig's Forgejo landing
// block: the operator tier ResolveForgejoConfig reads.
func forgejoRigConfig(t *testing.T, townRoot, rigName string) string {
	t.Helper()
	rigPath := filepath.Join(townRoot, rigName)
	if err := os.MkdirAll(filepath.Join(rigPath, ".repo.git"), 0o755); err != nil {
		t.Fatalf("mkdir .repo.git: %v", err)
	}
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"`+rigName+`","default_branch":"main",
		"merge_queue":{"forgejo":{"remote_url":"https://forgejo.example/gastown/gastown.git","gate_workflow":"gate","bots":{"landing":"gt-landing"}}}}`)
	return rigPath
}

// forgejoLandingRemote gives the fake world's rig repository the remote the
// rig's Forgejo block names, so worker construction resolves it rather than
// failing closed. A named remote carries it: origin is still the pre-cutover
// GitHub remote.
func forgejoLandingRemote(t *testing.T, f *gitfake.Fake, townRoot, rigName string) {
	t.Helper()
	repo := filepath.Join(townRoot, rigName, ".repo.git")
	f.InitBare(t, repo)
	f.AddRemote(t, repo, "origin", "https://github.com/acme/gastown.git")
	f.AddRemote(t, repo, "forgejo", "https://forgejo.example/gastown/gastown.git")
}

// TestNewRigLandingWorker_WiresTheForgejoLanding: a rig with a
// merge_queue.forgejo block lands through CI, so its worker carries the
// candidate gate (slice 5) and the PR merger (slice 6) built from that block.
func TestNewRigLandingWorker_WiresTheForgejoLanding(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)
	writeOverseerIdentity(t, townRoot, overseerTestName)

	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}}}}}
	// The worker resolves the rig's landing remote through the daemon's git
	// seam, so the unit tier reads a fake world rather than starting git.
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)

	w, err := d.newRigLandingWorker(rigName)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
	}
	gate, ok := lander.Candidate.(*land.CandidateGate)
	if !ok || gate == nil {
		t.Fatalf("Candidate = %T; want the rig's Forgejo gate", lander.Candidate)
	}
	if gate.Owner != "gastown" || gate.RepoName != "gastown" || gate.Workflow != "gate" {
		t.Fatalf("gate %+v; want the owner/repo and workflow from merge_queue.forgejo", gate)
	}
	// The candidate has to reach the Forgejo instance whose CI gates it, so
	// both the gate and the worker push to the remote carrying the configured
	// URL, not an assumed origin (gt-fn9e6.9).
	if gate.Remote != "forgejo" {
		t.Fatalf("gate.Remote = %q; want forgejo, the remote carrying the configured URL", gate.Remote)
	}
	// A rejected gate keeps its whole job log under the town's runtime, so the
	// worker resolves the directory from the town root it holds (gt-wwqx8).
	if want := land.GateLogDir(townRoot, rigName); gate.GateLogDir != want {
		t.Fatalf("gate.GateLogDir = %q; want %q", gate.GateLogDir, want)
	}
	merger, ok := lander.Merger.(*land.ForgejoMerger)
	if !ok || merger == nil {
		t.Fatalf("Merger = %T; want the rig's Forgejo PR merger", lander.Merger)
	}
	if merger.Owner != "gastown" || merger.RepoName != "gastown" {
		t.Fatalf("merger %+v; want the owner/repo from merge_queue.forgejo", merger)
	}
	// The merge's creator check trusts om / review only from this login, so it
	// comes from the same merge_queue.forgejo block the rest of the merger does.
	if merger.BotLogin != "gt-landing" {
		t.Fatalf("merger BotLogin = %q, want the landing bot from merge_queue.forgejo.bots", merger.BotLogin)
	}
	// Every red gate the worker sees goes to the CI-failure watch, which is how
	// a test failing on a second bead raises an escalation and a repair bead
	// (gt-xvw20).
	if lander.CIFailure == nil {
		t.Fatal("lander.CIFailure is nil; the rig's worker must report its red gates to the CI-failure watch")
	}
}

// TestNewRigLandingWorker_UsesTheConfiguredLandingRemote: every remote the
// landing path names is the rig's configured remote, not an assumed origin:
// the lander, the branch-tip reads through gitRemote, and the candidate gate
// that pushes land/<bead> (gt-fn9e6.9). This is the unit-tier twin of
// TestIntegrationNewRigLandingWorkerUsesTheConfiguredLandingRemote, which runs
// real git and only under make test-integration, so the gate checks it here.
func TestNewRigLandingWorker_UsesTheConfiguredLandingRemote(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)
	writeOverseerIdentity(t, townRoot, overseerTestName)

	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}}}}}
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)

	w, err := d.newRigLandingWorker(rigName)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
	}
	if lander.Remote != "forgejo" {
		t.Errorf("Lander.Remote = %q, want forgejo (the URL's remote)", lander.Remote)
	}
	gate, ok := lander.Candidate.(*land.CandidateGate)
	if !ok {
		t.Fatalf("Candidate = %T; want the rig's Forgejo gate", lander.Candidate)
	}
	if gate.Remote != "forgejo" {
		t.Errorf("CandidateGate.Remote = %q, want forgejo so the candidate reaches the CI that gates it", gate.Remote)
	}
	remote, ok := w.Remote.(gitRemote)
	if !ok {
		t.Fatalf("Remote = %T, want the daemon's gitRemote", w.Remote)
	}
	if remote.remote != "forgejo" {
		t.Errorf("gitRemote.remote = %q, want forgejo so the branch-tip reads match what gt done pushed", remote.remote)
	}
}

// seatRetireRemote is the landing's git surface, empty but for the branch tip
// the one landing reads: the test asks git nothing else.
type seatRetireRemote struct{ head string }

func (r seatRetireRemote) BranchTip(string) (string, error)                    { return r.head, nil }
func (seatRetireRemote) Contains(string, string) (bool, error)                 { return false, nil }
func (seatRetireRemote) FetchTarget(string) error                              { return nil }
func (seatRetireRemote) ListRemoteRefs(string) ([]landworker.RemoteRef, error) { return nil, nil }
func (seatRetireRemote) BranchLandedOn(string, string, string) (bool, error)   { return false, nil }
func (seatRetireRemote) CommitTime(string) (time.Time, error)                  { return time.Time{}, nil }
func (seatRetireRemote) DeleteRemoteBranchIfAt(string, string) error           { return nil }
func (seatRetireRemote) LocalBranchTip(string) (string, error)                 { return "", nil }
func (seatRetireRemote) MergedPolecatBranches(string) ([]git.LocalBranchTip, error) {
	return nil, nil
}
func (seatRetireRemote) IsAncestor(string, string) (bool, error)        { return false, nil }
func (seatRetireRemote) DeleteLocalBranch(string, string) (bool, error) { return false, nil }

// seatRetireLander records the agent each landing request carries, so the test
// reads what the landing would have recorded.
type seatRetireLander struct{ agent string }

func (l *seatRetireLander) Land(_ context.Context, w land.Work) (land.Result, error) {
	l.agent = w.Agent
	return land.Result{LandedCommit: seatRetireHead, PatchID: "pppppppp"}, nil
}

// seatRetireLandings reads as a rig with no landing records yet.
type seatRetireLandings struct{}

func (seatRetireLandings) LatestForBead(string) (land.LandingRecord, bool, error) {
	return land.LandingRecord{}, false, nil
}
func (seatRetireLandings) Recent(int) ([]land.LandingRecord, error) { return nil, nil }

// seatRetireBeads records the ids the landing asks its store for, so the test
// can prove the agent bead was never read.
type seatRetireBeads struct {
	*beadsfake.Fake
	shows []string
}

func (b *seatRetireBeads) Show(id string) (*beads.Issue, error) {
	b.shows = append(b.shows, id)
	return b.Fake.Show(id)
}

const seatRetireHead = "2222222222222222222222222222222222222222"

// TestAgentBeadRetireSeatAgentWiredBlankRecord: the rig's own landing worker,
// built by the daemon's constructor, records no agent for a seat whose record
// names none, even though an agent bead under the id the retired fallback read
// names one, and it never reads that bead (gt-7ksq7i). On the code before the
// change the constructor sets AgentBeadID, so seatAgent records the bead's
// agent and reads the bead: both assertions fail.
func TestAgentBeadRetireSeatAgentWiredBlankRecord(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)
	writeOverseerIdentity(t, townRoot, overseerTestName)
	// The rig routes under its own prefix, so the id the old constructor built
	// for its AgentBeadID follows the route ("tr-") rather than a default.
	townBeads := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(townBeads, 0o755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}
	routes := `{"prefix":"tr-","path":"` + rigName + `/mayor/rig"}` + "\n"
	if err := os.WriteFile(filepath.Join(townBeads, "routes.jsonl"), []byte(routes), 0o644); err != nil {
		t.Fatalf("write routes.jsonl: %v", err)
	}

	// The rig lands through Forgejo like every rig whose config names it, so
	// construction needs the landing bot token it would read in production.
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}}}}}
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)

	w, err := d.newRigLandingWorker(rigName)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}

	// Opal's seat record names no agent.
	if _, err := intent.Update(townRoot, intent.Seat{Rig: rigName, Role: "polecat", Name: "opal"},
		func(*intent.Record) error { return nil }); err != nil {
		t.Fatalf("write the seat record: %v", err)
	}
	// The agent bead the retired fallback read names an agent, under the id the
	// old constructor's AgentBeadID produced for opal.
	agentBeadID := "tr-" + rigName + "-polecat-opal"
	bd := beadsfake.New()
	bd.Seed(beads.Issue{ID: agentBeadID, Title: "opal", Status: "done", Type: "agent",
		Description: "role_type: polecat\nrig: " + rigName + "\nagent_state: done\nhook_bead: null\nagent: claude-haiku"})
	bd.Seed(beads.Issue{ID: "gt-abc", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{land.LabelReadyToLand},
		Notes:  land.FormatReadyNote(land.Work{Branch: "polecat/opal/gt-abc+x1", Head: seatRetireHead, Target: "main", Worker: "opal"})})
	seen := &seatRetireBeads{Fake: bd}
	lander := &seatRetireLander{}
	// The production worker's other collaborators are swapped for fakes and
	// no-ops, so the pass lands through the fake and touches no real git, file
	// or timer; SeatAgentRecord stays the constructor's own.
	w.Beads, w.Remote, w.Lander, w.Landings = seen, seatRetireRemote{head: seatRetireHead}, lander, seatRetireLandings{}
	w.FirstSight, w.Reverts, w.RefreshAuthorSeat, w.Active = nil, nil, nil, nil
	w.PostLand, w.PostLandIntegration, w.AfterLanded = nil, nil, nil
	w.Records, w.Backoff, w.Draining, w.WatchTarget = nil, nil, nil, ""

	if rep := w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("report %v; want the one landing", rep)
	}
	if lander.agent != "" {
		t.Errorf("landing agent = %q; want none for a blank seat record", lander.agent)
	}
	for _, id := range seen.shows {
		if id == agentBeadID {
			t.Errorf("the landing read the agent bead %s; a blank seat record reads no bead", id)
		}
	}
}

// TestNewRigLandingWorker_ForgejoRemoteUnmatchedFailsClosed: a rig whose
// Forgejo block names a URL no remote carries must not build a worker at all.
// Building one against origin would push candidates to GitHub, and every
// landing would wait on a Forgejo verdict that never comes (gt-fn9e6.18).
func TestNewRigLandingWorker_ForgejoRemoteUnmatchedFailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)

	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New()}
	f := useGitfake(t, d)
	repo := filepath.Join(townRoot, rigName, ".repo.git")
	f.InitBare(t, repo)
	f.AddRemote(t, repo, "origin", "https://github.com/acme/gastown.git")

	_, err := d.newRigLandingWorker(rigName)
	if err == nil {
		t.Fatal("newRigLandingWorker() = nil error for a Forgejo URL no remote carries; want the rig refused")
	}
	for _, want := range []string{rigName, "https://forgejo.example/gastown/gastown.git", "origin"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// TestNewRigLandingWorker_NoForgejoConfigFailsClosed: merge_queue.forgejo is
// mandatory for any rig that lands. The local gate and the force-push are gone
// (gt-fn9e6.32), so a rig without the block has no landing path at all: it
// gets no worker and one escalation naming the rig and the file to fix, rather
// than silently falling back to a path that no longer exists.
func TestNewRigLandingWorker_NoForgejoConfigFailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	rigPath := filepath.Join(townRoot, rigName)
	if err := os.MkdirAll(filepath.Join(rigPath, ".repo.git"), 0o755); err != nil {
		t.Fatalf("mkdir .repo.git: %v", err)
	}
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branch":"main"}`)

	rec := notifyfake.New()
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: rec}
	// The worker resolves the rig's settings and landing remote through the
	// daemon's git seam, so the unit tier reads a fake world rather than
	// starting git.
	f := useGitfake(t, d)
	// The rig repo has to answer for the rig to reach the missing block this
	// test is about: one that does not fails closed earlier, on the repo
	// (gt-yj6g1).
	f.InitBare(t, filepath.Join(rigPath, ".repo.git"))

	_, err := d.newRigLandingWorker(rigName)
	if err == nil {
		t.Fatal("newRigLandingWorker() = nil error for a rig with no merge_queue.forgejo block; want the rig refused")
	}
	if !strings.Contains(err.Error(), rigName) || !strings.Contains(err.Error(), "merge_queue.forgejo") {
		t.Errorf("error %q does not name the rig and the missing block", err)
	}

	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", esc)
	}
	if key := "landing-rig-config:" + rigName; esc[0].Escalation.Fingerprint != key {
		t.Errorf("escalation fingerprint = %q, want %q", esc[0].Escalation.Fingerprint, key)
	}
	if want := filepath.Join(rigPath, "settings", "config.json"); !strings.Contains(esc[0].Escalation.Reason, want) {
		t.Errorf("escalation reason %q does not name the file to add the block to (%s)", esc[0].Escalation.Reason, want)
	}
}

// TestNewRigLandingWorker_UnreadableRigRepoFailsClosed: a rig repository this
// run cannot read is a landing remote that cannot be resolved — the block it
// could not read may name another host, so neither that block's remote nor
// origin is an answer (gt-fn9e6.18, gt-yj6g1).
func TestNewRigLandingWorker_UnreadableRigRepoFailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)

	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: t.TempDir()}}}}}
	// A fake world with no repository behind the rig's .repo.git: the read a
	// corrupt, half-cloned or unreadable rig repository fails with.
	useGitfake(t, d)

	_, err := d.newRigLandingWorker(rigName)
	if err == nil {
		t.Fatal("newRigLandingWorker() = nil error for a rig repo this run cannot read; want the rig refused, not landed through origin")
	}
	if want := filepath.Join(townRoot, rigName, ".repo.git"); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the rig repository %s", err, want)
	}
}

// TestNewRigLandingWorker_ForgejoWithoutATokenFailsClosed: the rig's only
// landing path is CI, so an unusable landing bot token is a rig that must not
// land at all.
func TestNewRigLandingWorker_ForgejoWithoutATokenFailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)

	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: t.TempDir()}}}}}
	// The worker resolves the rig's landing remote through the daemon's git
	// seam, so the unit tier reads a fake world rather than starting git.
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)

	if _, err := d.newRigLandingWorker(rigName); err == nil {
		t.Fatal("newRigLandingWorker() = nil error without a landing bot token; want the rig refused")
	} else if !strings.Contains(err.Error(), "token") {
		t.Fatalf("error %q does not name the token", err)
	}
}

// candidateGateResult and localGateResult are the two shapes a landing
// record's gate_result takes: the Forgejo path records one step named ci, the
// local gate names lint and gate (gt-fn9e6.24).
const (
	candidateGateResult = "pass (ci exit 0 1m30s)"
	localGateResult     = "pass (lint exit 0 16s, gate exit 0 1m44s)"
)

// TestLastLandedCandidateReadsTheWorkersOwnLandings: the startup context check
// reads commits the worker itself landed whose candidates CI tested.
func TestLastLandedCandidateReadsTheWorkersOwnLandings(t *testing.T) {
	t.Parallel()
	landings, err := land.RigLandingsFile(t.TempDir(), "testrig")
	if err != nil {
		t.Fatalf("RigLandingsFile: %v", err)
	}
	if got := lastLandedCandidate(landings, t.Logf, "testrig"); got != "" {
		t.Fatalf("lastLandedCandidate on an empty file = %q, want empty", got)
	}
	for _, rec := range []land.LandingRecord{
		{BeadID: "gt-a", Route: "daemon", GateResult: candidateGateResult, LandedCommit: "aaaa"},
		{BeadID: "gt-b", Route: "crew", GateResult: candidateGateResult, LandedCommit: "bbbb"},
		{BeadID: "gt-c", Route: "daemon", GateResult: candidateGateResult, LandedCommit: "cccc"},
	} {
		if err := landings.Append(rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if got := lastLandedCandidate(landings, t.Logf, "testrig"); got != "cccc" {
		t.Fatalf("lastLandedCandidate = %q, want the newest daemon landing whose candidate the gate tested", got)
	}
}

// TestLastLandedCandidateIgnoresLocalGateLandings: a rig that has just cut
// over holds only pre-cutover records, which never went up as candidates, so
// the check has no evidence commit and must stay quiet.
func TestLastLandedCandidateIgnoresLocalGateLandings(t *testing.T) {
	t.Parallel()
	landings, err := land.RigLandingsFile(t.TempDir(), "testrig")
	if err != nil {
		t.Fatalf("RigLandingsFile: %v", err)
	}
	for _, rec := range []land.LandingRecord{
		{BeadID: "gt-a", Route: "daemon", GateResult: localGateResult, LandedCommit: "aaaa"},
		{BeadID: "gt-b", Route: "daemon", GateResult: localGateResult, LandedCommit: "bbbb"},
	} {
		if err := landings.Append(rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if got := lastLandedCandidate(landings, t.Logf, "testrig"); got != "" {
		t.Fatalf("lastLandedCandidate = %q, want empty when only local-gate landings exist", got)
	}
}

// TestLastLandedCandidateSkipsALaterLocalGateLanding: a mixed history reads
// the newest candidate-gate landing, not a later local-gate one: the local
// landing's commit never went up as a candidate, so it is not evidence.
func TestLastLandedCandidateSkipsALaterLocalGateLanding(t *testing.T) {
	t.Parallel()
	landings, err := land.RigLandingsFile(t.TempDir(), "testrig")
	if err != nil {
		t.Fatalf("RigLandingsFile: %v", err)
	}
	for _, rec := range []land.LandingRecord{
		{BeadID: "gt-a", Route: "daemon", GateResult: localGateResult, LandedCommit: "aaaa"},
		{BeadID: "gt-b", Route: "daemon", GateResult: candidateGateResult, LandedCommit: "bbbb"},
		{BeadID: "gt-c", Route: "daemon", GateResult: localGateResult, LandedCommit: "cccc"},
	} {
		if err := landings.Append(rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if got := lastLandedCandidate(landings, t.Logf, "testrig"); got != "bbbb" {
		t.Fatalf("lastLandedCandidate = %q, want the candidate-gate landing bbbb, not the later local-gate cccc", got)
	}
}

// TestVerifyForgejoGateStaysQuietWithoutACandidateLanding: a rig with only
// local-gate records logs the existing "no landed candidate yet" line and
// raises nothing, rather than flagging the workflow as missing from a
// pre-cutover landing.
func TestVerifyForgejoGateStaysQuietWithoutACandidateLanding(t *testing.T) {
	t.Parallel()
	landings, err := land.RigLandingsFile(t.TempDir(), "testrig")
	if err != nil {
		t.Fatalf("RigLandingsFile: %v", err)
	}
	for _, rec := range []land.LandingRecord{
		{BeadID: "gt-a", Route: "daemon", GateResult: localGateResult, LandedCommit: "aaaa"},
		{BeadID: "gt-b", Route: "daemon", GateResult: localGateResult, LandedCommit: "bbbb"},
	} {
		if err := landings.Append(rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	rec := notifyfake.New()
	var logged bytes.Buffer
	d := &Daemon{logger: log.New(&logged, "", 0), notifier: rec}
	// The no-candidate path returns before the gate is used, so a nil gate
	// proves the check did not read the landing's tree.
	d.verifyForgejoGate("testrig", nil, "", "gate", landings)

	if !strings.Contains(logged.String(), "no landed candidate yet") {
		t.Errorf("log %q does not say there is no landed candidate yet", logged.String())
	}
	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none for a rig with no candidate-gate landing", esc)
	}
}

// signalingNotifier is a notifyfake.Recorder that also hands each escalation
// to the test as it lands. The stuck-landing watch raises from its own
// goroutine, so a test awaits the alert on a channel rather than sleeping.
type signalingNotifier struct {
	*notifyfake.Recorder
	escalated chan notify.Escalation
}

func newSignalingNotifier() *signalingNotifier {
	return &signalingNotifier{Recorder: notifyfake.New(), escalated: make(chan notify.Escalation, 4)}
}

func (n *signalingNotifier) Escalate(ctx context.Context, e notify.Escalation) error {
	err := n.Recorder.Escalate(ctx, e)
	n.escalated <- e
	return err
}

// forgejoLandingWorker builds one Forgejo rig's landing worker on the fake git
// world, with its alerts recorded and its clock the caller advances.
func forgejoLandingWorker(t *testing.T, rigName string, clk clockwork.Clock, rec notify.Notifier) *landworker.Worker {
	t.Helper()
	townRoot := t.TempDir()
	forgejoRigConfig(t, townRoot, rigName)
	writeOverseerIdentity(t, townRoot, overseerTestName)
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: rec, clock: clk,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}}}}}
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)
	w, err := d.newRigLandingWorker(rigName)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	return w
}

// TestLandingStuckAlertRaisesAndClears: a landing on a Forgejo rig that is
// still in flight past the CI wait raises one landing-stuck:<rig> alert
// naming the bead, the rig and the candidate branch the gate pushed, and the
// alert clears when the landing leaves flight (gt-fn9e6.27).
func TestLandingStuckAlertRaisesAndClears(t *testing.T) {
	t.Parallel()
	const rigName = "testrig"
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC))
	rec := newSignalingNotifier()
	w := forgejoLandingWorker(t, rigName, clk, rec)

	w.Active("gt-a")
	clk.BlockUntil(1) // the watch's timer is armed before the clock moves
	clk.Advance(landingStuckAfter() + time.Minute)

	esc := <-rec.escalated
	if want := "landing-stuck:" + rigName; esc.Fingerprint != want {
		t.Errorf("alert fingerprint = %q, want %q", esc.Fingerprint, want)
	}
	for _, want := range []string{"gt-a", rigName, "land/gt-a", landingStuckAfter().String()} {
		if !strings.Contains(esc.Reason, want) {
			t.Errorf("alert reason %q does not name %q", esc.Reason, want)
		}
	}
	if got := rec.Escalations(); len(got) != 1 {
		t.Fatalf("escalations = %d, want one alert for one stuck landing", len(got))
	}

	w.Active("")
	clears := rec.Clears()
	wantKey := "landing-stuck:" + rigName
	if len(clears) != 1 || len(clears[0].Fingerprints) != 1 || clears[0].Fingerprints[0] != wantKey {
		t.Errorf("clears = %+v, want one under %s when the landing ends", clears, wantKey)
	}
}

// TestLandingStuckAlertStaysQuietUnderTheCIWait: a landing still inside the
// wait is healthy work, not an alert, and leaving flight clears nothing
// because nothing was raised (gt-fn9e6.27).
func TestLandingStuckAlertStaysQuietUnderTheCIWait(t *testing.T) {
	t.Parallel()
	const rigName = "testrig"
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC))
	rec := newSignalingNotifier()
	w := forgejoLandingWorker(t, rigName, clk, rec)

	w.Active("gt-a")
	clk.BlockUntil(1)
	clk.Advance(landingStuckAfter() - time.Minute)
	w.Active("")

	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none before the CI wait is out", esc)
	}
	if clears := rec.Clears(); len(clears) != 0 {
		t.Errorf("clears = %+v, want none for an alert that never fired", clears)
	}
}

// TestLandingStuckWatchSurvivesAPanickingAlert: the alert path runs on the
// watch's own goroutine, so a panic there must neither take the daemon down
// nor wedge the end that follows it (gt-fn9e6.27). end() blocking forever is
// the failure this guards, so a hang here is the test failing.
func TestLandingStuckWatchSurvivesAPanickingAlert(t *testing.T) {
	t.Parallel()
	clk := clockwork.NewFakeClockAt(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC))
	w := &landingStuckWatch{
		rig:   "testrig",
		clk:   clk,
		after: landingStuckAfter(),
		raise: func(string) { panic("the alert path is broken") },
		clear: func() {},
		logf:  func(string, ...any) {},
	}
	end := w.begin("gt-a")
	clk.BlockUntil(1)
	clk.Advance(landingStuckAfter() + time.Minute)
	end()
}

// TestBirdOwnedAssignee: any assignee carrying a polecats path segment is a
// seat whose rejected bead goes back to dispatch; a crew, a town crew, and a
// bare town handle are birds that keep their claim. A shape this function does
// not expect still reads as a seat, so an odd assignee releases the bead to
// dispatch rather than stalling it with an owner who is not there (gt-h4cvi).
func TestBirdOwnedAssignee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		assignee string
		want     bool
	}{
		{"gastown/polecats/opal", false},
		{"otherrig/polecats/furiosa", false},
		{"gastown/polecats", false},
		{"gastown/polecats/opal/extra", false},
		{"polecats/opal", false},
		{"gastown/crew/operator", true},
		{"town/crew/robin", true},
		{"dipper", true},
		{"", false},
		{"  ", false},
	} {
		if got := birdOwnedAssignee(tc.assignee); got != tc.want {
			t.Errorf("birdOwnedAssignee(%q) = %v, want %v", tc.assignee, got, tc.want)
		}
	}
}

// TestRejectionAlertReturnsADeliveryThatFailed: the lander retries a refused
// attention item on its next pass and reports it, so the daemon's adapter
// hands the delivery error back instead of swallowing it (gt-h4cvi).
func TestRejectionAlertReturnsADeliveryThatFailed(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (bd: database not found)"))
	clk := newFixedClock()
	d.clock = clk
	var err error
	runOnClock(t, clk, time.Second, func() {
		err = d.rejectionAlert()("rejected:gt-abc", "Landing of gt-abc was rejected (gate)")
	})
	if err == nil || !strings.Contains(err.Error(), "database not found") {
		t.Errorf("alert error = %v, want the refused delivery", err)
	}
}

// TestNewRigLandingWorker_WiresTheBirdRejectionPath: a rejected bird landing
// keeps its bead and reaches its owner through the attention queue, so the
// rig's lander carries the assignee classifier and a sink that raises the item
// as a keyed MEDIUM escalation (gt-h4cvi).
func TestNewRigLandingWorker_WiresTheBirdRejectionPath(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	const rigName = "testrig"
	forgejoRigConfig(t, townRoot, rigName)
	writeOverseerIdentity(t, townRoot, overseerTestName)

	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	rec := notifyfake.New()
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: rec,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{
			Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}}}}}
	f := useGitfake(t, d)
	forgejoLandingRemote(t, f, townRoot, rigName)

	w, err := d.newRigLandingWorker(rigName)
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
	}
	if lander.BirdOwned == nil || lander.RejectionAlert == nil {
		t.Fatalf("BirdOwned set = %v, RejectionAlert set = %v; want the bird rejection path wired",
			lander.BirdOwned != nil, lander.RejectionAlert != nil)
	}
	if !lander.BirdOwned("gastown/crew/operator") || lander.BirdOwned("gastown/polecats/opal") {
		t.Error("the wired classifier does not tell a crew from a polecat seat")
	}
	const key = "rejected:gt-abc"
	if err := lander.RejectionAlert(key, "Landing of gt-abc was rejected (gate)"); err != nil {
		t.Fatalf("rejection alert: %v", err)
	}
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want one", got)
	}
	if got[0].Escalation.Severity != "MEDIUM" || got[0].Escalation.Fingerprint != key {
		t.Errorf("escalation = %+v, want MEDIUM keyed %q", got[0].Escalation, key)
	}
}

// fakeBeadReader serves one bead by id, or fails every read.
type fakeBeadReader struct {
	issues map[string]*beads.Issue
	err    error
}

func (f fakeBeadReader) Show(id string) (*beads.Issue, error) {
	if f.err != nil {
		return nil, f.err
	}
	is, ok := f.issues[id]
	if !ok {
		return nil, fmt.Errorf("no bead %s", id)
	}
	return is, nil
}

// A landing left for a person escalates under the label that holds the bead,
// so the overseer's hold is its own escalation rather than reusing the old
// label's key. The old key stays for a bead carrying the old label or no person
// label; a bead nobody can read gets a key that names no label, so it cannot
// land on another label's escalation (gt-slmaz).
func TestNeedsOverseerLandingPersonKeyNamesThePersonLabel(t *testing.T) {
	t.Parallel()
	bead := func(labels ...string) *beads.Issue {
		return &beads.Issue{ID: "gt-1", Labels: labels}
	}
	for _, tc := range []struct {
		name string
		read fakeBeadReader
		want string
	}{
		{"an overseer hold", fakeBeadReader{issues: map[string]*beads.Issue{"gt-1": bead(land.LabelNeedsOverseer)}},
			"landing-needs-overseer:gt-1"},
		{"an operator hold", fakeBeadReader{issues: map[string]*beads.Issue{"gt-1": bead(land.LabelNeedsOperator)}},
			"landing-needs-operator:gt-1"},
		{"the old label", fakeBeadReader{issues: map[string]*beads.Issue{"gt-1": bead(land.LabelNeedsHuman)}},
			"landing-needs-human:gt-1"},
		{"two labels read as the overseer's step", fakeBeadReader{issues: map[string]*beads.Issue{
			"gt-1": bead(land.LabelNeedsHuman, land.LabelNeedsOperator, land.LabelNeedsOverseer)}},
			"landing-needs-overseer:gt-1"},
		{"no person label keeps the old key", fakeBeadReader{issues: map[string]*beads.Issue{"gt-1": bead(land.LabelReadyToLand)}},
			"landing-needs-human:gt-1"},
		{"an unreadable bead names no label", fakeBeadReader{err: errors.New("bd: connection refused")},
			"landing-needs-person:gt-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := landingPersonKey(tc.read, "gt-1"); got != tc.want {
				t.Errorf("key = %q, want %q", got, tc.want)
			}
		})
	}
}

// startRefusedLoop runs a landing loop whose first pass is refused by a hold
// that goes on in the window beginLandingPass's recheck closes: the loop saw no
// hold, then one came on before the count was checked. It returns the daemon,
// the pass-body counter, the channel closed once the refusal has given its
// in-flight count back (passesIdle wakes the hold), and the pass counter the
// loop's pass seam feeds. The hold is still on when it returns; the test
// releases it.
func startRefusedLoop(t *testing.T) (*Daemon, *atomic.Int32, <-chan struct{}, *passDone) {
	t.Helper()
	// The loop leaves through its select on d.ctx.Done(); the fixture cancels
	// that context and joins the loop in its own cleanup, which runs after the
	// test's (gt-zv3ndb).
	d, _, loops := landingDrainDaemon(t)
	var passes atomic.Int32
	pass := func(context.Context) landworker.Report {
		passes.Add(1)
		return landworker.Report{}
	}
	taken := make(chan (<-chan struct{}), 1)
	var windows atomic.Int32
	d.landingPassWindowFn = func() {
		if windows.Add(1) == 1 {
			taken <- d.landingHolds.hold(landingHoldRebuildOM)
		}
	}
	done := countPasses(d)
	// A nanosecond interval lets the loop come round again once the hold is
	// released; the default hour would end the test after the refusal.
	loops.start("gastown", time.Nanosecond, pass)
	return d, &passes, <-taken, done
}

// TestLandingWorkerLoopRefusedPassDoesNotRunTheBody pins the refused branch: a
// pass whose recheck finds a hold does not run the landing pass body, so
// nothing claims beads while the rebuild_om hold waits for the town to go
// quiet (gt-0hsf6).
func TestLandingWorkerLoopRefusedPassDoesNotRunTheBody(t *testing.T) {
	t.Parallel()
	d, passes, refused, _ := startRefusedLoop(t)
	<-refused
	defer d.landingHolds.release(landingHoldRebuildOM)

	if got := passes.Load(); got != 0 {
		t.Fatalf("the pass body ran %d time(s) under a hold that refused it, want 0", got)
	}
}

// TestLandingWorkerLoopRefusedPassGivesTheCountBack pins the slot a refused
// pass takes: the refusal leaves the in-flight count at zero, so the holder's
// wait ends and the upgrade or rebuild does not stall on a pass that never ran
// (gt-0hsf6).
func TestLandingWorkerLoopRefusedPassGivesTheCountBack(t *testing.T) {
	t.Parallel()
	d, _, refused, _ := startRefusedLoop(t)
	<-refused
	defer d.landingHolds.release(landingHoldRebuildOM)

	if got := d.landingPasses.Load(); got != 0 {
		t.Fatalf("in-flight count = %d after the refusal, want 0", got)
	}
}

// TestLandingWorkerLoopRefusedPassResumesAfterRelease pins the loop's way back
// out of the refused branch: once the hold is released, the next pass runs
// rather than the loop idling for good behind a hold that is gone.
func TestLandingWorkerLoopRefusedPassResumesAfterRelease(t *testing.T) {
	t.Parallel()
	d, passes, refused, done := startRefusedLoop(t)
	<-refused
	d.landingHolds.release(landingHoldRebuildOM)

	settlePasses(t, done, 1)
	if got := passes.Load(); got < 1 {
		t.Fatalf("pass body ran %d time(s) after the release, want at least 1", got)
	}
}

// recorderLanding builds a Forgejo rig's worker and returns its candidate gate
// and town root. runner is the tier sweep runner, nil for a town with none; run
// is the daemon's command seam.
func recorderLanding(t *testing.T, runner *config.TierSweepRunnerConfig, run cmdRunFunc) (*land.CandidateGate, string) {
	t.Helper()
	townRoot := gateRunRecorderRoot(t)
	forgejoRigConfig(t, townRoot, "testrig")
	writeOverseerIdentity(t, townRoot, overseerTestName)
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "forgejo-landing.env"), []byte("FORGEJO_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New(), execCmd: run,
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			LandingWorker: &LandingWorkerConfig{Forgejo: &config.ForgejoWorkerConfig{TokenDir: tokenDir}},
			TierSweep:     &config.TierSweepConfig{Enabled: true, Runner: runner}}}}
	forgejoLandingRemote(t, useGitfake(t, d), townRoot, "testrig")
	w, err := d.newRigLandingWorker("testrig")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	lander, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
	}
	gate, ok := lander.Candidate.(*land.CandidateGate)
	if !ok || gate == nil {
		t.Fatalf("Candidate = %T; want the rig's Forgejo gate", lander.Candidate)
	}
	return gate, townRoot
}

// throttleKubectl answers the runner pod lookup and its cpu.stat read as a
// control cluster's kubectl would, and records each argv. Any other command is
// refused.
func throttleKubectl(argvs *[][]string) cmdRunFunc {
	return func(cmd *exec.Cmd) ([]byte, []byte, error) {
		if len(cmd.Args) == 0 || cmd.Args[0] != "kubectl" {
			return nil, nil, fmt.Errorf("unexpected command %q", cmd.Args)
		}
		*argvs = append(*argvs, cmd.Args)
		if slices.Contains(cmd.Args, "get") {
			return []byte("pod/" + runnerPod + "\n"), nil, nil
		}
		return []byte("nr_periods 40\nnr_throttled 7\nthrottled_usec 3100\n"), nil, nil
	}
}

// argvEndsWith reports whether argv ends with exactly want, and false when
// argv is shorter than want rather than slicing out of bounds.
func argvEndsWith(argv, want []string) bool {
	return len(argv) >= len(want) && slices.Equal(argv[len(argv)-len(want):], want)
}

// TestLandingWorkerGateRecorderIsSet: the candidate gate a Forgejo rig builds
// records each finished run, and the row's throttle is read through the control
// cluster's kubectl.
func TestLandingWorkerGateRecorderIsSet(t *testing.T) {
	t.Parallel()
	var argvs [][]string
	gate, townRoot := recorderLanding(t, &config.TierSweepRunnerConfig{
		Backend: config.TierSweepRunnerKubernetes, Context: "control"}, throttleKubectl(&argvs))
	if gate.Recorder == nil {
		t.Fatal("gate.Recorder is nil; a Forgejo rig's finished gate runs would record no row")
	}
	gate.Recorder(land.GateRun{Rig: "testrig", Bead: "gt-a", SHA: "c0ffee", Passed: true})
	runs := gateRunRecorderRows(t, townRoot)
	if len(runs) != 1 {
		t.Fatalf("the gate run log holds %d row(s), want 1", len(runs))
	}
	if p, th, us := runs[0].RunnerPeriods, runs[0].RunnerThrottled, runs[0].RunnerThrottledUsec; p != 40 || th != 7 || us != 3100 {
		t.Errorf("counters = (%d, %d, %d), want (40, 7, 3100)", p, th, us)
	}
	if len(argvs) != 2 {
		t.Fatalf("the recorder ran kubectl %d time(s), want a pod lookup then the read", len(argvs))
	}
	for _, argv := range argvs {
		if i := slices.Index(argv, "--context"); i < 0 || i+1 >= len(argv) || argv[i+1] != "control" {
			t.Errorf("kubectl argv %q does not name the control cluster's context", argv)
		}
	}
	wantRead := runnerThrottleArgs(runnerPod)
	if !argvEndsWith(argvs[1], wantRead) {
		t.Errorf("kubectl argv %q does not end with the read into the named runner pod %q", argvs[1], wantRead)
	}
}

// TestLandingWorkerGateRecorderArgvSuffix: argvEndsWith tells a suffix that
// matches from one that does not, and a short argv is a false rather than a
// panic.
func TestLandingWorkerGateRecorderArgvSuffix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
		want []string
		ends bool
	}{
		{name: "argv shorter than want", argv: []string{"kubectl", "exec"}, want: []string{"exec", "pod", "cat"}, ends: false},
		{name: "argv ending in want", argv: []string{"kubectl", "-n", "forgejo", "exec", "pod", "cat"}, want: []string{"exec", "pod", "cat"}, ends: true},
		{name: "argv of enough length ending in something else", argv: []string{"kubectl", "-n", "forgejo", "exec", "other", "cat"}, want: []string{"exec", "pod", "cat"}, ends: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := argvEndsWith(tt.argv, tt.want); got != tt.ends {
				t.Errorf("argvEndsWith(%q, %q) = %v, want %v", tt.argv, tt.want, got, tt.ends)
			}
		})
	}
}

// TestLandingWorkerGateRecorderWithoutControlClusterLeavesCountersUnmeasured: a
// town with no kubernetes runner has no control cluster, so the recorder runs no
// kubectl and the counters read -1, never a zero.
func TestLandingWorkerGateRecorderWithoutControlClusterLeavesCountersUnmeasured(t *testing.T) {
	t.Parallel()
	var argvs [][]string
	gate, townRoot := recorderLanding(t, nil, throttleKubectl(&argvs))
	gate.Recorder(land.GateRun{Rig: "testrig", Bead: "gt-a", SHA: "c0ffee", Passed: true})
	runs := gateRunRecorderRows(t, townRoot)
	if len(runs) != 1 {
		t.Fatalf("the gate run log holds %d row(s), want 1", len(runs))
	}
	if p, th, us := runs[0].RunnerPeriods, runs[0].RunnerThrottled, runs[0].RunnerThrottledUsec; p != -1 || th != -1 || us != -1 {
		t.Errorf("counters = (%d, %d, %d), want all -1 with no control cluster", p, th, us)
	}
	if len(argvs) != 0 {
		t.Errorf("the recorder ran kubectl %q with no control cluster, want no call", argvs)
	}
}

// TestLandingWorkerGateRecorderKubectlFailureLeavesCountersUnmeasured: a kubectl
// that fails still appends the row, with the counters at -1, and its stderr
// stays out of the recorded row and the gate run log.
func TestLandingWorkerGateRecorderKubectlFailureLeavesCountersUnmeasured(t *testing.T) {
	t.Parallel()
	const stderr = "error: unable to connect"
	gate, townRoot := recorderLanding(t, &config.TierSweepRunnerConfig{
		Backend: config.TierSweepRunnerKubernetes, Context: "control"},
		func(*exec.Cmd) ([]byte, []byte, error) {
			return nil, []byte(stderr), errors.New("exit status 1")
		})
	gate.Recorder(land.GateRun{Rig: "testrig", Bead: "gt-a", SHA: "c0ffee", Passed: true})
	runs := gateRunRecorderRows(t, townRoot)
	if len(runs) != 1 {
		t.Fatalf("the gate run log holds %d row(s), want 1", len(runs))
	}
	if p, th, us := runs[0].RunnerPeriods, runs[0].RunnerThrottled, runs[0].RunnerThrottledUsec; p != -1 || th != -1 || us != -1 {
		t.Errorf("counters = (%d, %d, %d), want all -1 after a failed kubectl", p, th, us)
	}
	row, err := json.Marshal(runs[0])
	if err != nil {
		t.Fatalf("marshal the recorded row: %v", err)
	}
	if bytes.Contains(row, []byte(stderr)) {
		t.Errorf("the recorded row %s carries kubectl's stderr %q; want it unrecorded", row, stderr)
	}
	logged, err := os.ReadFile(filepath.Join(townRoot, ".runtime", "metrics", "gate-runs.jsonl"))
	if err != nil {
		t.Fatalf("read the gate run log: %v", err)
	}
	if bytes.Contains(logged, []byte(stderr)) {
		t.Errorf("the gate run log carries kubectl's stderr %q; want it unrecorded", stderr)
	}
}

// TestLandingWorkerGateRecorderAbsent: a rig that builds no candidate gate is
// refused before any gate exists, so no gate run row is written under its town.
func TestLandingWorkerGateRecorderAbsent(t *testing.T) {
	t.Parallel()
	townRoot := gateRunRecorderRoot(t)
	rigPath := filepath.Join(townRoot, "testrig")
	if err := os.MkdirAll(filepath.Join(rigPath, ".repo.git"), 0o755); err != nil {
		t.Fatalf("mkdir .repo.git: %v", err)
	}
	writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"testrig","default_branch":"main"}`)
	d := &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New()}
	useGitfake(t, d).InitBare(t, filepath.Join(rigPath, ".repo.git"))
	if _, err := d.newRigLandingWorker("testrig"); err == nil {
		t.Fatal("newRigLandingWorker built a worker for a rig with no merge_queue.forgejo block; want it refused")
	}
	if runs := gateRunRecorderRows(t, townRoot); len(runs) != 0 {
		t.Errorf("the gate run log holds %d row(s) for a rig with no candidate gate, want none", len(runs))
	}
}

// updateRecorder is a beads client that records every Update it is asked for,
// and fails them when err is set.
type updateRecorder struct {
	*beadsfake.Fake
	updates []beads.UpdateOptions
	err     error
}

func (u *updateRecorder) Update(id string, opts beads.UpdateOptions) error {
	u.updates = append(u.updates, opts)
	if u.err != nil {
		return u.err
	}
	return u.Fake.Update(id, opts)
}

// TestFollowupBeadsAppend: AppendFollowup adds a landing's line, box and labels
// to an open bundle with one Update, and writes nothing to a bead that is not
// open or whose body InsertFollowupLines refuses; a failing Update is returned.
func TestFollowupBeadsAppend(t *testing.T) {
	t.Parallel()
	const body = "## Goal\n- the first finding\n\n## Acceptance\n- [ ] the first box\n"
	add := land.FollowupAddition{Lines: []string{"- the second finding"}, Boxes: []string{"- [ ] the second box"}, Labels: []string{"fp:second"}}
	tests := []struct {
		name        string
		target      string
		status      string
		body        string
		updateErr   error
		wantUpdates int
		wantErr     string
		wantFull    bool
		wantGuard   bool
	}{
		{name: "an open bead gets one update", status: "open", body: body, wantUpdates: 1},
		{name: "a bead that cannot be read is an error", target: "gt-missing", status: "open", body: body, wantErr: "gt-missing"},
		{name: "an in_progress bead is refused", status: "in_progress", body: body, wantErr: "in_progress"},
		{name: "a body with no box to place by is refused", status: "open", body: "## Goal\n- a finding\n", wantErr: "no room", wantFull: true},
		{name: "a guard that is not held says the bundle changed", status: "open", body: body, updateErr: beads.ErrGuardNotHeld, wantUpdates: 1, wantErr: "changed since it was read", wantGuard: true},
		{name: "a failing update is returned", status: "open", body: body, updateErr: errors.New("dolt is down"), wantUpdates: 1, wantErr: "dolt is down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bd := &updateRecorder{Fake: beadsfake.New(beadsfake.WithPrefix("gt")), err: tt.updateErr}
			bd.Seed(beads.Issue{ID: "gt-b", Title: "Found: bundle", Status: tt.status, Type: "task", Description: tt.body, AcceptanceCriteria: "- [ ] the first box"})

			id := "gt-b"
			if tt.target != "" {
				id = tt.target
			}

			err := followupBeads{client: bd}.AppendFollowup(id, add)

			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("AppendFollowup error = %v, want one containing %q", err, tt.wantErr)
			}
			if full := errors.Is(err, land.ErrBundleFull); full != tt.wantFull {
				t.Errorf("errors.Is(err, land.ErrBundleFull) = %v, want %v for %v", full, tt.wantFull, err)
			}
			if len(bd.updates) != tt.wantUpdates {
				t.Fatalf("updates = %d, want %d", len(bd.updates), tt.wantUpdates)
			}
			if tt.wantGuard && !errors.Is(err, beads.ErrGuardNotHeld) {
				t.Errorf("AppendFollowup error = %v, want it to wrap beads.ErrGuardNotHeld", err)
			}
			if tt.wantUpdates > 0 {
				sum := sha256.Sum256([]byte("- [ ] the first box"))
				if got := bd.updates[0].IfAcceptance; got != hex.EncodeToString(sum[:]) {
					t.Errorf("IfAcceptance = %q, want the sha256 of the block read", got)
				}
			}
			if tt.wantUpdates == 0 || tt.updateErr != nil {
				return
			}
			up := bd.updates[0]
			if up.Description == nil || !strings.Contains(*up.Description, "- the first finding\n- the second finding\n") {
				t.Errorf("description = %v, want the line after the first", up.Description)
			}
			if up.Acceptance == nil || *up.Acceptance != "- [ ] the first box\n- [ ] the second box" {
				t.Errorf("acceptance = %v, want the existing box and the new one", up.Acceptance)
			}
			if !slices.Equal(up.AddLabels, add.Labels) {
				t.Errorf("labels = %v, want %v", up.AddLabels, add.Labels)
			}
		})
	}
}

// TestLandingWorkerControlClusterExecReadsThroughPatrol: the control-cluster
// seam reads the patrol config the way every other reader does, through
// patrol(), so it never races the heartbeat's reload that swaps the field under
// patrolMu. Run under -race, a direct read of the field is a DATA RACE here.
func TestLandingWorkerControlClusterExecReadsThroughPatrol(t *testing.T) {
	t.Parallel()
	cli := newFakeCLIFor(func(cliCall) cliReply { return cliReply{stderr: "refused\n", code: 1} })
	d := nodeDiskDaemon(t, cli, nodeDiskPatrol(ciCacheTestContext))
	exec := d.controlClusterExec()

	const rounds = 200
	swapped := make(chan struct{})
	go func() {
		defer close(swapped)
		for i := 0; i < rounds; i++ {
			d.patrolMu.Lock()
			d.patrolConfig = nodeDiskPatrol(ciCacheTestContext)
			d.patrolMu.Unlock()
		}
	}()
	for i := 0; i < rounds; i++ {
		if _, err := exec(context.Background(), runnerThrottleArgs(runnerPod)...); err == nil {
			t.Fatal("controlClusterExec: want the failed kubectl's error, got none")
		}
	}
	within(t, 10*time.Second, "the config swapper", swapped)
}

// landingLoopFixture turns the fixture's landing patrol on and makes its rig
// operational, so the loop takes its pass branch rather than skipping, and
// gives the daemon a context the test cancels to stop the loop.
func landingLoopFixture(t *testing.T, d *Daemon) context.CancelFunc {
	t.Helper()
	d.patrolConfig.Patrols.LandingWorker.Enabled = true
	registerTestRigs(t, d.config.TownRoot, map[string]string{"gastown": "ga"})
	d.rigBeadShowFn = func(_, id string) (*beads.Issue, error) { return &beads.Issue{ID: id}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx = ctx
	t.Cleanup(cancel)
	return cancel
}

// TestRigListedForGateAheadLandsSerially pins that gate ahead is gone (gt-6iq8m3):
// a rig the gate_ahead block lists still gets a Worker with no GateAhead hook
// and a Lander with no CandidateBuilt hook or AheadSlot. It builds the worker
// through the daemon's own construction and runs no program.
func TestRigListedForGateAheadLandsSerially(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	d := newForgejoPromoteDaemon(t, townRoot, "")
	d.patrolConfig.Patrols.LandingWorker.GateAhead = &config.GateAheadConfig{Rigs: []string{"gastown"}, MinReady: 3}
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	l, ok := w.Lander.(*land.Lander)
	if !ok {
		t.Fatalf("Lander = %T, want *land.Lander", w.Lander)
	}
	if l.Ahead2 != nil {
		t.Error("the listed rig's Lander was given an AheadSlot")
	}
	if l.CandidateBuilt != nil {
		t.Error("the listed rig's Lander was given a CandidateBuilt hook")
	}
	if w.GateAhead != nil {
		t.Error("the listed rig's Worker was given a GateAhead hook")
	}
}

// TestPatrolGuardLandingWorkerPass pins the pass's per-iteration guard (gt-xjutzc):
// a panic is recovered, the pass count balanced, no run recorded; interval zero needs no fake time.
func TestPatrolGuardLandingWorkerPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, logs, _ := landingDrainDaemon(t)
		cancel := landingLoopFixture(t, d)
		var passes atomic.Int32
		pass := func(context.Context) landworker.Report {
			if passes.Add(1) == 1 {
				panic("pass boom")
			}
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingWorker: &LandingWorkerConfig{Enabled: false}}}
			cancel()
			return landworker.Report{}
		}
		go d.landingWorkerLoop("gastown", 0, pass)
		synctest.Wait()
		if passes.Load() != 2 || d.landingPassCount() != 0 {
			t.Fatalf("passes = %d, landingPassCount = %d; want 2, 0", passes.Load(), d.landingPassCount())
		}
		assertNoLandingWorkerRun(t, d)
		if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:landing_worker" || recs[0].value != "pass boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:landing_worker record holding the panic", recs)
		}
		if !strings.Contains(logs.String(), "the pass panicked") {
			t.Errorf("log = %q, want it to say the pass panicked", logs.String())
		}
	})
}

// TestPatrolGuardLandingWorkerManager pins the manager's guards (gt-5xnlfu,
// gt-esg3u7): a deploy watch start that panics on every tick is recorded as
// patrol:landing_worker_manager, lw.mu is free, and the rig worker still starts
// in the same tick, after the panic. The store keeps one record per step, so
// each later tick replaces it: the record's time moves with the tick. The
// monitors are marked started, and the rig's repository is absent, so no om,
// hm, deploy or git I/O runs. Without the guard around the deploy watch start
// the panic ends the test.
func TestPatrolGuardLandingWorkerManager(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		townRoot := t.TempDir()
		registerTestRigs(t, townRoot, map[string]string{"gastown": "ga"})
		clock := clockwork.NewFakeClockAt(time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC))
		logs := &syncBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d := &Daemon{
			config: &Config{TownRoot: townRoot},
			logger: log.New(logs, "", 0),
			ctx:    ctx,
			clock:  clock,
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				LandingWorker: &LandingWorkerConfig{Enabled: true, IntervalStr: "1m"},
			}},
		}
		// Marking the monitors started makes their starts no-ops: their goroutines would read om and hm.
		d.omSkew.start.Do(func() {})
		d.hmSkew.start.Do(func() {})
		d.deployWatchBuild = func() (*deployWatch, string) {
			panic("deploy boom")
		}
		lw := &landingWorkers{running: map[string]bool{}}
		go d.runLandingWorkerManager(lw)

		synctest.Wait()
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 {
			t.Fatalf("heartbeat panics after the first tick = %d records, want exactly one: %+v", len(recs), recs)
		}
		if recs[0].step != "patrol:landing_worker_manager" || recs[0].value != "deploy boom" {
			t.Fatalf("heartbeat panics = %+v, want one patrol:landing_worker_manager record holding the panic", recs)
		}
		first := recs[0].at
		if !lw.mu.TryLock() {
			t.Fatal("lw.mu is held after the recovered panic")
		}
		lw.mu.Unlock()
		if !strings.Contains(logs.String(), "landing_worker: gastown: not starting") {
			t.Fatalf("log = %q, want the rig worker started on the tick whose deploy watch panicked", logs.String())
		}

		clock.Advance(time.Minute)
		synctest.Wait()
		recs = d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 {
			t.Fatalf("heartbeat panics after the next tick = %d records, want exactly one: %+v", len(recs), recs)
		}
		if recs[0].step != "patrol:landing_worker_manager" || recs[0].value != "deploy boom" {
			t.Errorf("heartbeat panics = %+v after the next tick, want the panic recorded again", recs)
		}
		if want := first.Add(time.Minute); !recs[0].at.Equal(want) {
			t.Errorf("heartbeat panic at %v after the next tick, want %v: the second tick's recording replaces the first", recs[0].at, want)
		}
	})
}

// panicOnceWriter is a daemon log writer that panics on the first write whose
// text holds marker and passes every other write to w.
type panicOnceWriter struct {
	w      *syncBuffer
	marker string
	spent  atomic.Bool
}

func (p *panicOnceWriter) Write(b []byte) (int, error) {
	if strings.Contains(string(b), p.marker) && p.spent.CompareAndSwap(false, true) {
		panic("announce boom")
	}
	return p.w.Write(b)
}

// TestPatrolGuardLandingWorkerManagerAnnounce pins the snapshot-and-announce
// step (gt-esg3u7): a panic in the enabled log is recorded for its tick, the rig
// worker still starts in that same tick, and the announce is retried on the next
// tick because it was not logged. The monitors are marked started and the deploy
// watch build returns a hold, so no om, hm, deploy or git I/O runs.
func TestPatrolGuardLandingWorkerManagerAnnounce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		townRoot := t.TempDir()
		registerTestRigs(t, townRoot, map[string]string{"gastown": "ga"})
		clock := clockwork.NewFakeClockAt(time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC))
		logs := &syncBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d := &Daemon{
			config: &Config{TownRoot: townRoot},
			logger: log.New(&panicOnceWriter{w: logs, marker: "landing_worker: enabled"}, "", 0),
			ctx:    ctx,
			clock:  clock,
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				LandingWorker: &LandingWorkerConfig{Enabled: true, IntervalStr: "1m"},
			}},
		}
		d.omSkew.start.Do(func() {})
		d.hmSkew.start.Do(func() {})
		d.deployWatchBuild = func() (*deployWatch, string) {
			return nil, "test hold"
		}
		lw := &landingWorkers{running: map[string]bool{}}
		go d.runLandingWorkerManager(lw)

		synctest.Wait()
		if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:landing_worker_manager" || recs[0].value != "announce boom" {
			t.Fatalf("heartbeat panics = %+v, want one patrol:landing_worker_manager record holding the announce panic", recs)
		}
		if !strings.Contains(logs.String(), "landing_worker: gastown: not starting") {
			t.Fatalf("log = %q, want the rig worker started on the tick whose announce panicked", logs.String())
		}
		if strings.Contains(logs.String(), "landing_worker: enabled") {
			t.Fatalf("log = %q, want no announce logged on the tick whose announce panicked", logs.String())
		}

		clock.Advance(time.Minute)
		synctest.Wait()
		if n := strings.Count(logs.String(), "landing_worker: enabled"); n != 1 {
			t.Errorf("announce logged %d times after the next tick, want once: the announce is retried", n)
		}
		if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 {
			t.Errorf("heartbeat panics = %+v after the next tick, want still one record", recs)
		}
	})
}

func TestClearLandedIntents(t *testing.T) {
	t.Parallel()
	takeover := land.Work{BeadID: endBead, Branch: "crew/overseer/" + endBead, Worker: "town/crew/overseer"}
	tests := []struct {
		name, wantWork string
		reader         beadReader
		work           land.Work
		wantErr        bool
		want           intent.Desired
		// logged, when set, collects the lines the call logs.
		logged *[]string
	}{
		{"takeover clears the polecat seat", "", workBeadStore{endBead: {ID: endBead, Assignee: endRig + "/polecats/ledger"}}, takeover, false, intent.DesiredStop, nil},
		{"unreadable bead keeps the seat submitted", endBead, unreadableBeads{}, takeover, true, intent.DesiredSubmitted, nil},
		{"a polecat landing clears its own seat without reading the bead", "", unreadableBeads{}, land.Work{BeadID: endBead, Branch: "polecat/ledger/" + endBead, Worker: "ledger"}, false, intent.DesiredStop, nil},
		{"a takeover that names no seat logs once and writes nothing", endBead, workBeadStore{endBead: {ID: endBead, Assignee: "town/crew/overseer"}}, takeover, false, intent.DesiredSubmitted, new([]string)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			seat := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: "ledger"}
			if err := intent.MarkSubmitted(town, seat, endBead, "gt done", time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			logf := t.Logf
			if tt.logged != nil {
				logf = func(format string, args ...any) {
					*tt.logged = append(*tt.logged, fmt.Sprintf(format, args...))
				}
			}
			if err := clearLandedIntents(town, endRig, tt.reader, logf, tt.work); (err != nil) != tt.wantErr {
				t.Fatalf("clearLandedIntents error = %v, want error %v", err, tt.wantErr)
			}
			rec, err := intent.Read(town, seat)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Desired != tt.want || rec.WorkBead != tt.wantWork {
				t.Errorf("ledger = desired %q work bead %q, want desired %q work bead %q", rec.Desired, rec.WorkBead, tt.want, tt.wantWork)
			}
			if tt.logged == nil {
				return
			}
			if len(*tt.logged) != 1 || !strings.Contains((*tt.logged)[0], endBead) {
				t.Errorf("logged %q, want one line naming bead %s", *tt.logged, endBead)
			}
			// A takeover that names no seat ends nothing and creates no seat
			// record, so a seat no step wrote still reads the zero record.
			unwritten := intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}
			if got, err := intent.Read(town, unwritten); err != nil || !reflect.DeepEqual(got, intent.Record{}) {
				t.Errorf("intent record of %s = %+v (err %v), want none written", endPolecat, got, err)
			}
		})
	}
}
