package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/constants"
)

// personHoldsPath records when the daemon first saw each person hold, so a
// hold ages from when it began, not from when its bead was created.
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

// reconcilePersonHolds ages each hold from person-holds.json: new holds get
// s.now, stale entries are dropped, unknown holds are recorded as "" where the
// file can be written. A bad file leaves every hold unknown, logged once per
// tick naming the file; a failed write leaves holds without an entry unknown.
func (s *healthSources) reconcilePersonHolds(holds []personHold) map[string]personHoldAge {
	ages := make(map[string]personHoldAge, len(holds))
	path := personHoldsPath(s.townRoot())
	data, err := os.ReadFile(path)
	first := !s.d.personHoldsRead
	s.d.personHoldsRead = true
	body, bad, firstMissing := decodePersonHolds(data, err, first)
	next := make(map[string]string, len(holds))
	var added []string
	for _, h := range holds {
		raw, ok := body[h.key]
		t, perr := time.Parse(time.RFC3339, raw)
		switch {
		case bad != "" || (ok && (raw == "" || perr != nil || t.IsZero())):
			ages[h.key] = personHoldAge{unknown: true}
			next[h.key] = ""
		case ok:
			ages[h.key] = personHoldAge{at: t}
			next[h.key] = raw
		default:
			ages[h.key] = personHoldAge{at: s.now}
			next[h.key] = s.now.Format(time.RFC3339)
			added = append(added, h.key)
		}
	}
	var writeErr error
	if bad != "" || firstMissing || !samePersonHolds(body, next) {
		writeErr = atomicfile.EnsureDirAndWriteJSON(path, next)
	}
	if writeErr != nil {
		for _, key := range added {
			ages[key] = personHoldAge{unknown: true}
		}
	}
	s.logPersonHolds(path, bad, writeErr, ages)
	return ages
}

// decodePersonHolds reads the body. A missing file is empty only on the
// process's first read, the tick after a roll; on any later read, and for a
// non-object body such as null, it is bad so the hold stays unknown.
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
	}
	if f == nil {
		return nil, "not a JSON object", false
	}
	return f, "", false
}

func samePersonHolds(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// logPersonHolds writes one line per tick naming the file when it is bad or a
// hold's age is unknown.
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
		s.d.logger.Printf("person-holds: %s: %s", path, bad)
	case writeErr != nil:
		s.d.logger.Printf("person-holds: %s: write: %v", path, writeErr)
	case unknown > 0:
		s.d.logger.Printf("person-holds: %s: %d hold(s) have unknown age", path, unknown)
	}
}
