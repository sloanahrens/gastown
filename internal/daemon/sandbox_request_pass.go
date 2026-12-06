package daemon

import "github.com/steveyegge/gastown/internal/session"

// sandboxRequestPass lowers each ended seat's sandbox pod CPU request once. Its
// records, probes and lower call are function fields; it deletes nothing and
// takes no seat lock (gt-ghpg2f).
type sandboxRequestPass struct {
	records func() ([]session.SandboxRecord, error)
	live    func(name string) (bool, error)
	marker  func(gateway, name string) (bool, error)
	lower   func(rec session.SandboxRecord) error
	logf    func(format string, args ...any)
	lowered map[string]bool
}

// run lowers a listed record's pod only when no live session answers to its
// name, its ended marker is set and it is not remembered as lowered. Any other
// answer logs one line naming the seat and lowers nothing; a failed lower is
// logged and retried next pass; a success is logged once; a record no longer
// listed is forgotten.
func (p *sandboxRequestPass) run() {
	recs, err := p.records()
	if err != nil {
		p.logf("sandbox request pass: cannot list the records, so none is lowered: %v", err)
		return
	}
	next := map[string]bool{}
	for _, rec := range recs {
		if p.lowered[rec.Session] {
			next[rec.Session] = true
			continue
		}
		why := ""
		if live, err := p.live(rec.Session); err != nil {
			why = "cannot ask whether its session is live: " + err.Error()
		} else if live {
			why = "its session is live"
		} else if ended, err := p.marker(rec.Gateway, rec.Session); err != nil {
			why = "cannot read its ended marker: " + err.Error()
		} else if !ended {
			why = "its ended marker is not set"
		} else if err := p.lower(rec); err != nil {
			p.logf("sandbox request pass: seat %s: lowering its CPU request failed; the next pass tries again: %v", rec.Session, err)
			continue
		}
		if why != "" {
			p.logf("sandbox request pass: seat %s: %s, so none is lowered", rec.Session, why)
			continue
		}
		next[rec.Session] = true
		p.logf("sandbox request pass: seat %s: lowered its pod's CPU request", rec.Session)
	}
	p.lowered = next
}
