package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	// Parked is nil while the duty runs; omitempty keeps a running record as it was.
	Parked *Parked `json:"Parked,omitempty"`
}

// Parked is why a duty stopped: Since is when its failure was seen and Reason
// is what failed.
type Parked struct {
	Since  time.Time
	Reason string
}

// dutyStatePath is where the duty state record lives under the town root.
func dutyStatePath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", dutyStateName)
}

// WriteDutyState writes the duty state record for at and obs to
// daemon/duty_state.json under townRoot, replacing any previous record
// atomically so a reader sees one whole record or the other. The write holds
// the record's file lock and carries each duty's park forward from the previous
// record, so a pass cannot re-enable a duty the operator stopped (gt-64y56r). A
// park outlives a pass that does not observe its duty, so only an
// acknowledgement releases it (gt-afqoa0). A previous record that cannot be read
// fails the write loudly: it may hold a park, so treating it as absent would
// silently drop one.
func WriteDutyState(townRoot string, at time.Time, obs []reconcile.Observation, limits map[string]time.Duration) error {
	// An empty root would name a path relative to the process's working
	// directory, so the record would land somewhere no reader looks.
	if townRoot == "" {
		return errors.New("write duty state: no town root")
	}
	// The lock is held across the read and write, and the park comes from the
	// prior record this edit receives, never a separate read.
	return updateDutyState(townRoot, func(prior DutyState, readErr error) (DutyState, error) {
		if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			return DutyState{}, fmt.Errorf("read the previous record: %w", readErr)
		}
		state := newDutyState(at, obs, limits)
		for i := range state.Duties {
			if old := prior.find(state.Duties[i].Name); old != nil {
				state.Duties[i].Parked = old.Parked
			}
		}
		// A park outlives a pass that does not observe its duty: a prior parked
		// record no observation carries is kept, unknown verdict, in prior order.
		for _, old := range prior.Duties {
			if old.Parked != nil && state.find(old.Name) == nil {
				kept := old
				kept.Verdict = reconcile.VerdictUnknown
				state.Duties = append(state.Duties, kept)
			}
		}
		return state, nil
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

// find returns the record for name, or nil when the record holds no such duty.
func (s *DutyState) find(name string) *DutyRecord {
	for i := range s.Duties {
		if s.Duties[i].Name == name {
			return &s.Duties[i]
		}
	}
	return nil
}

// ParkDuty records that duty stopped at at for reason in the record under
// townRoot; the record must already hold the duty.
func ParkDuty(townRoot, duty string, at time.Time, reason string) error {
	if reason == "" {
		return fmt.Errorf("park duty %s: no reason", duty)
	}
	if at.IsZero() {
		return fmt.Errorf("park duty %s: no failure time", duty)
	}
	return updateDuty(townRoot, duty, "park", func(r *DutyRecord) {
		r.Parked = &Parked{Since: at, Reason: reason}
	})
}

// ReleaseDuty clears duty's park under townRoot so the reconciler runs it again.
func ReleaseDuty(townRoot, duty string) error {
	return updateDuty(townRoot, duty, "release", func(r *DutyRecord) { r.Parked = nil })
}

// updateDuty changes duty's record under townRoot under the record's lock, so a
// concurrent pass write cannot drop the change. The record must already hold the
// duty; an unreadable record is returned, not read as empty.
func updateDuty(townRoot, duty, verb string, edit func(*DutyRecord)) error {
	return updateDutyState(townRoot, func(state DutyState, readErr error) (DutyState, error) {
		if readErr != nil {
			return DutyState{}, fmt.Errorf("%s duty %s: %w", verb, duty, readErr)
		}
		r := state.find(duty)
		if r == nil {
			return DutyState{}, fmt.Errorf("%s duty %s: the record holds no such duty", verb, duty)
		}
		edit(r)
		return state, nil
	})
}

// DutyParked returns duty's park under townRoot, or nil when the duty runs. An
// unreadable record, or one holding no such duty, is an error: neither reads as
// not parked.
func DutyParked(townRoot, duty string) (*Parked, error) {
	state, err := ReadDutyState(townRoot)
	if err != nil {
		return nil, fmt.Errorf("read parked duty %s: %w", duty, err)
	}
	r := state.find(duty)
	if r == nil {
		return nil, fmt.Errorf("read parked duty %s: the record holds no such duty", duty)
	}
	return r.Parked, nil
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
