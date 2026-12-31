package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/constants"
)

// personHoldsPath records when the daemon first saw each hold, not when its bead was created.
func personHoldsPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "person-holds.json")
}

func personHoldKey(field, rig, bead string) string { return field + "/" + rig + "/" + bead }

type personHold struct{ key, field string }

// personHoldAge is a hold's first-seen time; unknown stays zero in PersonWait.
type personHoldAge struct {
	at      time.Time
	unknown bool
}

// reconcilePersonHolds ages each hold from person-holds.json: a new hold gets
// s.now, stale entries are dropped, unknown holds are recorded as "". A bad
// file leaves every hold unknown, logged once per tick naming the file. A
// failed write keeps the first-seen time on the daemon until a write records
// it; on the first read an existing file's missing entry is unknown too.
func (s *healthSources) reconcilePersonHolds(holds []personHold) map[string]personHoldAge {
	ages := make(map[string]personHoldAge, len(holds))
	if s.d == nil {
		for _, h := range holds {
			ages[h.key] = personHoldAge{unknown: true}
		}
		return ages
	}
	path := personHoldsPath(s.townRoot())
	data, err := os.ReadFile(path)
	first := !s.d.personHoldsRead
	s.d.personHoldsRead = true
	body, bad, firstMissing := decodePersonHolds(data, err, first)
	next := make(map[string]string, len(holds))
	pending := make(map[string]time.Time, len(holds))
	var kept, added []string
	for _, h := range holds {
		if at, ok := s.d.personHoldKept[h.key]; ok {
			// Kept from a failed write; the zero time stays unknown until cleared.
			pending[h.key], ages[h.key], next[h.key] = at, personHoldAge{unknown: true}, ""
			if !at.IsZero() {
				next[h.key] = at.Format(time.RFC3339)
				kept = append(kept, h.key)
			}
			continue
		}
		raw, ok := body[h.key]
		t, perr := time.Parse(time.RFC3339, raw)
		switch {
		case bad != "" || (ok && (raw == "" || perr != nil || t.IsZero())) || (!ok && first && !firstMissing):
			ages[h.key], next[h.key], pending[h.key] = personHoldAge{unknown: true}, "", time.Time{}
		case ok:
			ages[h.key], next[h.key] = personHoldAge{at: t}, raw
		default:
			ages[h.key], next[h.key] = personHoldAge{at: s.now}, s.now.Format(time.RFC3339)
			added = append(added, h.key)
		}
	}
	var writeErr error
	if bad != "" || firstMissing || !reflect.DeepEqual(body, next) {
		write := s.d.writePersonHolds
		if write == nil {
			write = atomicfile.EnsureDirAndWriteJSON
		}
		writeErr = write(path, next)
	}
	if writeErr != nil {
		for _, key := range added {
			ages[key], pending[key] = personHoldAge{unknown: true}, s.now
		}
		s.d.personHoldKept = pending
	} else {
		s.d.personHoldKept = nil
		for _, key := range kept {
			ages[key] = personHoldAge{at: pending[key]}
		}
	}
	s.logPersonHolds(path, bad, writeErr, ages)
	return ages
}

// decodePersonHolds reads the body; a missing file is empty only on the first read.
func decodePersonHolds(data []byte, err error, first bool) (map[string]string, string, bool) {
	if errors.Is(err, os.ErrNotExist) {
		if first {
			return map[string]string{}, "", true
		}
		return nil, "file is missing", false
	}
	if err != nil {
		return nil, err.Error(), false
	}
	f := map[string]string{}
	if jerr := json.Unmarshal(data, &f); jerr != nil {
		return nil, jerr.Error(), false
	} else if f == nil {
		return nil, "not a JSON object", false
	}
	return f, "", false
}

// logPersonHolds writes one line per tick naming the file when it is bad or a hold's age is unknown.
func (s *healthSources) logPersonHolds(path, bad string, writeErr error, ages map[string]personHoldAge) {
	if s.d == nil || s.d.logger == nil {
		return
	}
	unknown := 0
	for _, a := range ages {
		if a.unknown {
			unknown++
		}
	}
	switch {
	case bad != "":
		msg := errors.Join(errors.New(bad), writeErr).Error()
		s.d.logger.Printf("person-holds: %s: %s", path, strings.ReplaceAll(msg, "\n", "; "))
	case writeErr != nil:
		s.d.logger.Printf("person-holds: %s: write: %v", path, writeErr)
	case unknown > 0:
		s.d.logger.Printf("person-holds: %s: %d hold(s) have unknown age", path, unknown)
	}
}
