package patrolscan

import (
	"sort"

	"github.com/steveyegge/gastown/internal/liveness"
)

// TickCut checks one seat for a cut model stream between patrol passes. It
// calls reviveCut on a zero liveness.Result, so a host that dates the cut
// revives on the record's age alone with no sample; a held or submitted intent
// record is left silent, an unreadable one Unknown (gt-h7q5h5).
func (s *Scanner) TickCut(rig, name string) Report {
	r := Report{Rig: rig, Checked: 1}
	rec, err := s.env.Intent(rig, name)
	if err != nil {
		r.Findings = append(r.Findings, Finding{Kind: "seat", Subject: name, Outcome: OutcomeUnknown, Detail: "intent record unreadable: " + err.Error()})
		return r
	}
	if rec.Held() || rec.Submitted() {
		return r
	}
	if f, ok := s.reviveCut(rig, name, liveness.Result{}); ok {
		r.Findings = append(r.Findings, f)
	}
	return r
}

// TickCuts checks every seat of one rig for a cut model stream in name order
// and merges the reports; a failed list is one error and no seat read
// (gt-65ux6d).
func (s *Scanner) TickCuts(rig string) Report {
	names, err := s.env.Polecats(rig)
	if err != nil {
		return Report{Rig: rig, Errors: []string{"listing polecats: " + err.Error()}}
	}
	sort.Strings(names)
	reports := make([]Report, 0, len(names))
	for _, name := range names {
		reports = append(reports, s.TickCut(rig, name))
	}
	return mergeCutReports(rig, reports)
}

// mergeCutReports joins one-seat reports for one rig: Checked is summed and
// Findings and Errors are concatenated in the reports' order (gt-mjpu9v).
func mergeCutReports(rig string, reports []Report) Report {
	r := Report{Rig: rig}
	for _, rep := range reports {
		r.Checked += rep.Checked
		r.Findings = append(r.Findings, rep.Findings...)
		r.Errors = append(r.Errors, rep.Errors...)
	}
	return r
}
