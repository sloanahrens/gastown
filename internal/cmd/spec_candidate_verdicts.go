package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The candidate scan decides two things about every candidate before any sling:
// whether its labels admit it (specdispatch.Eligible) and whether its shape
// passes the lint (specdispatch.Lint). Both read the bead's own fields, which a
// tick gets from the ready board and from one details read per rig. Nearly every
// candidate repeats the verdict of the last tick, so the scan keeps each
// verdict in the annotations file, keyed by the board row it was decided from,
// and decides an unchanged candidate again from the record (gt-km9jt).
//
// The key is (bead id, updated_at, dependency_count), the bead's label set, and
// the knobs the verdict was decided under (specCandidateInputs): a bead's own
// edit moves updated_at, an edge added or removed moves dependency_count, and a
// label added or removed moves neither (bd writes no updated_at on a label add),
// so the labels are keyed on their own. A change to the template, the gate, the
// priority ceiling or the target branch decides the candidate again.
//
// Nothing about a candidate's edges or children is remembered, because neither
// moves its row: bd keeps updated_at when an edge changes, a blocker that closes
// or reopens is another bead's change, and a child added to a parent is an edge
// on the child. So a candidate with a blocking edge (dependency_count above 0)
// is read in full every tick, in the one batch per rig of a fresh candidate, and
// every candidate the record does not refuse has its children read every tick in
// one grouped view. What the record saves is the read of a candidate with no
// blocking edge, which is most of the ready board.
//
// A record written before the edges field existed has none, and it is not
// served: the tick decides that candidate fresh, as if it were unremembered.

// specCandidateInputs are the knobs a verdict was decided under. They are part
// of the record, not the key alone, so a tick whose template, gate, ceiling or
// target branch differs re-reads the candidate instead of serving a verdict
// decided under other rules.
type specCandidateInputs struct {
	// Template is a digest of the sections the lint checked.
	Template string `json:"template"`
	// ShapeGate is the gate the verdict was reached under.
	ShapeGate string `json:"shape_gate"`
	// MaxPriority is the operator's ceiling.
	MaxPriority int `json:"max_priority"`
	// Target is a digest of the branch inventory the lint checked Constraints
	// paths against.
	Target string `json:"target"`
	// Rigs is the town's rig names the lint's other-rig check read, joined in
	// sorted order: a verdict reached with another rig list is another verdict,
	// so a verdict stored before the check existed is decided again (gt-qotsst).
	Rigs string `json:"rigs"`
	// LintOver is the lint_over_minutes the size gate checked against, zero
	// when the gate was off: a verdict stored before the operator set it is
	// decided again rather than served as clean (gt-mtzx6s).
	LintOver float64 `json:"lint_over"`
}

// specCandidateEdges marks a record written since a tick stopped remembering
// edges: it carries no data. A record without it is from an earlier format.
type specCandidateEdges struct{}

// specCandidateVerdict is one candidate's shape and label verdict, as the tick
// that read it decided (see the file comment).
type specCandidateVerdict struct {
	// UpdatedAt and DepCount are the board row the verdict was decided from:
	// the next tick serves it only while both still match.
	UpdatedAt string              `json:"updated_at"`
	DepCount  int                 `json:"dep_count"`
	Inputs    specCandidateInputs `json:"inputs"`
	// Labels is specCandidateLabelsKey of the labels the verdict was decided
	// under. A record without one is from before this field, and is not served.
	Labels string `json:"labels,omitempty"`

	// Eligible is specdispatch.Eligible's answer for the row, and Skip its
	// refusal. A retry a killed sling left labeled is decided before this
	// point, so the row Eligible saw is the one the tick sees.
	Eligible bool   `json:"eligible"`
	Skip     string `json:"skip,omitempty"`
	// Shaped reports that Shape is the lint's verdict for this row. A record an
	// earlier skip wrote (an ineligible bead) has no shape: the tick never
	// reached the lint.
	Shaped bool `json:"shaped,omitempty"`
	// Shape is specdispatch.Lint's verdict.
	Shape specdispatch.LintVerdict `json:"shape"`
	// Edges is nil in a record written in an earlier format, and such a record is
	// never served.
	Edges *specCandidateEdges `json:"edges,omitempty"`
	// EstimateCurrent reports that the estimate-ahead pass read this row and
	// found the bead's estimate current, so the pass does not read it again while
	// the row is served (gt-ldwxio).
	EstimateCurrent bool `json:"estimate_current,omitempty"`
}

// specCandidateVerdicts is the candidate scan's verdict memory: the annotated
// file's store, and the inputs factory that names the knobs the tick decides
// under.
type specCandidateVerdicts struct {
	memory *specAnnotated
	inputs func(rig string) specCandidateInputs
}

// newSpecCandidateVerdicts wires the verdict memory to an annotations file and
// the input factory. A nil memory answered no verdicts and remembered none, so
// a caller with none (a tick that keeps nothing) decides every candidate.
func newSpecCandidateVerdicts(memory *specAnnotated, inputs func(rig string) specCandidateInputs) *specCandidateVerdicts {
	return &specCandidateVerdicts{memory: memory, inputs: inputs}
}

// specCandidateInputsFor is the inputs factory a tick uses: the loaded
// template, the town's gate, ceiling and size gate, the rig's target inventory,
// and the town's rig names. target is the tick's own per-rig cache, so a digest
// is computed once a tick. rigs is the sorted list specTownRigs reads.
// lintOver is story_points.lint_over_minutes, which the lint's size gate reads
// (gt-mtzx6s).
func specCandidateInputsFor(tmpl specdispatch.Template, shapeGate string, maxPriority int, lintOver float64, target func(rig string) *specdispatch.TargetTree, rigs []string) func(rig string) specCandidateInputs {
	template := specTemplateKey(tmpl)
	rigKey := strings.Join(rigs, ",")
	targets := map[string]string{}
	return func(rig string) specCandidateInputs {
		key, ok := targets[rig]
		if !ok {
			key = specTargetKey(target(rig))
			targets[rig] = key
		}
		return specCandidateInputs{Template: template, ShapeGate: shapeGate, MaxPriority: maxPriority, Target: key, Rigs: rigKey, LintOver: lintOver}
	}
}

// lookUp answers c's stored verdict when the tick's row, labels and knobs still
// match the ones it was decided from, and false otherwise: a changed bead, a
// label added or removed, an edge added or removed, a different template, gate,
// ceiling or target branch, a record with no edges or no labels (an earlier
// format), or a record with no shape, which is what a blocked read leaves.
func (v *specCandidateVerdicts) lookUp(c specCandidate) (specCandidateVerdict, bool) {
	if v == nil || v.memory == nil || c.UpdatedAt == "" {
		return specCandidateVerdict{}, false
	}
	v.memory.mu.Lock()
	entry, ok := v.memory.verdicts[c.Spec.ID]
	v.memory.mu.Unlock()
	if !ok || entry.UpdatedAt != c.UpdatedAt || entry.DepCount != c.DepCount || entry.Edges == nil {
		return specCandidateVerdict{}, false
	}
	if entry.Labels != specCandidateLabelsKey(c.Spec.Labels) {
		return specCandidateVerdict{}, false
	}
	// An eligible candidate's shape was decided with its labels, so a record
	// without one never got past the admission check (the bead was blocked), or
	// the file is not one this code wrote. Neither is a verdict to serve.
	if entry.Eligible && !entry.Shaped {
		return specCandidateVerdict{}, false
	}
	if entry.Inputs != v.inputs(c.Rig) {
		return specCandidateVerdict{}, false
	}
	return entry, true
}

// refused reports whether the memory holds c's label refusal for its board row
// and the tick's knobs. Only a refusal may skip the details read: the bead is
// never slung, so it needs neither its design nor its edges.
func (v *specCandidateVerdicts) refused(c specCandidate) bool {
	entry, ok := v.lookUp(c)
	return ok && !entry.Eligible
}

// childrenWanted reports whether c's children are read this tick. Every
// candidate but a refused one is read: a child's change, or a child added to a
// childless parent, does not move the parent's row (see the file comment). A
// refused candidate never reaches the container hold, so it is not read.
func (v *specCandidateVerdicts) childrenWanted(c specCandidate) bool {
	return !v.refused(c)
}

// record keeps the verdict the tick reached for c, at the row and labels it
// decided from. A row with no updated_at is not remembered: the next tick would
// have nothing to compare it against.
func (v *specCandidateVerdicts) record(c specCandidate, verdict specCandidateVerdict) {
	if v == nil || v.memory == nil || c.UpdatedAt == "" {
		return
	}
	verdict.UpdatedAt = c.UpdatedAt
	verdict.DepCount = c.DepCount
	verdict.Labels = specCandidateLabelsKey(c.Spec.Labels)
	verdict.Inputs = v.inputs(c.Rig)
	verdict.Edges = &specCandidateEdges{}
	v.memory.mu.Lock()
	v.memory.verdicts[c.Spec.ID] = verdict
	v.memory.dirty = true
	v.memory.mu.Unlock()
}

// markEstimateCurrent remembers, on c's served verdict, that its estimate is
// current. A candidate with no served verdict (its row moved since) is left as
// it is: the next tick decides it fresh.
func (v *specCandidateVerdicts) markEstimateCurrent(c specCandidate) {
	entry, ok := v.lookUp(c)
	if !ok || entry.EstimateCurrent {
		return
	}
	entry.EstimateCurrent = true
	v.record(c, entry)
}

// specTemplateKey digests the lint template: the sections it requires, and the
// source they were loaded from.
func specTemplateKey(t specdispatch.Template) string {
	h := sha256.New()
	h.Write([]byte(t.Source))
	for _, name := range t.Sections {
		h.Write([]byte{0})
		h.Write([]byte(name))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// specCandidateLabelsKey digests a bead's label set as "l1:" and a digest, so the
// key is never empty. It is a function of the set, not its order: a sorted copy
// is hashed, never the caller's slice.
func specCandidateLabelsKey(labels []string) string {
	sorted := append([]string(nil), labels...)
	sort.Strings(sorted)
	h := sha256.New()
	h.Write([]byte(strings.Join(sorted, "\x00")))
	return "l1:" + hex.EncodeToString(h.Sum(nil)[:8])
}

// specTargetKey digests a target inventory: the branch, the error that stopped
// the read, and the files it holds. No inventory is its own digest, so a tick
// that could not read one does not serve a verdict decided against another.
func specTargetKey(t *specdispatch.TargetTree) string {
	if t == nil {
		return "none"
	}
	files := make([]string, 0, len(t.Files))
	for path := range t.Files {
		files = append(files, path)
	}
	sort.Strings(files)
	h := sha256.New()
	h.Write([]byte(t.Branch))
	h.Write([]byte{0})
	h.Write([]byte(t.Err))
	for _, path := range files {
		h.Write([]byte{0})
		h.Write([]byte(path))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
