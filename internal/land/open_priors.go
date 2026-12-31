package land

import "slices"

// PriorClassification is om's classification of the previous round's findings:
// the ids it holds resolved, unresolved and regressed.
type PriorClassification struct {
	Resolved   []string `json:"resolved,omitempty"`
	Unresolved []string `json:"unresolved,omitempty"`
	Regressed  []string `json:"regressed,omitempty"`
}

// openPriors carries the previous round's blocking findings that om still holds
// open into a request for changes, so the rejection note and the next round see
// them (gt-4r42bd). A prior of blocking severity whose id is unresolved or
// regressed, and that is not already a finding, is appended. An approve is left
// alone.
func openPriors(v Verdict, priors []Finding) Verdict {
	if v.Verdict != VerdictRequestChanges {
		return v
	}
	var pc PriorClassification
	if v.PriorFindings != nil {
		pc = *v.PriorFindings
	}
	open := slices.Concat(pc.Unresolved, pc.Regressed)
	v.Findings = slices.Clone(v.Findings)
	for _, p := range priors {
		if !slices.Contains(open, p.ID) || blockingSeverity([]Finding{p}) == "" {
			continue
		}
		// A stored verdict holds the finding without OpenSince, which is not stored (gt-hz4n3j).
		if i := slices.IndexFunc(v.Findings, func(f Finding) bool { return f.ID == p.ID }); i >= 0 {
			v.Findings[i].OpenSince = p.OpenSince
			continue
		}
		v.Findings = append(v.Findings, Finding{ID: p.ID, Severity: p.Severity, Path: p.Path, Line: p.Line,
			Title: p.Title, Detail: "still open from the previous round: " + p.Detail, OpenSince: p.OpenSince})
	}
	return v
}
