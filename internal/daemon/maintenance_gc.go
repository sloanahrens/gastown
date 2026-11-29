package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/update"
)

// scheduled_maintenance's gc: history-preserving garbage collection, the
// town's one GC actor (gt-8z769.3).
//
// Per database, in the maintenance window, run CALL dolt_gc('--full',
// '--archive-level=0') over the daemon's SQL connection to the running server
// when either holds:
//   - weekly: its last patrol gc is at least maintenanceGCWeekly old, or it
//     has none recorded;
//   - old-gen growth: its old generation (.dolt/noms/oldgen) is more than
//     maintenanceOldGenGrowth larger than right after its last gc. This one
//     reads the server's data dir, so it applies only where that dir is on
//     this host; in the pod the server's data dir is the Mac's, the week alone
//     decides, and no size is read (gt-lc16x3).
//
// Old-gen is the trigger because it is the growth: the 2026-09-29 offline
// measurement (gt-8z769) showed a full gc reclaims almost nothing on a
// database whose size is commit history, so a total-size trigger fires on
// growth gc cannot remove. A pause marker (internal/doltpause) covers each gc
// call. It never flattens, never rewrites a commit, never pushes.

const (
	// maintenanceGCHolder is the name a gc cycle leaves in maintenanceFlagHolder
	// while it holds maintenanceGCRunning.
	maintenanceGCHolder = "gc cycle"

	// maintenanceGCWeekly is the routine full-gc interval per database,
	// short of seven days by a window's slack so a weekly run does not drift
	// a day later each week.
	maintenanceGCWeekly = 7*24*time.Hour - 4*time.Hour

	// MaintenanceGCCadence is the routine interval between gc's of one
	// database, which the job list judges its dolt_gc row against
	// (maintenanceGCWeekly). Old-gen growth can gc a database sooner.
	MaintenanceGCCadence = maintenanceGCWeekly

	// maintenanceOldGenGrowth is the old-gen growth since the last gc that
	// triggers an early gc: more than 20%.
	maintenanceOldGenGrowth = 1.20

	// maintenanceGCTimeout bounds one CALL dolt_gc('--full', '--archive-level=0').
	// A prod --full gc takes seconds per database (design doc, Problem); ten
	// minutes is a hang, not a slow gc.
	maintenanceGCTimeout = 10 * time.Minute

	// maintenancePauseSlack is how long the pause marker outlives the gc
	// timeout, so a gc cut off at its bound is still covered while the
	// cycle removes the marker. A daemon that dies mid-gc leaves a marker
	// that lapses on its own at this horizon.
	maintenancePauseSlack = 5 * time.Minute

	// maintenanceGCRestartCap is how long a pending upgrade restart waits for
	// a maintenance gc cycle in flight before it restarts anyway (gt-oucgn).
	// It is the gc's own bound, not an invented one: one CALL
	// dolt_gc('--full') is cut off at maintenanceGCTimeout, and the pause
	// marker that covers it outlives the call by maintenancePauseSlack. A
	// call still running past that is stuck — a prod --full gc takes
	// seconds — and a stuck gc must not hold an install forever. It bounds
	// the call, not the cycle: the cycle's backup phase does not count
	// (maintenanceGCUpgradeHold).
	maintenanceGCRestartCap = maintenanceGCTimeout + maintenancePauseSlack

	// maintenanceGCHoldBound bounds only the wait for the landing passes in
	// flight to end after the gc has taken its landing hold (gt-j5q02z). The
	// hold itself lasts the whole cycle: it is taken once the cycle has a
	// database due and released on every exit, so a gc that runs holds new
	// passes off for its run too. A pass that outlasts the bound defers the gc to
	// a later tick rather than parking the landing queue behind a stuck pass.
	maintenanceGCHoldBound = 15 * time.Minute

	// maintenancePauseActor is the actor the gc's pause marker names.
	maintenancePauseActor = "daemon/scheduled_maintenance"

	// maintenancePolecatFreshness is how recent a polecat's "working"
	// heartbeat must be to count in the gc's demand line. Polecats renew it on
	// every gt sub-command; an older one is a stalled or finished session.
	maintenancePolecatFreshness = 15 * time.Minute

	maintenanceGCStateFileName = "maintenance_state.json"

	// maintenanceGCStateMaxBytes bounds the state file the daemon reads: it
	// writes a few KB, so a larger file is not its state (gt-3niiii).
	maintenanceGCStateMaxBytes = 4 << 20

	// maintenanceGCLockWait bounds one database's gc wait for the daemon's
	// Dolt tasks to release doltMaintMu's read side, in maintenanceGCLockPoll
	// steps; the jsonl export (~23 s, on a schedule that lands on ticks)
	// finishes inside it (gt-u15nxv). maintenanceGCLockPolls caps the attempts
	// too, so a clock that does not advance still ends the wait.
	maintenanceGCLockWait  = 60 * time.Second
	maintenanceGCLockPoll  = time.Second
	maintenanceGCLockPolls = int(maintenanceGCLockWait / maintenanceGCLockPoll)
)

// gcMeasure is one database's sizes before or after a gc.
type gcMeasure struct {
	total  int64
	oldGen int64
}

// shouldGCDatabase applies the two triggers to one database. lastGC and
// oldGenBaseline come from its last patrol gc (zero when none is recorded).
func shouldGCDatabase(now, lastGC time.Time, oldGen, oldGenBaseline int64) (bool, string) {
	if lastGC.IsZero() {
		return true, "no patrol gc recorded yet"
	}
	since := now.Sub(lastGC).Round(time.Hour)
	if now.Sub(lastGC) >= maintenanceGCWeekly {
		return true, fmt.Sprintf("weekly: last gc %v ago", since)
	}
	if float64(oldGen) > float64(oldGenBaseline)*maintenanceOldGenGrowth {
		return true, fmt.Sprintf("old-gen grew %s -> %s since last gc %v ago (trigger >%.0f%%)",
			formatBytes(oldGenBaseline), formatBytes(oldGen), since, (maintenanceOldGenGrowth-1)*100)
	}
	return false, fmt.Sprintf("last gc %v ago, old-gen %s vs %s after it", since, formatBytes(oldGen), formatBytes(oldGenBaseline))
}

// shouldGCDatabaseWithoutOldGenSize applies the weekly trigger alone, for a
// database whose old generation this host cannot read: the Dolt server's data
// dir is not on this host (the pod, gt-lc16x3), so its old-gen size is unknown,
// not zero. Growth cannot be judged from an unknown size, and guessing one over
// SQL would be a made-up trigger; a database this stale waits for the week and
// nothing sooner. The growth trigger stays for a host where the directory is
// readable.
func shouldGCDatabaseWithoutOldGenSize(now, lastGC time.Time) (bool, string) {
	if lastGC.IsZero() {
		return true, "no patrol gc recorded yet"
	}
	since := now.Sub(lastGC).Round(time.Hour)
	if now.Sub(lastGC) >= maintenanceGCWeekly {
		return true, fmt.Sprintf("weekly: last gc %v ago", since)
	}
	return false, fmt.Sprintf("last gc %v ago (weekly only: the server's data dir is not on this host)", since)
}

// formatBytes renders a byte count in MiB for logs and escalations.
func formatBytes(n int64) string {
	return fmt.Sprintf("%.1fMiB", float64(n)/(1024*1024))
}

// --- state file ----------------------------------------------------------------

// maintenanceGCState is <town>/daemon/maintenance_state.json: per database,
// when its last patrol gc ran, its size and old-gen size right after it (the
// old-gen size is the growth baseline), and how much that gc reclaimed.
//
// It also carries the skipped-window streak (see maintenance_gc_guard.go): a
// window that closes with gc still deferred on at least one eligible database
// counts once, and a completed or failed run resets the streak.
type maintenanceGCState struct {
	PostGCBytes       map[string]int64     `json:"post_gc_bytes"`
	PostGCOldGenBytes map[string]int64     `json:"post_gc_oldgen_bytes"`
	ReclaimedBytes    map[string]int64     `json:"reclaimed_bytes"`
	LastGC            map[string]time.Time `json:"last_gc"`

	// PendingDeferral is the current window's latest deferral, if any. It is
	// counted into ConsecutiveDeferredWindows once its window has closed.
	PendingDeferral *gcDeferral `json:"pending_deferral,omitempty"`
	// ConsecutiveDeferredWindows is how many windows in a row closed with gc
	// deferred.
	ConsecutiveDeferredWindows int `json:"consecutive_deferred_windows"`
	// LastDeferralReason is the most recent quiet-guard (or lock) reason.
	LastDeferralReason string `json:"last_deferral_reason,omitempty"`
	// DeferralReasons counts deferred attempts per reason over the current
	// streak. It counts attempts, not windows: a busy window can defer on
	// every 5-minute tick, so one window can add up to ~12 to a reason.
	DeferralReasons map[string]int `json:"deferral_reasons,omitempty"`

	// StaleGCAlerts is the set of stale-gc alert keys left open
	// (maintenance_gc_stale.go). It is persisted because a daemon restarts
	// every few hours and an alert whose condition ended while it was down
	// still has to be cleared (gt-g49yk).
	StaleGCAlerts map[string]bool `json:"stale_gc_alerts,omitempty"`

	// ArchiveWatermarks is, per database, the commit cursor the history archive
	// last wrote out (scheduled_maintenance_archive.go, gt-7nxj4): the newest
	// date written and the hashes written at it. The next run reads commits at
	// or after that date and drops those hashes.
	ArchiveWatermarks map[string]ArchiveWatermark `json:"archive_watermarks,omitempty"`

	// ArchiveEventsWatermarks is, per database, the newest events row the
	// history archive last wrote out and the ids inside its lookback window.
	// The events table is in Dolt's dolt_ignore list, so it is in no commit and
	// no backup: this cursor is the live server's only durable position
	// (gt-7nxj4).
	ArchiveEventsWatermarks map[string]EventsArchiveWatermark `json:"archive_events_watermarks,omitempty"`

	// Squash is, per database, the rolling squash's last run: when it started
	// and how it ended. The start is the 24-hour gate a run must pass, so it
	// survives a daemon restart (maintenance_squash.go, gt-5v1fye).
	Squash map[string]squashRunRecord `json:"squash,omitempty"`

	// LastRequestAnswer is the outcome of the last request-driven cycle
	// (maintenance_request.go). It lets a request whose result write failed be
	// re-answered on the next tick instead of rerunning the cycle.
	LastRequestAnswer *gcRequestAnswer `json:"last_request_answer,omitempty"`

	// LastUpdateAlertRunID is the run id of the last failed, partial or
	// aborted update run whose ended-badly alert was announced
	// (update_alerts.go). A daemon restart reads it, so the same run is not
	// announced twice (gt-8xjnw).
	LastUpdateAlertRunID string `json:"last_update_alert_run_id,omitempty"`

	// StateResetAt is when a state write replaced an unreadable file, and
	// StateResetCopy where the old bytes were kept (or why they were not): the
	// squash records the file held are gone, and the squash check holds its gate
	// for a day after the stamp (gt-yvh1vv). Zero and empty on a state never reset.
	StateResetAt   time.Time `json:"state_reset_at,omitzero"`
	StateResetCopy string    `json:"state_reset_copy,omitempty"`
}

// gcDeferral records one window's deferral: when the window closes, why the
// cycle stopped, and the databases still waiting.
type gcDeferral struct {
	WindowEnd time.Time      `json:"window_end"`
	Reason    string         `json:"reason"`
	Databases []gcDeferredDB `json:"databases"`
}

// gcDeferredDB is a database a deferred cycle did not reach.
type gcDeferredDB struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// maintenanceGCStateMu serializes the state file's read-modify-write.
var maintenanceGCStateMu sync.Mutex

func maintenanceGCStatePath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", maintenanceGCStateFileName)
}

// errMaintenanceGCStateAbsent reports a town whose daemon has never written
// maintenance state.
var errMaintenanceGCStateAbsent = errors.New("no maintenance state file")

// errMaintenanceGCStateUnparseable reports a state file that was read but is not a
// valid maintenance state: bytes that are not JSON, or JSON holding nothing the
// daemon writes. It is the one read error a write replaces the file for: its
// contents are known to be unusable, where a file that could not be read may still
// hold the squash records and archive cursors (gt-tv0919).
var errMaintenanceGCStateUnparseable = errors.New("unparseable")

// loadMaintenanceGCState reads the baselines. A missing file is empty state; a
// corrupt one is an error the caller logs before treating it as empty (gc is
// non-destructive, so "no baseline" is a safe reading). A file whose bytes do
// not parse, or is not a valid state, wraps errMaintenanceGCStateUnparseable.
func loadMaintenanceGCState(townRoot string) (maintenanceGCState, error) {
	st, err := readMaintenanceGCState(townRoot)
	if errors.Is(err, errMaintenanceGCStateAbsent) {
		return st, nil
	}
	return st, err
}

// ReadMaintenanceGC returns the newest LastGC across databases and the total
// ReclaimedBytes from the daemon's maintenance state file; a missing file
// returns fs.ErrNotExist and a file that exists but cannot be read its error.
func ReadMaintenanceGC(townRoot string) (lastGC time.Time, reclaimedBytes int64, err error) {
	st, err := readMaintenanceGCState(townRoot)
	switch {
	case errors.Is(err, errMaintenanceGCStateAbsent):
		return time.Time{}, 0, fs.ErrNotExist
	case err != nil:
		return time.Time{}, 0, err
	}
	for _, at := range st.LastGC {
		if at.After(lastGC) {
			lastGC = at
		}
	}
	for _, n := range st.ReclaimedBytes {
		reclaimedBytes += n
	}
	return lastGC, reclaimedBytes, nil
}

// squashRecordFloor is the earliest last_run a squash record can hold: the year
// 2000 is long before the squash feature existed, so any earlier time is an
// absent or zero value, in whatever offset it was written.
var squashRecordFloor = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

// readMaintenanceGCState reads the state file. A missing file reports
// errMaintenanceGCStateAbsent, so a caller can tell no state from an unreadable
// one; a file that exists but cannot be read is its error, never empty state,
// and a file that was read but is not a valid state wraps
// errMaintenanceGCStateUnparseable.
//
// The path is lstat'ed first: a symlink is refused, because the read would
// follow it while the write renames over it, replacing the link, and a file past
// maintenanceGCStateMaxBytes is refused with the bound in the error before it is
// read whole. Both are plain errors, not errMaintenanceGCStateUnparseable: a
// write replaces the path for that sentinel, which must not happen to a link or
// to a file too large to be the daemon's (gt-3niiii).
//
// The bytes are then read through one opened file (readMaintenanceGCStateFile),
// whose Stat refuses a non-regular file and judges the size on the same
// descriptor the read uses, not by name (gt-rqv6o1).
func readMaintenanceGCState(townRoot string) (maintenanceGCState, error) {
	st := maintenanceGCState{
		PostGCBytes:             map[string]int64{},
		PostGCOldGenBytes:       map[string]int64{},
		ReclaimedBytes:          map[string]int64{},
		LastGC:                  map[string]time.Time{},
		StaleGCAlerts:           map[string]bool{},
		ArchiveWatermarks:       map[string]ArchiveWatermark{},
		ArchiveEventsWatermarks: map[string]EventsArchiveWatermark{},
		Squash:                  map[string]squashRunRecord{},
	}
	path := maintenanceGCStatePath(townRoot)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, errMaintenanceGCStateAbsent
		}
		return st, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return st, fmt.Errorf("%s is a symbolic link; the state file must be a regular file", maintenanceGCStateFileName)
	}
	if fi.Size() > maintenanceGCStateMaxBytes {
		return st, fmt.Errorf("%s is %d bytes, past the %d-byte bound on the state file", maintenanceGCStateFileName, fi.Size(), maintenanceGCStateMaxBytes)
	}
	data, err := readMaintenanceGCStateFile(path)
	if err != nil {
		return st, err
	}
	var parsed maintenanceGCState
	if err := json.Unmarshal(data, &parsed); err != nil {
		return st, fmt.Errorf("parse %s: %w: %v", maintenanceGCStateFileName, errMaintenanceGCStateUnparseable, err)
	}
	// A file that parses but holds nothing the daemon writes ({} or null) is as
	// unreadable as one that does not parse: the daemon always writes last_gc as
	// an object (squash is omitted until a run is recorded), and a size is never
	// below zero (gt-u43s2r).
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || len(keys["last_gc"]) == 0 || string(keys["last_gc"]) == "null" {
		return st, fmt.Errorf("parse %s: %w: not the state object the daemon writes (last_gc is missing)", maintenanceGCStateFileName, errMaintenanceGCStateUnparseable)
	}
	for _, sizes := range []map[string]int64{parsed.PostGCBytes, parsed.PostGCOldGenBytes} {
		for db, n := range sizes {
			if n < 0 {
				return st, fmt.Errorf("parse %s: %w: the size recorded for %s is below zero", maintenanceGCStateFileName, errMaintenanceGCStateUnparseable, db)
			}
		}
	}
	// A squash record the daemon wrote always holds the run's start, long after
	// squashRecordFloor. A last_run before it reads to doltsquash.Decide as no run
	// recorded or as an age far beyond the gate, and opens the 24-hour gate: the
	// hole the checks above close for the file as a whole. The zero time written
	// with a UTC offset is a different instant from time.Time{}, so IsZero alone is
	// not enough (gt-53x4vs).
	for db, rec := range parsed.Squash {
		if rec.LastRun.Before(squashRecordFloor) {
			return st, fmt.Errorf("parse %s: %w: the squash record of %s has no plausible last run", maintenanceGCStateFileName, errMaintenanceGCStateUnparseable, db)
		}
	}
	for k, v := range parsed.PostGCBytes {
		st.PostGCBytes[k] = v
	}
	for k, v := range parsed.PostGCOldGenBytes {
		st.PostGCOldGenBytes[k] = v
	}
	for k, v := range parsed.ReclaimedBytes {
		st.ReclaimedBytes[k] = v
	}
	for k, v := range parsed.LastGC {
		st.LastGC[k] = v
	}
	st.PendingDeferral = parsed.PendingDeferral
	st.ConsecutiveDeferredWindows = parsed.ConsecutiveDeferredWindows
	st.LastDeferralReason = parsed.LastDeferralReason
	st.DeferralReasons = parsed.DeferralReasons
	for k, v := range parsed.StaleGCAlerts {
		st.StaleGCAlerts[k] = v
	}
	for k, v := range parsed.ArchiveWatermarks {
		st.ArchiveWatermarks[k] = v
	}
	for k, v := range parsed.ArchiveEventsWatermarks {
		st.ArchiveEventsWatermarks[k] = v
	}
	for k, v := range parsed.Squash {
		st.Squash[k] = v
	}
	st.LastRequestAnswer = parsed.LastRequestAnswer
	st.LastUpdateAlertRunID = parsed.LastUpdateAlertRunID
	st.StateResetAt, st.StateResetCopy = parsed.StateResetAt, parsed.StateResetCopy
	return st, nil
}

// readMaintenanceGCStateFile reads the file at path through one opened
// descriptor. O_NOFOLLOW refuses a symlink swapped in after the caller's lstat
// and O_NONBLOCK stops a FIFO swapped in there from holding the open under
// maintenanceGCStateMu; Stat runs on that descriptor, so the file judged is the
// file read. A failed open or Stat is returned as is, and neither refusal wraps
// errMaintenanceGCStateUnparseable, so a write replaces neither file (gt-rqv6o1).
func readMaintenanceGCStateFile(path string) ([]byte, error) {
	var data []byte
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer f.Close()
		fi, statErr := f.Stat()
		switch {
		case statErr != nil:
			err = statErr
		case !fi.Mode().IsRegular():
			err = nonRegularStateFile(path, fi.Mode())
		case fi.Size() > maintenanceGCStateMaxBytes:
			err = fmt.Errorf("%s is %d bytes, past the %d-byte bound on the state file", maintenanceGCStateFileName, fi.Size(), maintenanceGCStateMaxBytes)
		default:
			data, err = io.ReadAll(f)
		}
	}
	return data, err
}

// nonRegularStateFile reports a state path that is not a regular file, naming
// the path and the type: a symbolic link, a FIFO, a directory, or otherwise not
// a regular file, refused before anything is read from it.
func nonRegularStateFile(path string, mode fs.FileMode) error {
	kind := "not a regular file"
	switch {
	case mode&os.ModeSymlink != 0:
		kind = "a symbolic link"
	case mode&os.ModeNamedPipe != 0:
		kind = "a FIFO"
	case mode.IsDir():
		kind = "a directory"
	}
	return fmt.Errorf("%s is %s; the state file must be a regular file", path, kind)
}

// updateMaintenanceGCState applies fn to the state under the write lock and
// writes it back atomically. A file that was read and does not parse is
// replaced rather than failing forever; a file that could not be read is not
// replaced, and its error is returned with nothing written, because it may
// still hold records a later read will find (gt-tv0919). fn's view is the state
// fn writes; the returned copy is what landed. now is the stamp a replacement
// records: the caller's clock reading, so a test can drive it.
func updateMaintenanceGCState(townRoot string, now time.Time, fn func(*maintenanceGCState)) (maintenanceGCState, error) {
	maintenanceGCStateMu.Lock()
	defer maintenanceGCStateMu.Unlock()

	path := maintenanceGCStatePath(townRoot)
	st, err := loadMaintenanceGCState(townRoot)
	switch {
	case errors.Is(err, errMaintenanceGCStateUnparseable):
		// An unparseable file is still replaced, so no writer wedges on it, but
		// its bytes are kept once and the replacement is stamped: the squash
		// records it held are gone (gt-yvh1vv).
		copyPath, copyErr := keepStateCopy(path)
		if copyErr != nil && !errors.Is(copyErr, errStateCopyStands) {
			copyPath = "not kept: " + copyErr.Error()
		}
		st.StateResetAt, st.StateResetCopy = now.UTC(), copyPath
	case err != nil:
		return st, fmt.Errorf("update maintenance state: %w", err)
	}
	fn(&st)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return st, err
	}
	return st, atomicfile.WriteJSON(path, st)
}

// recordMaintenanceGCRun records one database's gc: when it ran, its sizes
// after, and what it reclaimed, keeping the other entries. A corrupt file is
// replaced rather than failing forever.
func recordMaintenanceGCRun(townRoot, db string, before, after gcMeasure, at time.Time) error {
	_, err := updateMaintenanceGCState(townRoot, at, func(st *maintenanceGCState) {
		st.PostGCBytes[db] = after.total
		st.PostGCOldGenBytes[db] = after.oldGen
		st.ReclaimedBytes[db] = before.total - after.total
		st.LastGC[db] = at
	})
	return err
}

// recordMaintenanceGCRunTime records that db's gc ran at at and nothing else.
// It is the record for a host that cannot measure the server's data dir (the
// pod): there is no before or after size, and writing zeros into the size and
// old-gen baselines would turn "unknown" into "0" for the next host that can
// read the directory, whose growth trigger would then fire on any old gen at
// all (gt-lc16x3).
func recordMaintenanceGCRunTime(townRoot, db string, at time.Time) error {
	_, err := updateMaintenanceGCState(townRoot, at, func(st *maintenanceGCState) {
		st.LastGC[db] = at
	})
	return err
}

// --- probes (seams) --------------------------------------------------------------

// maintenanceMeasure measures <dataDir>/<db> on disk: its total size and the
// old generation under .dolt/noms/oldgen that only gc --full writes. A
// database with no oldgen directory has an old-gen size of 0. The total is the
// store's size, with Dolt's journal files left out (see dirSize). It only
// stats; it never opens a file inside .dolt.
func maintenanceMeasure(dataDir, db string) (gcMeasure, error) {
	if err := validMaintenanceDBName(db); err != nil {
		return gcMeasure{}, err
	}
	root := filepath.Join(dataDir, db)
	total, err := dirSize(root)
	if err != nil {
		return gcMeasure{}, err
	}
	oldGen, err := dirSize(filepath.Join(root, ".dolt", "noms", "oldgen"))
	if errors.Is(err, fs.ErrNotExist) {
		oldGen, err = 0, nil
	}
	if err != nil {
		return gcMeasure{}, err
	}
	return gcMeasure{total: total, oldGen: oldGen}, nil
}

// Dolt's journal files, under <dataDir>/<db>/.dolt/noms. JournalFileID is the
// append-only journal itself — Dolt's chunks.JournalFileID, a fixed-capacity
// memory-mapped file whose base name is 32 v's — and the index beside it.
// Both are excluded from the size measure; see dirSize.
const (
	doltJournalFileName      = "vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv"
	doltJournalIndexFileName = "journal.idx"
)

// isDoltJournalFile reports whether a directory entry's name is one of Dolt's
// journal files.
func isDoltJournalFile(name string) bool {
	return name == doltJournalFileName || name == doltJournalIndexFileName
}

// dirSize sums the regular files under root, which must exist, skipping Dolt's
// journal files (doltJournalFileName and its index). It is the size gc and the
// compactor dog both reason about, so the number in a gc log line and the
// number an alarm fires on are the same number.
//
// The journal is the one thing the walk must not count: it is the append-only
// buffer of writes already in the table files, a gc replaces it wholesale, and
// it is a fixed-capacity mapping, so its size measures how long it has been
// since the last truncation rather than what a database holds. Counting it
// read hq at 1,708.9 MiB against 235 MB on disk, and made each before/after
// pair a measure of the journal rather than of the gc (gt-7yejc).
func dirSize(root string) (int64, error) {
	if _, err := os.Stat(root); err != nil {
		return 0, err
	}
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			// A file removed mid-walk (a live table-file swap) is not an error.
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if isDoltJournalFile(entry.Name()) {
			// A journal file has no children; skipping the entry is enough.
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// validMaintenanceDBName refuses a database name that is empty, hidden, or
// not a single path element — it is both a directory under the data dir and a
// DSN path component, and must be neither a traversal nor a DSN injection.
func validMaintenanceDBName(db string) error {
	if db == "" || db != filepath.Base(db) || strings.HasPrefix(db, ".") ||
		strings.ContainsAny(db, "?/\\`'\" \t\n") {
		return fmt.Errorf("invalid database name %q", db)
	}
	return nil
}

// maintenanceSlotHolders lists the roles holding a container-gate slot or an
// in-flight marker. Locks-only: no docker ps.
func maintenanceSlotHolders(townRoot string) ([]string, error) {
	cg := config.LoadOperationalConfig(townRoot).GetContainerGateConfig()
	rep, err := slot.StatusPoolLocksOnly(townRoot, slot.PoolFromConfig(cg))
	if err != nil {
		return nil, err
	}
	var holders []string
	for _, s := range rep.Slots {
		if !s.Held {
			continue
		}
		role := "unknown holder"
		if s.Owner != nil && s.Owner.Role != "" {
			role = s.Owner.Role
		}
		holders = append(holders, role)
	}
	return holders, nil
}

// --- the gc's guard ----------------------------------------------------------------

// maintenanceQuiet reports whether gc may run now, with the reason when not.
// A --full gc is the one step that has correlated with a Dolt panic (design
// doc, Problem), so it waits for what a restart would also wait for, and for
// nothing else:
//   - no hard daemon work in flight — the hard-hold test in gcQuietWorkHold: a
//     landing pass owns the merged-tree gate of the bead it is landing, a
//     scheduled slings cycle is a dispatcher a cut can leave half-done, and the
//     install lock means the binary is mid-replacement,
//   - no container-gate slot or in-flight marker held by anyone (refinery gate,
//     batch gate, polecat verification suite, review).
//
// The town does not have to be idle (gt-mdejo): soft work — plugin runs, dog
// cycles, the daemon's own ticks and scans — reruns from the next tick, and a
// working polecat is a reader of a gc that takes seconds (51 bd reads and 21
// writes through a --full gc, slowest about a second, none failed). Demanding
// an idle town cost this database 17 days without a gc.
// maintenanceGCDemand records what ran beside each cycle.
//
// A probe that cannot answer counts as busy.
func (d *Daemon) maintenanceQuiet() (bool, string) {
	if hold := d.gcQuietWorkHold(); hold != nil {
		return false, "daemon has work in flight (" + hold.name + ")"
	}
	holders, err := d.maintenance().slotHolders(d.config.TownRoot)
	if err != nil {
		return false, fmt.Sprintf("cannot read slot status: %v", err)
	}
	if len(holders) > 0 {
		return false, "slot held by " + strings.Join(holders, ", ")
	}
	return true, ""
}

// maintenanceGCWaitIdle waits for the landing passes in flight to end, and
// reports false when maintenanceGCHoldBound elapsed first. The caller holds the
// gc's landing hold, so a zero count means every pass has ended.
func (d *Daemon) maintenanceGCWaitIdle(idle <-chan struct{}) bool {
	if d.landingPasses.Load() == 0 {
		return true
	}
	expired, stop := d.maintenance().holdTimer(maintenanceGCHoldBound)
	defer stop()
	select {
	case <-idle:
		return true
	case <-expired:
		return false
	}
}

// maintenanceGCDemand describes the town the gc ran beside: how many polecats
// had a fresh "working" heartbeat and which soft daemon work was in flight.
// Both used to defer the gc and no longer do (gt-mdejo), so this line is the
// only trace they leave — it reports, and gates nothing.
func (d *Daemon) maintenanceGCDemand() string {
	var what []string
	working, err := d.maintenance().workingPolecats(d)
	switch {
	case err != nil:
		what = append(what, fmt.Sprintf("cannot count working polecats: %v", err))
	case len(working) == 0:
		what = append(what, "no polecats working")
	default:
		what = append(what, fmt.Sprintf("%d polecats working: %s", len(working), strings.Join(working, ", ")))
	}
	var soft []string
	for _, hold := range d.daemonWorkHolds() {
		if !hold.hard {
			soft = append(soft, hold.name)
		}
	}
	if len(soft) == 0 {
		return strings.Join(what, "; ") + "; no soft daemon work in flight"
	}
	return strings.Join(what, "; ") + "; soft work in flight: " + strings.Join(soft, ", ")
}

// workingPolecats lists "<rig>/<polecat>" for every polecat worktree whose
// session heartbeat says working and is fresher than
// maintenancePolecatFreshness. File reads only — no tmux, no bd.
//
// A working polecat does not defer a gc (gt-mdejo): its caller is
// maintenanceGCDemand, which puts the count in the log line and gates nothing.
//
// A rig with no polecats directory has no polecats. Any other listing error
// is returned so the log line can say the count is unknown.
func (d *Daemon) workingPolecats() ([]string, error) {
	var out []string
	now := time.Now()
	for _, rigName := range d.getKnownRigs() {
		polecats, err := listPolecatWorktrees(filepath.Join(d.config.TownRoot, rigName, "polecats"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("rig %s: %w", rigName, err)
		}
		for _, name := range polecats {
			hb := polecat.ReadSessionHeartbeat(d.config.TownRoot,
				session.PolecatSessionName(d.prefixRegistry().PrefixForRig(rigName), name))
			if hb == nil || hb.EffectiveState() != polecat.HeartbeatWorking {
				continue
			}
			if now.Sub(hb.Timestamp) > maintenancePolecatFreshness {
				continue
			}
			out = append(out, rigName+"/"+name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// --- the gc call -------------------------------------------------------------------

// doltGCArchiveLevelArg is the argument every gc call passes, so the gc writes
// no archive files. Measured under gt-k3u2e on restored backups: the gc with
// archive compression on peaks at 22.6 GiB, and with this argument at 7.1 GiB
// in the same time, for an old generation about 30% larger. A manual call
// writes archive files unless it passes this, whatever the server config says.
const doltGCArchiveLevelArg = "--archive-level=0"

// doltGCFullSQL is the statement doltGCFull runs.
const doltGCFullSQL = "CALL dolt_gc('--full', '" + doltGCArchiveLevelArg + "')"

// doltGCFull runs doltGCFullSQL on db through the running server. The
// connection's read timeout matches the gc bound; compactorOpenDB's 30s would
// cut a slow gc off mid-flight.
func (d *Daemon) doltGCFull(ctx context.Context, db string) error {
	if err := validMaintenanceDBName(db); err != nil {
		return err
	}
	conn, err := d.maintenance().gcOpenDB(d.maintenanceDSN(db, maintenanceGCTimeout))
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	// ExecContext: the procedure reports failure as a SQL error, and its
	// status row carries nothing more. TestIntegrationDoltGCFullAgainstRealServer
	// runs this on a server.
	if _, err := conn.ExecContext(ctx, doltGCFullSQL); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("dolt_gc --full: timeout: %w", err)
		}
		return fmt.Errorf("dolt_gc --full: %w", err)
	}
	return nil
}

// maintenanceDSN is the DSN for one maintenance call on db, whose read timeout
// matches the call's own bound.
func (d *Daemon) maintenanceDSN(db string, readTimeout time.Duration) string {
	return fmt.Sprintf("%s@tcp(%s)/%s?timeout=5s&readTimeout=%s&writeTimeout=30s",
		d.doltUserInfo(), net.JoinHostPort(d.doltServerHost(), strconv.Itoa(d.doltServerPort())), db, readTimeout)
}

// --- the cycle ------------------------------------------------------------------------

type maintenanceGCOutcome int

const (
	// gcOutcomeCompleted: every eligible database was gc'd (or none was eligible).
	gcOutcomeCompleted maintenanceGCOutcome = iota
	// gcOutcomeDeferred: the town was busy before some database; retry on a
	// later tick. Databases already gc'd have fresh baselines and drop out.
	gcOutcomeDeferred
	// gcOutcomeFailed: a gc failed; the run stopped and escalated once.
	gcOutcomeFailed
	// gcOutcomeInterrupted: the daemon began shutting down mid-gc, which
	// cancels the gc's context. Not a gc failure and not a finished cycle: the
	// database stays due and the next daemon's catch-up collects it.
	gcOutcomeInterrupted
)

func (o maintenanceGCOutcome) String() string {
	switch o {
	case gcOutcomeCompleted:
		return "completed"
	case gcOutcomeDeferred:
		return "deferred"
	case gcOutcomeFailed:
		return "failed"
	case gcOutcomeInterrupted:
		return "interrupted"
	}
	return "unknown"
}

type gcCandidate struct {
	name   string
	before gcMeasure
}

// maintenanceGCResult is a cycle's outcome plus, for a deferral, why and what
// is still waiting.
type maintenanceGCResult struct {
	outcome maintenanceGCOutcome
	reason  string
	pending []gcCandidate
	// backedUp is the databases a Completed backup holds: tonight's manifest
	// list when the night was already on disk, else the databases copied. The
	// window's gc runs over this set alone (gcWindowBackedUp).
	backedUp []string
}

// lockWithin takes doltMaintMu's write side for one database's gc, polling
// maintenanceGCLockPoll apart until the daemon's Dolt tasks release the read
// side or maintenanceGCLockWait passes; true means the caller must unlock. A
// task that shares the tick's schedule no longer costs the tick its only
// attempt (gt-u15nxv), and the seams let a test run the wait on a fake clock.
func (d *Daemon) lockWithin(now func() time.Time, sleep func(time.Duration)) bool {
	deadline := now().Add(maintenanceGCLockWait)
	for polls := 0; polls <= maintenanceGCLockPolls; polls++ {
		if d.doltMaintMu.TryLock() {
			return true
		}
		if !now().Before(deadline) {
			return false
		}
		sleep(maintenanceGCLockPoll)
	}
	return false
}

// maintenanceGCCycle measures every database, gc's the due ones largest
// first, and re-checks the quiet-window guard and the pause marker before
// each.
//
// localDataDir says the Dolt server's data dir is on this host, so a
// database's size and old-gen can be measured here. When it is false — the
// pod, whose server is gt-dolt on the Mac — nothing is measured: no size for
// the largest-first order, and "due" is the weekly rule alone
// (shouldGCDatabaseWithoutOldGenSize).
func (d *Daemon) maintenanceGCCycle(databases []string, dataDir string, localDataDir bool) maintenanceGCResult {
	st, err := loadMaintenanceGCState(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: %v — treating every database as never gc'd", err)
	}

	maint := d.maintenance()
	now := maint.now()
	var eligible []gcCandidate
	for _, db := range databases {
		var m gcMeasure
		var ok bool
		var reason string
		if localDataDir {
			m, err = d.maintenance().measure(dataDir, db)
			if err != nil {
				d.logger.Printf("scheduled_maintenance: %s: cannot measure size: %v — skipping", db, err)
				continue
			}
			ok, reason = shouldGCDatabase(now, st.LastGC[db], m.oldGen, st.PostGCOldGenBytes[db])
		} else {
			ok, reason = shouldGCDatabaseWithoutOldGenSize(now, st.LastGC[db])
		}
		size := formatBytes(m.total)
		if !localDataDir {
			size = "size not readable from this host"
		}
		if !ok {
			d.logger.Printf("scheduled_maintenance: %s: %s, %s — no gc", db, size, reason)
			continue
		}
		d.logger.Printf("scheduled_maintenance: %s: %s, %s — gc due", db, size, reason)
		eligible = append(eligible, gcCandidate{name: db, before: m})
	}
	if len(eligible) == 0 {
		d.logger.Printf("scheduled_maintenance: no database needs gc")
		return maintenanceGCResult{outcome: gcOutcomeCompleted}
	}
	// Largest first: the run stops when the town gets busy or a gc fails, so
	// the database that costs the most and reclaims the most takes the first
	// quiet slot instead of being the one cut off (gt-ykyy6). Ties go by
	// name, so the order never depends on discovery order — and with no size
	// readable (the pod) every candidate ties, leaving name order.
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].before.total != eligible[j].before.total {
			return eligible[i].before.total > eligible[j].before.total
		}
		return eligible[i].name < eligible[j].name
	})

	// The gc takes its own landing hold, and it takes it BEFORE the quiet guard
	// below: the guard counts a landing pass in flight as a hard hold, so the
	// gc has to drain the passes (a held pass stops claiming beads, see
	// landingPassDraining) and wait for them before the guard can say it is
	// quiet. The hold is taken once the cycle has a database due (a cycle with
	// nothing due returned above) and released on every exit. While it is held
	// no new landing pass starts, and it covers the wait for the passes in
	// flight (bounded by maintenanceGCHoldBound), the Dolt lock wait
	// (maintenanceGCLockWait), the quiet guard and the pause check, and then
	// each database's gc run itself (maintenanceGCTimeout). The idle wait comes
	// before the Dolt lock so a long wait never holds that lock.
	idle := d.landingHolds.hold(landingHoldMaintenanceGC)
	defer d.landingHolds.release(landingHoldMaintenanceGC)

	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}

	defer_ := func(i int, why string) maintenanceGCResult {
		var rest []string
		for _, r := range eligible[i:] {
			rest = append(rest, r.name)
		}
		d.logger.Printf("scheduled_maintenance: gc held: %s — deferring gc of %s to a later tick",
			why, strings.Join(rest, ", "))
		return maintenanceGCResult{outcome: gcOutcomeDeferred, reason: why, pending: eligible[i:]}
	}

	for i, c := range eligible {
		// Bounded: a pass that outlasts maintenanceGCHoldBound gives the gc up
		// for this tick instead of parking the landing queue behind it. The
		// wait comes before the Dolt lock so a long wait never holds it.
		if !maint.waitIdle(d, idle) {
			return defer_(i, "landing pass did not end within "+maintenanceGCHoldBound.String())
		}
		// Exclusive against the daemon's own Dolt tasks (backups, wisp
		// reaper, JSONL export, compactor), which hold the read side.
		if !d.lockWithin(maint.now, maint.sleep) {
			return defer_(i, "daemon Dolt task in flight")
		}
		// The guards are read under the lock: the wait above can last a
		// minute, and a landing pass or an operator's pause may start in it.
		if quiet, why := maint.quiet(d); !quiet {
			d.doltMaintMu.Unlock()
			return defer_(i, why)
		}
		// Someone else's deliberate outage (the backup, an operator) is not
		// ours to overwrite or end.
		if m := maint.pauseCurrent(d.config.TownRoot, maint.now()); m != nil {
			d.doltMaintMu.Unlock()
			return defer_(i, m.Message())
		}

		err := d.maintenanceGCOne(parent, dataDir, localDataDir, c)
		d.doltMaintMu.Unlock()
		// Only a canceled call is the shutdown's doing. Any other error that
		// lands while the daemon is leaving (a Dolt failure, a timeout) is a
		// gc failure and escalates.
		if err != nil && d.shuttingDown() && errors.Is(err, context.Canceled) {
			d.logger.Printf("scheduled_maintenance: gc of %s interrupted by daemon shutdown: %v — not a gc failure", c.name, err)
			return maintenanceGCResult{outcome: gcOutcomeInterrupted, reason: err.Error()}
		}
		if err != nil {
			d.maintenance().escalate(d, "scheduled_maintenance", fmt.Sprintf(
				"scheduled_maintenance: CALL dolt_gc('--full') on %s (size before %s): %v\n"+
					"The gc run stopped; remaining databases were not touched. History is intact "+
					"(gc never flattens). Collect gt dolt status before any Dolt restart.",
				c.name, formatBytes(c.before.total), err))
			return maintenanceGCResult{outcome: gcOutcomeFailed, reason: err.Error()}
		}
	}
	return maintenanceGCResult{outcome: gcOutcomeCompleted}
}

// maintenanceGCOne pauses Dolt, runs one database's gc, unpauses, and records
// the run. The pause marker is written before the gc call and removed after
// it whatever the outcome; one the daemon cannot remove lapses at its until.
//
// localDataDir false (the pod) means no before or after size can be read; the
// run is recorded by its time alone (recordMaintenanceGCRunTime).
func (d *Daemon) maintenanceGCOne(parent context.Context, dataDir string, localDataDir bool, c gcCandidate) error {
	s := d.maintenance()
	start := s.now()
	marker := doltpause.Marker{
		Actor:  maintenancePauseActor,
		Reason: fmt.Sprintf("dolt_gc --full on %s", c.name),
		Since:  start,
		Until:  start.Add(maintenanceGCTimeout + maintenancePauseSlack),
	}
	if err := s.pauseWrite(d.config.TownRoot, marker); err != nil {
		d.logger.Printf("scheduled_maintenance: gc %s: cannot write pause marker: %v — not running gc", c.name, err)
		return fmt.Errorf("cannot write pause marker, gc not run: %w", err)
	}
	defer func() {
		if _, err := s.pauseRemove(d.config.TownRoot); err != nil {
			d.logger.Printf("scheduled_maintenance: WARNING: cannot remove pause marker: %v — it lapses at %s",
				err, marker.Until.Format(time.RFC3339))
		}
	}()

	if localDataDir {
		d.logger.Printf("scheduled_maintenance: gc %s: %s; CALL dolt_gc('--full') (before %s, old-gen %s)",
			c.name, d.maintenanceGCDemand(), formatBytes(c.before.total), formatBytes(c.before.oldGen))
	} else {
		d.logger.Printf("scheduled_maintenance: gc %s: %s; CALL dolt_gc('--full') (size not readable: the server's data dir is not on this host)",
			c.name, d.maintenanceGCDemand())
	}
	d.maintenanceGCOverdueEscalated.Store(false)
	d.maintenanceGCCallStartedAt.Store(time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(parent, maintenanceGCTimeout)
	err := s.gcExec(ctx, d, c.name)
	cancel()
	d.maintenanceGCCallStartedAt.Store(0)
	elapsed := s.now().Sub(start).Round(time.Millisecond)
	if err != nil {
		d.logger.Printf("scheduled_maintenance: gc %s FAILED after %v: %v — stopping this run", c.name, elapsed, err)
		return fmt.Errorf("failed after %v: %w", elapsed, err)
	}

	if !localDataDir {
		d.logger.Printf("scheduled_maintenance: gc %s: done in %v (no size to re-measure: the server's data dir is not on this host)", c.name, elapsed)
		if err := recordMaintenanceGCRunTime(d.config.TownRoot, c.name, s.now()); err != nil {
			d.logger.Printf("scheduled_maintenance: WARNING: cannot record gc of %s: %v", c.name, err)
		}
		return nil
	}

	after, err := s.measure(dataDir, c.name)
	if err != nil {
		// Recording no run means the next window treats this database as
		// never gc'd and gc's it again.
		d.logger.Printf("scheduled_maintenance: gc %s: done in %v, but cannot re-measure: %v — no run recorded",
			c.name, elapsed, err)
		return nil
	}
	d.logger.Printf("scheduled_maintenance: gc %s: %s -> %s (old-gen %s -> %s) in %v", c.name,
		formatBytes(c.before.total), formatBytes(after.total), formatBytes(c.before.oldGen), formatBytes(after.oldGen), elapsed)
	if err := recordMaintenanceGCRun(d.config.TownRoot, c.name, c.before, after, s.now()); err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: cannot record gc of %s: %v", c.name, err)
	}
	return nil
}

// maintenanceDataDir is the Dolt data directory the server serves: the
// managed server's configured data dir, else <town>/.dolt-data.
func (d *Daemon) maintenanceDataDir() string {
	if d.doltServer != nil && d.doltServer.IsEnabled() && d.doltServer.config.DataDir != "" {
		return d.doltServer.config.DataDir
	}
	return filepath.Join(d.config.TownRoot, ".dolt-data")
}

// startMaintenanceGC dispatches a gc cycle unless one is already running. While
// the cycle holds the flag it names itself in maintenanceFlagHolder, so a tick
// it refuses can say who holds it. The cycle's completion time is handed back
// through maintenanceGCFinishedAt and folded into lastMaintenanceRun on the
// loop goroutine; a deferred cycle leaves it untouched so the next 5-minute
// tick retries.
//
// windowEnd is when the current maintenance window closes; a deferral is
// recorded against it and counted toward the skipped-window streak once it
// has passed. A zero windowEnd means no window is configured (a requested
// cycle at any hour): the cycle runs, but no deferral is recorded, because
// there is no window for the streak to count it against.
//
// request is the update job's request this cycle answers, or nil for a
// scheduled one. It is answered only once the cycle will not be retried: a
// deferred or interrupted cycle leaves the request for the next tick
// (maintenance_request.go). The run id is published while the cycle runs so a
// tick that finds it in flight can tell a request it is serving from a newer
// one (answerBusyRequest).
//
// localDataDir is the tick's external-server answer inverted: false means the
// server's data dir is not on this host (the pod), so the cycle decides "due"
// by the week alone.
func (d *Daemon) startMaintenanceGC(databases []string, windowEnd time.Time, request *update.RequestFile, localDataDir bool) {
	if !d.maintenanceGCRunning.CompareAndSwap(false, true) {
		if holder, _ := d.maintenanceFlagHolder.Load().(string); holder != "" {
			d.logger.Printf("scheduled_maintenance: the maintenance flag is held by %s — skipping this tick", holder)
			return
		}
		// An unnamed take (the catch-up backup, the catch-up gc, the archive
		// request, the standby path, the archive pass) never stores a name, so
		// its hold reads as another maintenance task.
		d.logger.Printf("scheduled_maintenance: the maintenance flag is held by another maintenance task — skipping this tick")
		return
	}
	d.maintenanceFlagHolder.Store(maintenanceGCHolder)
	d.dispatchMaintenanceGC(databases, windowEnd, request, localDataDir)
}

// dispatchMaintenanceGC runs the cycle startMaintenanceGC dispatches: everything
// that method does after its compare-and-swap. The caller MUST already hold
// maintenanceGCRunning; this method does not take it, so a caller that does not
// hold it would run its cycle beside another holder's. The dispatched func
// clears the flag when the cycle ends.
func (d *Daemon) dispatchMaintenanceGC(databases []string, windowEnd time.Time, request *update.RequestFile, localDataDir bool) {
	d.maintenanceGCRequestRunID.Store("")
	if request != nil {
		d.maintenanceGCRequestRunID.Store(request.RunID)
	}
	dataDir := d.maintenanceDataDir()
	if localDataDir {
		d.logger.Printf("scheduled_maintenance: gc cycle — weekly, or old-gen >%.0f%% since last gc; data_dir=%s",
			(maintenanceOldGenGrowth-1)*100, dataDir)
	} else {
		// The pod: the server's data dir is the Mac's, so neither the old-gen
		// trigger nor the size has a source here and the week alone decides
		// (gt-lc16x3). No size is read over SQL: the compactor's SQL path
		// reports none either (compactor_dog.go sets sizeUnchecked with no
		// data dir), and a guessed size would be a made-up trigger.
		d.logger.Printf("scheduled_maintenance: gc cycle — weekly only: the server's data dir is not on this host, so no old-gen trigger")
	}

	d.maintenance().dispatch(func() {
		defer func() {
			// Clear the id and the holder before clearing the flag: a tick
			// that starts a new cycle once the flag is clear must not have its
			// id or name erased by this cycle's cleanup.
			d.maintenanceGCRequestRunID.Store("")
			d.maintenanceFlagHolder.CompareAndSwap(maintenanceGCHolder, "")
			d.maintenanceGCRunning.Store(false)
		}()
		// A deferral has no window to be counted against when none is
		// configured: recording one would leave a pending entry the streak
		// counts against a window that never existed.
		recordDeferral := func(reason string, pending []gcCandidate) {
			if windowEnd.IsZero() {
				return
			}
			d.recordGCDeferral(windowEnd, reason, pending)
		}
		// Archive first (scheduled_maintenance_archive.go): dolt_log is copied to
		// the history archive before the gc it has to survive. The archive only
		// reads, so nothing the town is doing defers it (gt-3b4iou); the gc's
		// own quiet guard still holds for the write. The per-database
		// outcomes also tell the park whether the step failed; the cycle's gc
		// decisions need only the unarchived set.
		unarchived, outcomes := d.maintenanceArchive(databases)
		// Backup next (maintenance_backup.go); the gc only runs once the
		// night's backup is on disk, and only over the databases it holds
		// (gcWindowBackedUp).
		res := d.maintenanceBackup(databases)
		// The town-state night is a second, independent copy
		// (scheduled_maintenance.go): it runs whether or not the Dolt backup
		// above succeeded, since that failure leaves the town's configuration
		// with no other off-pod copy (gt-5dgbcy).
		town := d.runTownStateBackupStep(d.maintenance().now())
		// Park the duties whose own step failed before the cycle ends, so a
		// deferred or interrupted gc still reports them (gt-ebtwbh).
		d.reconcilerParkSteps(archiveStepFailure(unarchived, outcomes), town)
		if res.outcome == gcOutcomeCompleted {
			gcDatabases := d.gcDatabasesAfterArchive(databases, unarchived)
			res = d.gcWindowBackedUp(gcDatabases, res.backedUp, dataDir, localDataDir)
		}
		d.logger.Printf("scheduled_maintenance: cycle %s", res.outcome)
		d.reconcilerCycleEnded(res)
		if res.outcome == gcOutcomeDeferred {
			recordDeferral(res.reason, res.pending)
			return
		}
		if res.outcome == gcOutcomeInterrupted {
			return
		}
		d.resetGCDeferralStreak()
		d.maintenanceGCFinishedAt.Store(d.maintenance().now().UnixNano())
		if request != nil {
			// Remember the answer before writing it: a write that fails leaves
			// the request behind, and the next tick re-answers from here rather
			// than running the cycle again.
			d.rememberRequestAnswer(request.RunID, res.outcome, res.reason, d.maintenance().now())
			d.answerRequest(*request, res.outcome, res.reason)
		}
	})
}

// gcWindowBackedUp runs the window's gc over the databases tonight's backup
// holds. maintenanceBackup returns Completed at once for a night already on
// disk and copies nothing, so the tick's list can hold a database created
// after it; gc'ing that one breaks the backup-first rule (gt-gd75is). The
// backup step reports the databases it certified, so the check is over that
// night's list alone: a backup from an earlier night is no coverage tonight,
// and the catch-up's age rule (catchUpBackedUp) must not be applied here. A
// database tonight's backup does not hold is logged and skipped; an empty list
// to gc is a completed night, not a failure.
func (d *Daemon) gcWindowBackedUp(databases, backedUp []string, dataDir string, localDataDir bool) maintenanceGCResult {
	held := make(map[string]bool, len(backedUp))
	for _, db := range backedUp {
		held[db] = true
	}
	var ready, unbacked []string
	for _, db := range databases {
		if held[db] {
			ready = append(ready, db)
			continue
		}
		unbacked = append(unbacked, db)
	}
	if len(unbacked) > 0 {
		d.logger.Printf("scheduled_maintenance: gc skips %d database(s) tonight's backup does not hold: %s",
			len(unbacked), strings.Join(unbacked, ", "))
	}
	if len(ready) == 0 {
		return maintenanceGCResult{outcome: gcOutcomeCompleted}
	}
	return d.maintenanceGCCycle(ready, dataDir, localDataDir)
}

// maintenanceGCUpgradeHold reports whether a maintenance gc cycle is in flight
// and, when it is, how long the gc call in it has held a pending upgrade
// restart (gt-oucgn). The gc call's context is the daemon's (maintenanceGCCycle),
// so a restart inside a call cancels it: an aborted gc records nothing and
// leaves the database due, which is why the restart waits for it at all.
//
// The wait is one dolt_gc call's, which is what maintenanceGCRestartCap bounds:
// it starts at the call's own start (maintenanceGCCallStartedAt), not at the
// cycle's. A cycle that is in flight with no call yet — its backup phase, or
// the stretch between two databases — reports a wait of zero and holds on its
// own timeouts, so a 14-minute backup does not cut the healthy gc after it a
// minute in. Time while a hard hold defers the restart is not counted either:
// the gc is not what the restart waited on then, and the gc runs through it.
// hardHeld says whether this heartbeat is deferred by a hard hold.
//
// Run-loop goroutine only, like the drain state it reads and writes.
func (d *Daemon) maintenanceGCUpgradeHold(now time.Time, hardHeld bool) (time.Duration, bool) {
	if !d.maintenanceGCRunning.Load() {
		d.resetUpgradeGCHold()
		return 0, false
	}
	started := d.maintenanceGCCallStartedAt.Load()
	if started == 0 {
		d.resetUpgradeGCHold()
		return 0, true
	}
	if started != d.upgradeGCCallStart {
		// A call this drain has not seen: it has run since its own start, hold
		// or no hold.
		d.upgradeGCCallStart = started
		d.upgradeGCHoldSince = time.Unix(0, started)
	} else if hardHeld {
		// The interval since the last heartbeat was under a hard hold: the
		// clock starts that much later.
		d.upgradeGCHoldSince = d.upgradeGCHoldSince.Add(now.Sub(d.upgradeGCBeat))
	}
	d.upgradeGCBeat = now
	return max(now.Sub(d.upgradeGCHoldSince), 0), true
}

// resetUpgradeGCHold forgets the gc call the drain was timing.
func (d *Daemon) resetUpgradeGCHold() {
	d.upgradeGCHoldSince = time.Time{}
	d.upgradeGCCallStart = 0
	d.upgradeGCBeat = time.Time{}
}
