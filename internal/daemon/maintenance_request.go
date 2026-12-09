package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/update"
)

// The daemon side of the update job's run-now request (gt-o4sk8.12): the job
// writes maintenance-request in the town's update directory and waits for it
// to disappear, then reads maintenance-result.json. The result is written
// before the request is removed, so the job never sees the request gone
// without an answer.

// errMalformedRequest marks a request file that exists but cannot be answered
// (bad JSON or no run id). The tick removes it rather than retrying it every
// five minutes.
var errMalformedRequest = errors.New("malformed request")

// errInvalidRunID marks a request whose run id is not bounded to
// [A-Za-z0-9._-] and maxRequestRunIDLen characters. The tick answers it failed
// and removes it, but never logs or echoes the value.
var errInvalidRunID = errors.New("invalid run id")

// kindError is one of the sentinels above with a message naming the request
// pair. errors.Is still matches the sentinel it wraps, while the maintenance
// request's text stays exactly what it was before the archive pair existed and
// an archive request's text says "archive".
type kindError struct {
	sentinel error
	message  string
}

func (e *kindError) Error() string { return e.message }
func (e *kindError) Unwrap() error { return e.sentinel }

// maxRequestRunIDLen bounds the untrusted run id so it cannot bloat the result
// file or a log line.
const maxRequestRunIDLen = 64

// requestFiles is the three file operations the protocol needs, so a test can
// prove the result-then-remove order against a recording fake.
type requestFiles interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, mode os.FileMode) error
	Remove(path string) error
}

// osRequestFiles is the town's file system.
type osRequestFiles struct{}

func (osRequestFiles) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (osRequestFiles) WriteFile(path string, data []byte, mode os.FileMode) error {
	return os.WriteFile(path, data, mode)
}

func (osRequestFiles) Remove(path string) error { return os.Remove(path) }

func requestPath(dir string) string { return filepath.Join(dir, update.RequestFileName) }

func resultPath(dir string) string { return filepath.Join(dir, update.ResultFileName) }

// readMaintenanceRequest reads dir's maintenance request.
func readMaintenanceRequest(files requestFiles, dir string) (update.RequestFile, bool, error) {
	return readRequestAt(files, requestPath(dir), "maintenance")
}

// readRequestAt reads the request file at path. ok is false when the file does
// not exist; a file that exists but cannot be read or parsed returns an error,
// which errors.Is(err, errMalformedRequest) separates from a read failure. kind
// names the pair in the error text.
func readRequestAt(files requestFiles, path, kind string) (update.RequestFile, bool, error) {
	data, err := files.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return update.RequestFile{}, false, nil
	case err != nil:
		return update.RequestFile{}, false, fmt.Errorf("read %s request %s: %w", kind, path, err)
	}
	var req update.RequestFile
	if err := json.Unmarshal(data, &req); err != nil {
		return update.RequestFile{}, false, &kindError{errMalformedRequest, fmt.Sprintf("malformed %s request: parse %s: %v", kind, path, err)}
	}
	if req.RunID == "" {
		// The job never writes one, and an empty id could not be matched to the
		// result the job reads back.
		return update.RequestFile{}, false, &kindError{errMalformedRequest, fmt.Sprintf("malformed %s request: %s has no run id", kind, path)}
	}
	if !validRequestRunID(req.RunID) {
		// Never echo the value: the id is untrusted and could forge a log line
		// or bloat the result file.
		return update.RequestFile{}, false, &kindError{errInvalidRunID, fmt.Sprintf("invalid %s run id: %s", kind, path)}
	}
	return req, true, nil
}

// validRequestRunID reports whether runID is bounded to letters, digits, dot,
// dash and underscore, and at most maxRequestRunIDLen characters. An empty id
// is rejected earlier, as malformed.
func validRequestRunID(runID string) bool {
	if len(runID) > maxRequestRunIDLen {
		return false
	}
	for i := 0; i < len(runID); i++ {
		c := runID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// writeMaintenanceResult writes dir's maintenance result file for runID.
func writeMaintenanceResult(files requestFiles, dir, runID string, at time.Time, outcome, detail string) error {
	return writeResultAt(files, resultPath(dir), "maintenance", runID, at, outcome, detail)
}

// writeResultAt writes the result file at path for runID. kind names the pair
// in the error text.
func writeResultAt(files requestFiles, path, kind, runID string, at time.Time, outcome, detail string) error {
	data, err := json.Marshal(update.MaintenanceResult{RunID: runID, Outcome: outcome, At: at, Detail: detail})
	if err != nil {
		return fmt.Errorf("encode %s result: %w", kind, err)
	}
	if err := files.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write %s result %s: %w", kind, path, err)
	}
	return nil
}

// answerMaintenanceRequest writes the maintenance result and only then removes
// the request it served.
func answerMaintenanceRequest(files requestFiles, dir, runID string, at time.Time, outcome, detail string) error {
	return answerRequestAt(files, requestPath(dir), resultPath(dir), "maintenance", runID, at, outcome, detail)
}

// answerRequestAt writes the result at resPath and only then removes the
// request at reqPath it served. A write failure leaves the request in place, so
// the next tick retries instead of the job reading a missing result.
func answerRequestAt(files requestFiles, reqPath, resPath, kind, runID string, at time.Time, outcome, detail string) error {
	if err := writeResultAt(files, resPath, kind, runID, at, outcome, detail); err != nil {
		return err
	}
	return removeAnsweredRequestAt(files, reqPath, kind, runID)
}

// removeAnsweredRequestAt removes the request at path only while it still holds
// runID. A cycle answers the request it started with, and a request written
// meanwhile is another job's: removing it by name would answer that job with
// the wrong result and drop work it is waiting for. A request already gone is
// answered; the job only needs the result, and the file's absence is the
// signal it waited for. A file that no longer parses cannot be the served
// request either, so it is left for the next tick to drop.
func removeAnsweredRequestAt(files requestFiles, path, kind, runID string) error {
	req, ok, err := readRequestAt(files, path, kind)
	switch {
	case errors.Is(err, errMalformedRequest), errors.Is(err, errInvalidRunID):
		return nil
	case err != nil:
		// The file cannot be read, so it cannot be shown to be the one this
		// answer belongs to: leaving it beats deleting another job's request.
		return err
	case !ok, req.RunID != runID:
		return nil
	}
	if err := files.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s request %s: %w", kind, path, err)
	}
	return nil
}

// finishMaintenanceRequest answers a request the next tick will not retry: a
// completed or failed outcome writes its result and removes the request. A
// deferred or interrupted cycle leaves both, so the requested work happens on
// the next tick rather than being reported as finished.
func finishMaintenanceRequest(files requestFiles, dir string, at time.Time, runID string, outcome maintenanceGCOutcome, detail string) error {
	switch outcome {
	case gcOutcomeCompleted:
		return answerMaintenanceRequest(files, dir, runID, at, "completed", detail)
	case gcOutcomeFailed:
		return answerMaintenanceRequest(files, dir, runID, at, "failed", detail)
	}
	return nil
}

// answerRequest applies finishMaintenanceRequest to the town's update
// directory. The tick has no caller to return to, so a failure is logged with
// the run id: the request stays and the job sees its timeout.
func (d *Daemon) answerRequest(req update.RequestFile, outcome maintenanceGCOutcome, detail string) {
	d.maintenanceRequestMu.Lock()
	defer d.maintenanceRequestMu.Unlock()
	if err := finishMaintenanceRequest(osRequestFiles{}, update.Dir(d.config.TownRoot), d.maintenance().now(), req.RunID, outcome, detail); err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: cannot answer request for run %s: %v — the request stays", req.RunID, err)
	}
}

// deferRequest answers a request under a standby with a "deferred" result
// naming the standby, so the waiting job does not sit out its timeout for a
// cycle this tick will not start.
func (d *Daemon) deferRequest(req update.RequestFile, reason string) {
	d.maintenanceRequestMu.Lock()
	defer d.maintenanceRequestMu.Unlock()
	if err := answerMaintenanceRequest(osRequestFiles{}, update.Dir(d.config.TownRoot), req.RunID, d.maintenance().now(), "deferred", reason); err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: cannot answer request for run %s: %v — the request stays", req.RunID, err)
	}
}

// dropMalformedRequest removes dir's maintenance request, which the tick cannot
// answer, and logs why.
func (d *Daemon) dropMalformedRequest(files requestFiles, dir string, cause error) {
	d.dropUnanswerableRequest(files, requestPath(dir), "maintenance", cause)
}

// dropUnanswerableRequest removes the request at path and logs why.
func (d *Daemon) dropUnanswerableRequest(files requestFiles, path, kind string, cause error) {
	if requestFileReplaced(files, path, kind) {
		d.logger.Printf("scheduled_maintenance: %v — not dropped: a valid request replaced it", cause)
		return
	}
	if err := files.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.logger.Printf("scheduled_maintenance: WARNING: %v; cannot remove %s: %v", cause, path, err)
		return
	}
	d.logger.Printf("scheduled_maintenance: WARNING: %v — dropped", cause)
}

// answerInvalidRequest answers dir's maintenance request whose run id is
// untrusted with an id-less failed result, then removes it.
func (d *Daemon) answerInvalidRequest(files requestFiles, dir string, cause error) {
	d.answerInvalidRequestAt(files, requestPath(dir), resultPath(dir), "maintenance", d.maintenance().now(), cause)
}

// answerInvalidRequestAt answers a request whose run id is untrusted with an
// id-less failed result, then removes it. The id itself is never written or
// logged: the job fails its own run-id match, which is the outcome its run
// deserves.
//
// It removes the file directly rather than through answerRequestAt: that
// removal is guarded by the served run id, and this request's id is the
// untrusted one that must not be echoed anywhere, including into the guard.
func (d *Daemon) answerInvalidRequestAt(files requestFiles, reqPath, resPath, kind string, at time.Time, cause error) {
	if err := writeResultAt(files, resPath, kind, "", at, "failed", "the "+kind+" request has an invalid run id"); err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: %v; cannot answer the request: %v — the request stays", cause, err)
		return
	}
	if requestFileReplaced(files, reqPath, kind) {
		d.logger.Printf("scheduled_maintenance: %v — not dropped: a valid request replaced it", cause)
		return
	}
	if err := files.Remove(reqPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.logger.Printf("scheduled_maintenance: WARNING: %v; cannot remove %s: %v", cause, reqPath, err)
		return
	}
	d.logger.Printf("scheduled_maintenance: WARNING: %v — answered failed and dropped", cause)
}

// requestFileReplaced reports whether the request file at path now parses as a
// valid request: the malformed or invalid-id file a tick read has been replaced
// by another job's request since, and removing it by name would drop that job's
// work.
func requestFileReplaced(files requestFiles, path, kind string) bool {
	_, ok, err := readRequestAt(files, path, kind)
	return ok && err == nil
}

// gcRequestAnswer is the outcome of the last request-driven cycle, persisted in
// the maintenance state file.
type gcRequestAnswer struct {
	RunID   string    `json:"run_id"`
	Outcome string    `json:"outcome"` // "completed" or "failed"
	At      time.Time `json:"at"`
	Detail  string    `json:"detail"`
}

// rememberRequestAnswer records a completed or failed request-driven cycle
// before its result is written; a write failure is logged.
func (d *Daemon) rememberRequestAnswer(runID string, outcome maintenanceGCOutcome, detail string, at time.Time) {
	if outcome != gcOutcomeCompleted && outcome != gcOutcomeFailed {
		return
	}
	err := updateMaintenanceGCState(d.config.TownRoot, at, func(st *maintenanceGCState) {
		st.LastRequestAnswer = &gcRequestAnswer{RunID: runID, Outcome: outcome.String(), At: at, Detail: detail}
	})
	if err != nil {
		d.logger.Printf("scheduled_maintenance: WARNING: cannot remember the answer for run %s: %v", runID, err)
	}
}
