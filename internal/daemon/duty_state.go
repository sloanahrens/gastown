package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/reconcile"
)

// dutyStateName is the state file's name under the town's daemon directory.
const dutyStateName = "duty_state.json"

// DutyState is the reconciler's duty record at one instant: when the
// observations were taken and one record per observation, in their order.
type DutyState struct {
	At     time.Time
	Duties []DutyRecord
}

// DutyRecord is one duty's judgement: its name, verdict, last good result and
// the age and limit in whole seconds. LastGood is zero with no result.
type DutyRecord struct {
	Name         string
	Verdict      reconcile.Verdict
	LastGood     time.Time
	AgeSeconds   int64
	LimitSeconds int64
}

// dutyStatePath is where the duty state record lives under the town root.
func dutyStatePath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", dutyStateName)
}

// WriteDutyState writes the duty state record for at and obs to
// daemon/duty_state.json under townRoot, replacing any previous record
// atomically so a reader sees one whole record or the other. The write holds
// the record's file lock, so it cannot interleave with another writer's
// read-modify-write (gt-64y56r).
func WriteDutyState(townRoot string, at time.Time, obs []reconcile.Observation, limits map[string]time.Duration) error {
	// An empty root would name a path relative to the process's working
	// directory, so the record would land somewhere no reader looks.
	if townRoot == "" {
		return errors.New("write duty state: no town root")
	}
	// updateDutyState holds the record's lock across its read and write, so a
	// concurrent writer's record is not dropped between them.
	return updateDutyState(townRoot, func(DutyState, error) (DutyState, error) {
		return newDutyState(at, obs, limits), nil
	})
}

// ReadDutyState reads the record WriteDutyState left under townRoot. An absent
// file returns an error that wraps fs.ErrNotExist, and a file that does not
// decode returns an error too, so neither reads as an empty state.
func ReadDutyState(townRoot string) (DutyState, error) {
	// An empty root would name a path relative to the process's working
	// directory, which is not the town's record.
	if townRoot == "" {
		return DutyState{}, errors.New("read duty state: no town root")
	}
	path := dutyStatePath(townRoot)
	data, err := os.ReadFile(path)
	if err != nil {
		return DutyState{}, fmt.Errorf("read duty state from %s: %w", path, err)
	}
	// Decoding into a pointer makes a file holding null a nil record rather
	// than a zero DutyState that looks like a valid empty one.
	var state *DutyState
	if err := json.Unmarshal(data, &state); err != nil {
		return DutyState{}, fmt.Errorf("decode duty state in %s: %w", path, err)
	}
	if state == nil {
		return DutyState{}, fmt.Errorf("decode duty state in %s: the file holds null, not a record", path)
	}
	return *state, nil
}

// newDutyState turns the observations into the record the state file holds.
// Each record takes its name, verdict, last good time and age from its
// observation and its limit from limits keyed by that name, so a missing entry
// records a zero limit. The order is the observations'.
func newDutyState(at time.Time, obs []reconcile.Observation, limits map[string]time.Duration) DutyState {
	state := DutyState{At: at, Duties: make([]DutyRecord, 0, len(obs))}
	for _, o := range obs {
		state.Duties = append(state.Duties, DutyRecord{
			Name:         o.Duty,
			Verdict:      o.Verdict,
			LastGood:     o.LastGood,
			AgeSeconds:   int64(o.Age / time.Second),
			LimitSeconds: int64(limits[o.Duty] / time.Second),
		})
	}
	return state
}
