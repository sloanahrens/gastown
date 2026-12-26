package tiersweep

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// budgetInterval is the daily budget check's period.
const budgetInterval = 24 * time.Hour

// BudgetDue reports whether the daily budget check is due at now: true when last is zero, budgetInterval old or more, or after now.
func BudgetDue(last, now time.Time) bool {
	return last.IsZero() || last.After(now) || now.Sub(last) >= budgetInterval
}

// budgetUnreadableRetry is how long an unreadable record waits before a newer commit retries the check.
const budgetUnreadableRetry = 6 * time.Hour

// Due reports whether the daily budget check is due at now for sha: true when
// BudgetDue(r.At, now); also true when r is unreadable, sha differs from
// r.SHA, and now is budgetUnreadableRetry or more after r.At. A readable
// record waits the full interval, and the same sha is never retried early:
// the run id is rig, sha and tier, so a retry would read the same result
// again.
func (r BudgetRecord) Due(sha string, now time.Time) bool {
	if BudgetDue(r.At, now) {
		return true
	}
	return r.Unreadable != "" && sha != r.SHA && now.Sub(r.At) >= budgetUnreadableRetry
}

// ReadBudgetRecord reads the budget record at path; a missing file is the empty record and no error.
func ReadBudgetRecord(path string) (BudgetRecord, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return BudgetRecord{}, nil
	}
	if err != nil {
		return BudgetRecord{}, fmt.Errorf("read budget record %s: %w", path, err)
	}
	var rec *BudgetRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return BudgetRecord{}, fmt.Errorf("read budget record %s: %w", path, err)
	}
	if rec == nil {
		return BudgetRecord{}, fmt.Errorf("read budget record %s: not a JSON object", path)
	}
	return *rec, nil
}

// WriteBudgetRecord writes r to path through a temp file in the same directory renamed over path, creating the directory when missing.
func WriteBudgetRecord(path string, r BudgetRecord) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("make budget record directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".budget-record-*")
	if err != nil {
		return fmt.Errorf("create budget record temp file in %s: %w", dir, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := errors.Join(json.NewEncoder(tmp).Encode(r), tmp.Close()); err != nil {
		return fmt.Errorf("write budget record %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace budget record %s: %w", path, err)
	}
	return nil
}
