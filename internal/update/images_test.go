package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

const (
	imgOldCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	imgNewCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	imgWait      = 10 * time.Second
	imgPoll      = 5 * time.Second
)

// imgRef is a registry digest reference for image at digest byte d.
func imgRef(image, d string) string {
	return "registry.internal:5000/gastown/" + image + "@sha256:" + strings.Repeat(d, 64)
}

// oldPair and newPair are the two pairs the install tests move between.
var (
	oldPair = ImagePair{Daemon: imgRef("gastown-daemon", "1"), Polecat: imgRef("gastown-polecat", "2"), Commit: imgOldCommit}
	newPair = ImagePair{Daemon: imgRef("gastown-daemon", "3"), Polecat: imgRef("gastown-polecat", "4"), Commit: imgNewCommit}
)

// fakeImageLedger keeps the record in memory and can refuse a read or a write.
type fakeImageLedger struct {
	rec      ImageRecord
	readErr  error
	writeErr error
	writes   []ImageRecord
}

func (l *fakeImageLedger) Read() (ImageRecord, error) {
	if l.readErr != nil {
		return ImageRecord{}, l.readErr
	}
	return l.rec, nil
}

func (l *fakeImageLedger) Write(rec ImageRecord) error {
	if l.writeErr != nil {
		return l.writeErr
	}
	l.rec = rec
	l.writes = append(l.writes, rec)
	return nil
}

// RunningPair is the container daemon's read: the record's current pair.
func (l *fakeImageLedger) RunningPair(context.Context) (ImagePair, error) {
	rec, err := l.Read()
	return rec.Current, err
}

// fakeImageSwap is the daemon's side of a swap and the probe that reads it. A
// pair whose daemon ref is in stuck is applied, but the daemon comes up
// reporting no build; a ref in fail refuses the swap outright. A ref in
// gatewayFail fails the swap at the bd gateway step, before the daemon moves, as
// the pod swap reports it. bd is the gateway image the fake's cluster runs, which
// a pair that names one puts in force.
type fakeImageSwap struct {
	ledger  *fakeImageLedger
	running string
	applied []ImagePair
	// seenAtApply is the ledger's record at each Apply, in order.
	seenAtApply []ImageRecord
	stuck       map[string]bool
	fail        map[string]error
	gatewayFail map[string]error
	bd          string
}

func (s *fakeImageSwap) Apply(_ context.Context, pair ImagePair) error {
	s.applied = append(s.applied, pair)
	s.seenAtApply = append(s.seenAtApply, s.ledger.rec)
	if pair.Bd != "" {
		s.bd = pair.Bd
	}
	if err := s.gatewayFail[pair.Bd]; err != nil {
		return GatewayStepError{Err: err}
	}
	if err := s.fail[pair.Daemon]; err != nil {
		return err
	}
	if s.stuck[pair.Daemon] {
		s.running = ""
		return nil
	}
	s.running = pair.Commit
	return nil
}

// DaemonVersion is the probe the wait reads: the commit the daemon reports.
func (s *fakeImageSwap) DaemonVersion(context.Context) (string, error) {
	return s.running, nil
}

func (s *fakeImageSwap) GTVersion(context.Context) (string, error)  { return "", nil }
func (s *fakeImageSwap) ImageLabel(context.Context) (string, error) { return "", nil }
func (s *fakeImageSwap) Health(context.Context) (string, error)     { return "", nil }

// fakeHostInstaller stands in for the host install every cycle runs.
type fakeHostInstaller struct {
	calls  int
	result InstallResult
	err    error
}

func (f *fakeHostInstaller) Install(_ context.Context, sha string) (InstallResult, error) {
	f.calls++
	res := f.result
	if res.Event == "" {
		res = InstallResult{Event: "installed", Commit: sha, Prev: "-"}
	}
	return res, f.err
}

// imageFixture is one digest install wired to fakes: a ledger that holds oldPair
// as running, a daemon that comes up on whatever it is given, and a values
// file for newPair.
type imageFixture struct {
	inst   *DigestInstaller
	host   *fakeHostInstaller
	ledger *fakeImageLedger
	swap   *fakeImageSwap
	notify *notifyfake.Recorder
	clock  *fakeDrainClock
	path   string
}

func newImageFixture(t *testing.T, recorded ImageRecord) *imageFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "images.yaml")
	if err := imagevalues.Write(path, imagevalues.Values{Daemon: newPair.Daemon, Polecat: newPair.Polecat, Commit: newPair.Commit}); err != nil {
		t.Fatalf("write the values file: %v", err)
	}
	ledger := &fakeImageLedger{rec: recorded}
	swap := &fakeImageSwap{ledger: ledger, running: recorded.Current.Commit}
	clock := &fakeDrainClock{now: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	host := &fakeHostInstaller{}
	notes := notifyfake.New()
	return &imageFixture{
		inst: &DigestInstaller{
			Inner: host,
			Path:  path,
			Images: ImageDeps{
				Ledger:  ledger,
				Running: ledger,
				Swap:    swap,
				Verify:  swap,
				Clock:   clock,
				Sleep:   clock.sleep,
				Wait:    imgWait,
				Poll:    imgPoll,
				Notify:  notes,
			},
		},
		host:   host,
		ledger: ledger,
		swap:   swap,
		notify: notes,
		clock:  clock,
		path:   path,
	}
}

// fakeRunningPair is the pod's read of the pair its Deployment runs: the daemon
// container's image and the polecat annotation, with no commit, as a Deployment
// names none.
type fakeRunningPair struct {
	pair  ImagePair
	err   error
	calls int
}

func (r *fakeRunningPair) RunningPair(context.Context) (ImagePair, error) {
	r.calls++
	if r.err != nil {
		return ImagePair{}, r.err
	}
	return r.pair, nil
}

// clusterPair is the pair a Deployment ran before an install: both images, and
// no commit to name the build with.
var clusterPair = ImagePair{Daemon: imgRef("gastown-daemon", "5"), Polecat: imgRef("gastown-polecat", "6")}

// TestPodInstallRestoresTheClusterPair holds a pod install's restore: the values
// file the update Job's init container wrote names only the new pair, and no
// digest install has run in this town, so the record names nothing. The pair the
// Deployment runs is read before the swap and recorded as previous, and a check
// that fails puts it back.
func TestPodInstallRestoresTheClusterPair(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{})
	running := &fakeRunningPair{pair: clusterPair}
	f.inst.Images.Running = running
	f.inst.PairCheck = func(context.Context, ImagePair) error {
		return PairCheckError{Check: CheckRunningDigests, Err: errors.New("the pod runs another digest")}
	}

	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if ClassifyInstall(res) != ResultFailed {
		t.Fatalf("result = %+v, want the failed check to fail the install", res)
	}
	if running.calls != 2 {
		t.Errorf("the cluster pair was read %d times, want once before the swap and once after the restore to confirm its images", running.calls)
	}
	if want := (ImageRecord{Current: newPair, Previous: clusterPair}); f.swap.seenAtApply[0] != want {
		t.Errorf("the record at the swap = %+v, want the cluster pair recorded as previous before the service changes", f.swap.seenAtApply[0])
	}
	if got := f.swap.applied; len(got) != 2 || got[0] != newPair || got[1] != clusterPair {
		t.Errorf("applied = %+v, want the new pair, then the cluster pair put back", got)
	}
	if want := (RollbackRecord{Check: CheckRunningDigests, Restored: clusterPair}); res.Rollback == nil || *res.Rollback != want {
		t.Errorf("rollback = %+v, want %+v", res.Rollback, want)
	}
	if want := (ImageRecord{Current: clusterPair, Previous: clusterPair}); f.ledger.rec != want {
		t.Errorf("record after the restore = %+v, want %+v", f.ledger.rec, want)
	}
	if n := len(f.notify.Escalations()); n != 0 {
		t.Errorf("a restore that holds raised %d escalations, want none", n)
	}
}

// TestPodInstallRefusesWhenTheRunningPairIsUnreadable: an install that cannot
// read the pair the daemon runs could not put anything back, so it refuses
// before the host install, the swap or any write.
func TestPodInstallRefusesWhenTheRunningPairIsUnreadable(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: oldPair})
	f.inst.Images.Running = &fakeRunningPair{err: errors.New("kubectl for the running pair read exited 1")}

	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err == nil || !strings.Contains(err.Error(), "the pair the daemon runs now") || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("Install = %+v, %v; want the unreadable pair refused with nothing changed", res, err)
	}
	if f.host.calls != 0 {
		t.Errorf("the host install ran %d times, want none", f.host.calls)
	}
	if len(f.swap.applied) != 0 {
		t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
	}
	if want := (ImageRecord{Current: oldPair}); f.ledger.rec != want || len(f.ledger.writes) != 0 {
		t.Errorf("record = %+v after %d writes, want %+v and none", f.ledger.rec, len(f.ledger.writes), want)
	}
}

// TestInstallRefusesWithoutAReadOfTheRunningPair: an install with no seam that
// reads the pair the daemon runs could record nothing to restore, so it refuses
// before the host install, the swap or any write.
func TestInstallRefusesWithoutAReadOfTheRunningPair(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: oldPair})
	f.inst.Images.Running = nil

	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err == nil || !strings.Contains(err.Error(), "no read of the pair the daemon runs is wired") {
		t.Fatalf("Install = %+v, %v; want the missing running pair read refused", res, err)
	}
	if f.host.calls != 0 {
		t.Errorf("the host install ran %d times, want none", f.host.calls)
	}
	if len(f.swap.applied) != 0 {
		t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
	}
	if want := (ImageRecord{Current: oldPair}); f.ledger.rec != want || len(f.ledger.writes) != 0 {
		t.Errorf("record = %+v after %d writes, want %+v and none", f.ledger.rec, len(f.ledger.writes), want)
	}
}

// TestRecordedRunningPair is the container daemon's read of the pair it runs: the
// current pair its record holds. A record that cannot be read is an error, never
// an empty pair, which would read as nothing to restore.
func TestRecordedRunningPair(t *testing.T) {
	t.Parallel()

	t.Run("the record's current pair is the pair the daemon runs", func(t *testing.T) {
		t.Parallel()
		ledger := &fakeImageLedger{rec: ImageRecord{Current: oldPair, Previous: newPair}}
		pair, err := (RecordedRunningPair{Ledger: ledger}).RunningPair(context.Background())
		if err != nil {
			t.Fatalf("RunningPair: %v", err)
		}
		if pair != oldPair {
			t.Errorf("RunningPair = %+v, want the record's current pair %+v", pair, oldPair)
		}
	})

	t.Run("an unreadable record is an error, not an empty pair", func(t *testing.T) {
		t.Parallel()
		ledger := &fakeImageLedger{readErr: errors.New("images.json is unreadable")}
		pair, err := (RecordedRunningPair{Ledger: ledger}).RunningPair(context.Background())
		if err == nil || !strings.Contains(err.Error(), "reading the daemon image record") {
			t.Fatalf("RunningPair = %+v, %v; want the unreadable record refused", pair, err)
		}
		if pair != (ImagePair{}) {
			t.Errorf("RunningPair returned %+v with the error, want no pair", pair)
		}
	})
}

// TestInstallAcceptsARecordedClusterPair: a record left by a restored pod install
// holds the images the Deployment ran and no commit. The next install accepts it
// rather than refusing it as damaged, and reads the same pair from the daemon.
func TestInstallAcceptsARecordedClusterPair(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: clusterPair, Previous: clusterPair})

	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if ClassifyInstall(res) != ResultOK {
		t.Fatalf("result = %+v, want a successful install", res)
	}
	if got := f.swap.applied; len(got) != 1 || got[0] != newPair {
		t.Errorf("applied = %+v, want one swap to %+v", got, newPair)
	}
	if want := (ImageRecord{Current: newPair, Previous: clusterPair}); f.swap.seenAtApply[0] != want {
		t.Errorf("the record at the swap = %+v, want the cluster pair recorded as previous", f.swap.seenAtApply[0])
	}
}

func TestInstallByDigestRecordsThePreviousBeforeTheSwap(t *testing.T) {
	t.Parallel()
	running := ImageRecord{Current: oldPair, Previous: ImagePair{}}

	t.Run("the running pair is recorded as previous before the first swap", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, running)
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultOK {
			t.Fatalf("result = %+v, want a successful install", res)
		}
		if len(f.swap.applied) != 1 || f.swap.applied[0] != newPair {
			t.Fatalf("applied = %+v, want one swap to %+v", f.swap.applied, newPair)
		}
		want := ImageRecord{Current: newPair, Previous: oldPair}
		if got := f.swap.seenAtApply[0]; got != want {
			t.Errorf("the ledger at the swap = %+v, want %+v: the previous pair must be on record before the service changes", got, want)
		}
	})

	t.Run("a values file for another commit is refused with nothing changed", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, running)
		_, err := f.inst.Install(context.Background(), imgOldCommit)
		if err == nil || !strings.Contains(err.Error(), "nothing changed") {
			t.Fatalf("Install error = %v, want a refusal that names nothing changed", err)
		}
		assertNothingChanged(t, f, running)
	})

	t.Run("a values file that does not read is refused with nothing changed", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, running)
		f.inst.Path = filepath.Join(t.TempDir(), "missing.yaml")
		if _, err := f.inst.Install(context.Background(), newPair.Commit); err == nil {
			t.Fatal("Install of a missing values file returned no error")
		}
		assertNothingChanged(t, f, running)
	})

	t.Run("a record that cannot be written stops the install before the swap", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, running)
		f.ledger.writeErr = errors.New("disk full")
		if _, err := f.inst.Install(context.Background(), newPair.Commit); err == nil {
			t.Fatal("Install with an unwritable record returned no error")
		}
		// The host install runs before the record is written, so only the
		// service and the record are held to nothing changed.
		if len(f.swap.applied) != 0 {
			t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
		}
		if f.ledger.rec != running {
			t.Errorf("the record changed to %+v, want %+v untouched", f.ledger.rec, running)
		}
	})
}

// assertNothingChanged fails when a refused install reached the host install,
// the swap, or the record.
func assertNothingChanged(t *testing.T, f *imageFixture, record ImageRecord) {
	t.Helper()
	if f.host.calls != 0 {
		t.Errorf("the host install ran %d times, want none", f.host.calls)
	}
	if len(f.swap.applied) != 0 {
		t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
	}
	if len(f.ledger.writes) != 0 || f.ledger.rec != record {
		t.Errorf("the record changed to %+v (writes %d), want %+v untouched", f.ledger.rec, len(f.ledger.writes), record)
	}
}

func TestInstallByDigestRollsBackAnUnhealthyDaemon(t *testing.T) {
	t.Parallel()

	t.Run("a daemon that never reports the new commit is restored to the recorded previous pair", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.stuck = map[string]bool{newPair.Daemon: true}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultFailed {
			t.Fatalf("result = %+v, want a failed install", res)
		}
		if !strings.Contains(res.Reason, "restored "+oldPair.Daemon) {
			t.Errorf("reason = %q, want the restore named", res.Reason)
		}
		if got := f.swap.applied; len(got) != 2 || got[0] != newPair || got[1] != oldPair {
			t.Errorf("applied = %+v, want the new pair then the restore of the previous pair", got)
		}
		if want := (ImageRecord{Current: oldPair, Previous: oldPair}); f.ledger.rec != want {
			t.Errorf("record after restore = %+v, want %+v", f.ledger.rec, want)
		}
		if n := len(f.notify.Escalations()); n != 0 {
			t.Errorf("a restore that holds raised %d escalations, want none", n)
		}
	})

	t.Run("a swap that errors is restored to the recorded previous pair", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.fail = map[string]error{newPair.Daemon: errors.New("compose refused the image")}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !strings.Contains(res.Reason, "the daemon image swap failed") || !strings.Contains(res.Reason, "restored") {
			t.Errorf("reason = %q, want the swap failure and the restore", res.Reason)
		}
		if got := f.swap.applied; len(got) != 2 || got[1] != oldPair {
			t.Errorf("applied = %+v, want a restore of the previous pair after the failed swap", got)
		}
	})

	t.Run("a restore that also fails escalates critically and is reported", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.stuck = map[string]bool{newPair.Daemon: true, oldPair.Daemon: true}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultFailed || strings.Contains(res.Reason, "restored") {
			t.Fatalf("result = %+v, want a failed install that does not claim a restore", res)
		}
		escalations := f.notify.Escalations()
		if len(escalations) != 1 {
			t.Fatalf("escalations = %d, want exactly one", len(escalations))
		}
		if got := escalations[0].Escalation; got.Severity != "critical" || got.Fingerprint != imageRestoreFingerprint {
			t.Errorf("escalation = %+v, want a critical restore escalation", got)
		}
		if want := (ImageRecord{Current: newPair, Previous: oldPair}); f.ledger.rec != want {
			t.Errorf("record after a failed restore = %+v, want %+v: the daemon may still run the new pair", f.ledger.rec, want)
		}
	})

	t.Run("a restore that fails with nothing recorded to restore escalates", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{})
		f.swap.stuck = map[string]bool{newPair.Daemon: true}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !strings.Contains(res.Reason, "no previous daemon image is recorded") {
			t.Errorf("reason = %q, want the missing previous pair named", res.Reason)
		}
		if n := len(f.notify.Escalations()); n != 1 {
			t.Errorf("escalations = %d, want one", n)
		}
	})

	t.Run("an escalation that does not reach the town is named in the failure", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.stuck = map[string]bool{newPair.Daemon: true, oldPair.Daemon: true}
		f.notify.Fail(notifyfake.KindEscalate, errors.New("gt escalate exited 1"))
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !strings.Contains(res.Reason, "the escalation did not reach the town") {
			t.Errorf("reason = %q, want the lost escalation named", res.Reason)
		}
	})
}

// errSwapNotStarted is a swap that refused the daemon's patch before it moved anything.
var errSwapNotStarted = SwapNotStartedError{Err: errors.New("kubectl for the daemon's patch (server dry run) exited 1")}

// writeFailsAfterSwap is a swap after which the record cannot be written.
type writeFailsAfterSwap struct {
	*fakeImageSwap
	ledger *fakeImageLedger
}

func (s writeFailsAfterSwap) Apply(ctx context.Context, pair ImagePair) error {
	err := s.fakeImageSwap.Apply(ctx, pair)
	s.ledger.writeErr = errors.New("images.json is read-only")
	return err
}

// TestSwapNotStartedLeavesThePreviousPair holds a swap that moved nothing.
func TestSwapNotStartedLeavesThePreviousPair(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: oldPair})
	f.swap.fail = map[string]error{newPair.Daemon: errSwapNotStarted}
	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if ClassifyInstall(res) != ResultFailed || res.Exit != 1 || res.Rollback != nil || !strings.Contains(res.Reason, "nothing was moved") {
		t.Errorf("result = %+v, want a failed install with exit 1, no rollback and the swap that moved nothing named", res)
	}
	if got := f.swap.applied; len(got) != 1 || got[0] != newPair {
		t.Errorf("applied = %+v, want the one swap and no restore", got)
	}
	if n := len(f.notify.Escalations()); n != 0 {
		t.Errorf("escalations = %d, want none", n)
	}
	if want := (ImageRecord{Current: oldPair, Previous: oldPair}); f.ledger.rec != want {
		t.Errorf("record = %+v, want %+v: the daemon still runs the previous pair", f.ledger.rec, want)
	}
}

// TestSwapNotStartedRecordWriteFails names the record when its write fails.
func TestSwapNotStartedRecordWriteFails(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: oldPair})
	f.swap.fail = map[string]error{newPair.Daemon: errSwapNotStarted}
	f.inst.Images.Swap = writeFailsAfterSwap{fakeImageSwap: f.swap, ledger: f.ledger}
	if _, err := f.inst.Install(context.Background(), newPair.Commit); err == nil || !strings.Contains(err.Error(), "daemon image record") {
		t.Errorf("Install error = %v, want the failed record write named", err)
	}
}

// TestDigestInstallRestoresAPlainSwapError holds a plain swap error to the restore.
func TestDigestInstallRestoresAPlainSwapError(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: oldPair})
	f.swap.fail = map[string]error{newPair.Daemon: errors.New("compose refused the image")}
	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if got := f.swap.applied; len(got) != 2 || got[1] != oldPair || res.Rollback == nil {
		t.Errorf("applied = %+v, rollback = %+v, want the restore of the previous pair recorded", got, res.Rollback)
	}
}

// TestSwapNotStartedKeepsTheRollbackPair holds the already-running-target path: the
// daemon runs the target and the record holds a rollback pair, the daemon reports
// no commit so the swap runs, and the swap moves nothing. The rollback pair the
// record held survives the write.
func TestSwapNotStartedKeepsTheRollbackPair(t *testing.T) {
	t.Parallel()
	f := newImageFixture(t, ImageRecord{Current: newPair, Previous: oldPair})
	f.swap.running = ""
	f.swap.fail = map[string]error{newPair.Daemon: errSwapNotStarted}
	res, err := f.inst.Install(context.Background(), newPair.Commit)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if ClassifyInstall(res) != ResultFailed || res.Rollback != nil {
		t.Errorf("result = %+v, want a failed install with no rollback", res)
	}
	if got := f.swap.applied; len(got) != 1 || got[0] != newPair {
		t.Errorf("applied = %+v, want the one swap and no restore", got)
	}
	if n := len(f.notify.Escalations()); n != 0 {
		t.Errorf("escalations = %d, want none", n)
	}
	if want := (ImageRecord{Current: newPair, Previous: oldPair}); f.ledger.rec != want {
		t.Errorf("record = %+v, want %+v: the rollback pair is kept", f.ledger.rec, want)
	}
}

// TestSwapNotStartedMatchesTheValueForm holds the form a swap returns. The pod swap
// returns the value, bare or wrapped, and that takes the not-started branch; a
// pointer to the value does not, so that install restores as a plain error does.
func TestSwapNotStartedMatchesTheValueForm(t *testing.T) {
	t.Parallel()

	t.Run("a wrapped value takes the not-started branch", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.fail = map[string]error{newPair.Daemon: fmt.Errorf("swap: %w", errSwapNotStarted)}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if res.Rollback != nil || !strings.Contains(res.Reason, "nothing was moved") {
			t.Errorf("result = %+v, want no rollback and the swap that moved nothing named", res)
		}
		if got := f.swap.applied; len(got) != 1 {
			t.Errorf("applied = %+v, want the one swap and no restore", got)
		}
	})

	t.Run("a pointer to the value restores as a plain error", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.swap.fail = map[string]error{newPair.Daemon: &SwapNotStartedError{Err: errors.New("kubectl exited 1")}}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if got := f.swap.applied; len(got) != 2 || got[1] != oldPair || res.Rollback == nil {
			t.Errorf("applied = %+v, rollback = %+v, want the restore of the previous pair recorded", got, res.Rollback)
		}
	})
}

// TestInstallByDigestRunsThePairCheckAfterTheSwap holds the pair check to the
// forward swap: a check that refuses the pair restores the recorded previous one,
// a check that holds keeps the new pair, and a canceled context is reported as
// the cancel, not as a failed step.
func TestInstallByDigestRunsThePairCheckAfterTheSwap(t *testing.T) {
	t.Parallel()

	t.Run("a check that refuses the pair restores the recorded previous pair", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		var checked []ImagePair
		f.inst.PairCheck = func(_ context.Context, pair ImagePair) error {
			checked = append(checked, pair)
			return errors.New("the pod runs another image")
		}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultFailed {
			t.Fatalf("result = %+v, want a failed install", res)
		}
		if !strings.Contains(res.Reason, "the daemon did not run the pair: the pod runs another image") || !strings.Contains(res.Reason, "restored "+oldPair.Daemon) {
			t.Errorf("reason = %q, want the check and the restore named", res.Reason)
		}
		if len(checked) != 1 || checked[0] != newPair {
			t.Errorf("checked = %+v, want the check run once on the new pair", checked)
		}
		if got := f.swap.applied; len(got) != 2 || got[0] != newPair || got[1] != oldPair {
			t.Errorf("applied = %+v, want the new pair then the restore of the previous pair", got)
		}
		if want := (ImageRecord{Current: oldPair, Previous: oldPair}); f.ledger.rec != want {
			t.Errorf("record after restore = %+v, want %+v", f.ledger.rec, want)
		}
	})

	t.Run("a check that holds keeps the new pair in force", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		f.inst.PairCheck = func(context.Context, ImagePair) error { return nil }
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultOK {
			t.Fatalf("result = %+v, want an installed pair", res)
		}
		if got := f.swap.applied; len(got) != 1 || got[0] != newPair {
			t.Errorf("applied = %+v, want the new pair alone: a check that holds restores nothing", got)
		}
		if want := (ImageRecord{Current: newPair, Previous: oldPair}); f.ledger.rec != want {
			t.Errorf("record = %+v, want %+v", f.ledger.rec, want)
		}
	})

	t.Run("a canceled context after the check is the cancel, not a failed step", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: oldPair})
		ctx, cancel := context.WithCancel(context.Background())
		f.inst.PairCheck = func(context.Context, ImagePair) error {
			cancel()
			return errors.New("the pod runs another image")
		}
		_, err := f.inst.Install(ctx, newPair.Commit)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Install error = %v, want the context cancel", err)
		}
		if got := f.swap.applied; len(got) != 1 {
			t.Errorf("applied = %+v, want no restore after a cancel", got)
		}
	})
}

// TestInstallByDigestChecksARecordedPairTheDaemonAlreadyRuns holds a rerun to the
// pair check: a pair already on record and reported by the daemon is left alone
// only when the check holds it. A check that refuses it is applied again and
// restored to the recorded previous pair, so a pair the pod does not hold is never kept.
func TestInstallByDigestChecksARecordedPairTheDaemonAlreadyRuns(t *testing.T) {
	t.Parallel()

	t.Run("a check that holds leaves the daemon alone with no swap", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: newPair, Previous: oldPair})
		var checked []ImagePair
		f.inst.PairCheck = func(_ context.Context, pair ImagePair) error {
			checked = append(checked, pair)
			return nil
		}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultOK {
			t.Fatalf("result = %+v, want an installed pair", res)
		}
		if len(checked) != 1 || checked[0] != newPair {
			t.Errorf("checked = %+v, want the check run once on the recorded pair", checked)
		}
		if len(f.swap.applied) != 0 {
			t.Errorf("applied = %+v, want no swap when the pair holds", f.swap.applied)
		}
	})

	t.Run("a check that refuses the recorded pair applies it again and restores the previous", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, ImageRecord{Current: newPair, Previous: oldPair})
		f.inst.PairCheck = func(context.Context, ImagePair) error { return errors.New("the pod runs another image") }
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultFailed {
			t.Fatalf("result = %+v, want a failed install", res)
		}
		if got := f.swap.applied; len(got) != 2 || got[0] != newPair || got[1] != oldPair {
			t.Errorf("applied = %+v, want the recorded pair applied again, then the previous pair restored", got)
		}
		if want := (ImageRecord{Current: oldPair, Previous: oldPair}); f.ledger.rec != want {
			t.Errorf("record after restore = %+v, want %+v", f.ledger.rec, want)
		}
	})
}

// TestInstallByDigestRefusesADamagedRecord holds the restore's input: a
// images.json that holds a pair no values file could hold stops the install
// before the host install, the swap, or any write, and the file is left as it was.
func TestInstallByDigestRefusesADamagedRecord(t *testing.T) {
	t.Parallel()
	badDigest := ImagePair{Daemon: "registry.internal:5000/gastown/gastown-daemon@sha256:zz", Polecat: oldPair.Polecat, Commit: imgOldCommit}
	partial := ImagePair{Daemon: oldPair.Daemon}
	shortCommit := ImagePair{Daemon: oldPair.Daemon, Polecat: oldPair.Polecat, Commit: "abc"}
	tests := []struct {
		name string
		rec  ImageRecord
	}{
		{name: "a previous digest that is not sha256 hex", rec: ImageRecord{V: imageRecordVersion, Current: oldPair, Previous: badDigest}},
		{name: "a previous pair that names only a daemon", rec: ImageRecord{V: imageRecordVersion, Current: oldPair, Previous: partial}},
		{name: "a current commit that is not a full commit", rec: ImageRecord{V: imageRecordVersion, Current: shortCommit}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data, err := json.Marshal(tt.rec)
			if err != nil {
				t.Fatalf("encode the record: %v", err)
			}
			path := filepath.Join(dir, imageRecordFileName)
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatalf("write the record: %v", err)
			}
			f := newImageFixture(t, ImageRecord{})
			f.inst.Images.Ledger = FileImageLedger{Dir: dir}

			_, err = f.inst.Install(context.Background(), newPair.Commit)
			if err == nil || !strings.Contains(err.Error(), "damaged pair; nothing changed") {
				t.Fatalf("Install error = %v, want the damaged record refused with nothing changed", err)
			}
			if f.host.calls != 0 {
				t.Errorf("the host install ran %d times, want none", f.host.calls)
			}
			if len(f.swap.applied) != 0 {
				t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			if string(after) != string(data) {
				t.Errorf("the record changed to %s, want it left as it was", after)
			}
		})
	}
}

func TestInstallWithoutImagesIsUnchanged(t *testing.T) {
	t.Parallel()
	const sha = "cccccccccccccccccccccccccccccccccccccccc"
	run := &fakeRun{answer: func(call runCall) (string, int, error) {
		if call.name == "make" {
			return "", 0, nil
		}
		return "install-gt: RESULT installed " + sha + " - -\n", 0, nil
	}}
	inst := &ExecInstaller{RepoRoot: t.TempDir(), Run: run.run}
	res, err := inst.Install(context.Background(), sha)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if ClassifyInstall(res) != ResultOK {
		t.Fatalf("result = %+v, want the installed verdict", res)
	}
	if len(run.calls) != 2 {
		t.Fatalf("commands run = %d, want the build and the installer only: %+v", len(run.calls), run.calls)
	}
	if got := run.calls[0]; got.name != "make" || len(got.args) != 1 || got.args[0] != "gt-installer" {
		t.Errorf("first command = %s %v, want make gt-installer", got.name, got.args)
	}
	if got := run.calls[1]; !strings.HasSuffix(got.name, "gt-installer") || strings.Join(got.args, " ") != "--sha "+sha+" --source gt-update" {
		t.Errorf("second command = %s %v, want the installer for the sha", got.name, got.args)
	}
}

func TestInstallByDigestAgainstARecordedPair(t *testing.T) {
	t.Parallel()
	recorded := ImageRecord{Current: newPair, Previous: oldPair}

	t.Run("a pair on record that the daemon already reports is left alone", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, recorded)
		f.swap.running = newPair.Commit
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultOK {
			t.Fatalf("result = %+v, want a successful install", res)
		}
		if len(f.swap.applied) != 0 {
			t.Errorf("the daemon was swapped to %+v, want no swap", f.swap.applied)
		}
		if f.ledger.rec != recorded {
			t.Errorf("record = %+v, want %+v untouched", f.ledger.rec, recorded)
		}
	})

	t.Run("a pair on record that the daemon does not report is applied again with the recorded previous kept", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, recorded)
		f.swap.running = oldPair.Commit
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultOK {
			t.Fatalf("result = %+v, want a successful install", res)
		}
		if len(f.swap.applied) != 1 || f.swap.applied[0] != newPair {
			t.Fatalf("applied = %+v, want one swap to the pair", f.swap.applied)
		}
		if got := f.swap.seenAtApply[0]; got != recorded {
			t.Errorf("the ledger at the swap = %+v, want %+v: the previous pair must survive a re-run", got, recorded)
		}
	})

	t.Run("a pair on record that does not come up is restored to the recorded previous, not to itself", func(t *testing.T) {
		t.Parallel()
		f := newImageFixture(t, recorded)
		f.swap.running = oldPair.Commit
		f.swap.stuck = map[string]bool{newPair.Daemon: true}
		res, err := f.inst.Install(context.Background(), newPair.Commit)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if ClassifyInstall(res) != ResultFailed || !strings.Contains(res.Reason, "restored "+oldPair.Daemon) {
			t.Fatalf("result = %+v, want a failed install restored to the previous pair", res)
		}
		if got := f.swap.applied; len(got) != 2 || got[1] != oldPair {
			t.Errorf("applied = %+v, want the restore to the previous pair", got)
		}
	})
}
