package land

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
)

// DefaultRoundsCap bounds Render's output in bytes when the caller names no
// cap: the 16 KiB a landing's rounds file is designed to stay under, small
// enough for om to read whole. Over the cap Render drops the earliest rounds
// whole, keeping every lane's newest even over the cap (gt-yphcl, gt-sp439m).
const DefaultRoundsCap = 16 << 10

// ErrRoundsCorrupt reports a ledger that cannot be read or rendered: a file
// that does not parse or breaks the ledger's own rules, or emitted rounds that
// break om's ParseRounds rules. A caller treats it as a landing with no history,
// and a corrupt file is left for a human (gt-yphcl, gt-2rvuze).
var ErrRoundsCorrupt = errors.New("rounds ledger is unreadable")

// Outcome is what became of one finding a review raised.
type Outcome string

// The outcomes a finding takes. A finding nobody settles stays open, so the
// count of open findings is the rework the landing still owes.
const (
	OutcomeOpen     Outcome = "open"
	OutcomeFixed    Outcome = "fixed"
	OutcomeAccepted Outcome = "accepted"
	OutcomeRebutted Outcome = "rebutted"
)

// valid reports whether o is one of the outcomes the ledger writes.
func (o Outcome) valid() bool {
	switch o {
	case OutcomeOpen, OutcomeFixed, OutcomeAccepted, OutcomeRebutted:
		return true
	}
	return false
}

// Classification is what a later round says about a finding an earlier round
// raised, as om's --prior-findings classification reports it.
type Classification string

const (
	// ClassificationResolved is a finding the later round classified resolved.
	ClassificationResolved Classification = "resolved"
	// ClassificationUnresolved is a finding the later round still sees, or one
	// it did not mention: omission is never a fix.
	ClassificationUnresolved Classification = "unresolved"
	// ClassificationRegressed is a finding that had been fixed and is back.
	ClassificationRegressed Classification = "regressed"
)

// FindingKey identifies a finding across rounds by its id and the file it is
// in: om's ids are known unique only within one review, so the pair is the
// identity and a comment naming a bare id settles every finding that carries
// it (gt-yphcl).
type FindingKey struct {
	File string
	ID   string
}

// String renders the key as a reader names it: file:id, or the bare id for a
// finding om gave no file.
func (k FindingKey) String() string {
	if k.File == "" {
		return k.ID
	}
	return k.File + ":" + k.ID
}

// Key is the finding's identity in the rounds ledger.
func (f Finding) Key() FindingKey { return FindingKey{File: f.Path, ID: f.ID} }

// rebuttalMarker opens a bead comment that records a finding is wrong. Who may
// write it is stated in docs/reference.md, under recording a decision on a review
// finding.
const rebuttalMarker = "REBUTTAL:"

// RoundsLedger is one landing's record of what each om round raised and what
// became of it, stored at <OutDir>/rounds-<bead>.json, where a round is the
// landing's rework attempt, counted from the same read as ReviewRecord.Attempt
// but stopping at no ceiling: an over-ceiling round is still a round, and
// clamping it would overwrite the record of the round it clamped to
// (gt-yphcl, gt-k10bq). The landing path appends; gt-3l5qy settles the history
// and hands it to om.
type RoundsLedger struct {
	// OutDir is the directory the ledger file lives in.
	OutDir string
	// Bead is the work bead whose rounds the ledger keeps.
	Bead string
	// FS, when set, is the filesystem the ledger reads and writes through.
	// Nil means the host's, so a test drives a write failure with a fake.
	FS LedgerFS
	// Now, when set, is the clock a new round's time is stamped from.
	// Nil means time.Now.
	Now func() time.Time
}

// LedgerFS is the filesystem a rounds ledger needs: read, write, atomic
// replace and a directory that may not exist yet.
type LedgerFS interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm os.FileMode) error
	Rename(oldpath, newpath string) error
	Remove(name string) error
	MkdirAll(path string, perm os.FileMode) error
}

// osLedgerFS is the host filesystem.
type osLedgerFS struct{}

func (osLedgerFS) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }
func (osLedgerFS) WriteFile(name string, data []byte, perm os.FileMode) error {
	return os.WriteFile(name, data, perm)
}
func (osLedgerFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (osLedgerFS) Remove(name string) error             { return os.Remove(name) }
func (osLedgerFS) MkdirAll(path string, perm os.FileMode) error {
	return os.MkdirAll(path, perm)
}

// ledgerDoc is the ledger file: every round the landing reached, oldest first.
type ledgerDoc struct {
	Bead   string        `json:"bead"`
	Rounds []ledgerRound `json:"rounds"`
}

// ledgerRound is one om round as stored: the attempt it belongs to, the lane it
// was reviewed in, its head and its findings. A round is keyed by its lane and
// number, so two lanes may each hold a round 1 (gt-p28de8).
type ledgerRound struct {
	Round    int             `json:"round"`
	Lane     string          `json:"lane,omitempty"`
	Head     string          `json:"head"`
	At       time.Time       `json:"at"`
	Findings []ledgerFinding `json:"findings"`
}

// ledgerFinding is one finding as stored.
type ledgerFinding struct {
	ID      string  `json:"id"`
	File    string  `json:"file,omitempty"`
	Text    string  `json:"text"`
	Outcome Outcome `json:"outcome"`
}

// key is the finding's identity across rounds.
func (f ledgerFinding) key() FindingKey { return FindingKey{File: f.File, ID: f.ID} }

// renderedRound is one round as Render emits it: the shape gt-3l5qy hands om
// through --rounds-file.
type renderedRound struct {
	Round    int               `json:"round"`
	Head     string            `json:"head"`
	Findings []renderedFinding `json:"findings"`
	// OpenAtLand is how many of the round's findings were still open when the
	// ledger was rendered, the count a landing's unfinished rework shows.
	OpenAtLand int `json:"open_at_land"`
	// lane is the lane the round was reviewed in; omRounds numbers a later
	// lane's rounds after the earlier lanes' (gt-fca95u).
	lane string
}

// renderedFinding is one finding as Render emits it.
type renderedFinding struct {
	ID      string  `json:"id"`
	File    string  `json:"file,omitempty"`
	Text    string  `json:"text"`
	Outcome Outcome `json:"outcome"`
}

// omRound and omFinding are the rounds-file shape om reads: {round, head,
// findings: [{id, text, outcome}]}. om refuses a field it does not know, so
// Render emits exactly these and nothing else: the file a finding names goes in
// front of its text, and the open count stays in the Go value.
type omRound struct {
	Round    int         `json:"round"`
	Head     string      `json:"head"`
	Findings []omFinding `json:"findings"`
}

type omFinding struct {
	ID      string  `json:"id"`
	Text    string  `json:"text"`
	Outcome Outcome `json:"outcome"`
}

// omRounds converts rendered rounds to the shape om reads. The ledger numbers
// each lane's rounds from 1 and om refuses a file that repeats a round number,
// so a later lane's rounds are numbered after the highest number the earlier
// lanes carry: a polecat's rounds 1 to 3 and a takeover's round 1 read as 1, 2,
// 3 and 4. The first lane keeps its stored numbers (gt-fca95u).
func omRounds(rounds []renderedRound) []omRound {
	out := make([]omRound, 0, len(rounds))
	var lane string
	base, highest := 0, 0
	for i, r := range rounds {
		if i > 0 && r.lane != lane {
			base = highest
		}
		lane = r.lane
		number := base + r.Round
		highest = max(highest, number)
		o := omRound{Round: number, Head: r.Head, Findings: make([]omFinding, 0, len(r.Findings))}
		for _, f := range r.Findings {
			text := f.Text
			if f.File != "" {
				text = f.File + ": " + f.Text
			}
			o.Findings = append(o.Findings, omFinding{ID: f.ID, Text: text, Outcome: f.Outcome})
		}
		out = append(out, o)
	}
	return out
}

// ledgerLane is the lane a branch's rounds are keyed by: "" is the polecat
// lane, the one a record written before this change belongs to (gt-p28de8).
func ledgerLane(branch string) string {
	if lane := laneOf(branch); lane != "polecat" {
		return lane
	}
	return ""
}

// Append records one round for head in the polecat lane, the lane a record with
// no lane field belongs to.
func (l *RoundsLedger) Append(round int, head string, findings []Finding) error {
	return l.AppendLane("", round, head, findings)
}

// AppendLane records one round for head in lane, stamped with the injected
// clock. A round already in lane is replaced, keeping the outcome every finding
// it does not re-raise still carries: a settled outcome is the bead's, not the
// retry's. Another lane's round of the same number is kept (gt-p28de8).
func (l *RoundsLedger) AppendLane(lane string, round int, head string, findings []Finding) error {
	if round < 1 {
		return fmt.Errorf("rounds ledger: round %d is not a landing attempt", round)
	}
	doc, err := l.load()
	if err != nil {
		return err
	}
	next := ledgerRound{Round: round, Lane: lane, Head: head, At: l.now().UTC(), Findings: recordFindings(findings)}
	for i, have := range doc.Rounds {
		if have.Round != round || have.Lane != lane {
			continue
		}
		for j := range next.Findings {
			if out, ok := have.outcome(next.Findings[j].key()); ok {
				next.Findings[j].Outcome = out
			}
		}
		next.At = have.At
		doc.Rounds[i] = next
		return l.save(doc)
	}
	doc.Rounds = append(doc.Rounds, next)
	sortRounds(doc.Rounds)
	return l.save(doc)
}

// Settle records what became of one finding, updating every round that
// carries it. A key with no file settles every finding carrying its id, the
// way a bare id in a comment does. It reports an error when no round records
// the finding or the key names none, so a caller learns its key was wrong
// rather than settling nothing.
func (l *RoundsLedger) Settle(key FindingKey, outcome Outcome) error {
	if key.ID == "" {
		return errors.New("rounds ledger: a finding without an id cannot be settled")
	}
	if !outcome.valid() {
		return fmt.Errorf("rounds ledger: %q is not an outcome", outcome)
	}
	doc, err := l.load()
	if err != nil {
		return err
	}
	settled := 0
	for i := range doc.Rounds {
		for j := range doc.Rounds[i].Findings {
			have := doc.Rounds[i].Findings[j].key()
			if have.ID != key.ID || (key.File != "" && have.File != key.File) {
				continue
			}
			doc.Rounds[i].Findings[j].Outcome = outcome
			settled++
		}
	}
	if settled == 0 {
		return fmt.Errorf("rounds ledger: no round records finding %s", key)
	}
	return l.save(doc)
}

// settlePriors settles every finding whose exact (file, id) key priorOutcomes
// changes, in every round, writing once. When nothing changes it writes nothing.
// An unreadable ledger settles nothing.
func (l *RoundsLedger) settlePriors(pc *PriorClassification, comments []beads.Comment, op *config.OperatorConfig) error {
	doc, err := l.load()
	if err != nil {
		return err
	}
	outcomes := priorOutcomes(doc.Rounds, pc, comments, op)
	if len(outcomes) == 0 {
		return nil
	}
	for i := range doc.Rounds {
		for j := range doc.Rounds[i].Findings {
			if outcome, ok := outcomes[doc.Rounds[i].Findings[j].key()]; ok {
				doc.Rounds[i].Findings[j].Outcome = outcome
			}
		}
	}
	return l.save(doc)
}

// priorOutcomes is what each finding settles to: FindingOutcome from the outcome
// the last round carrying it holds. A finding the verdict does not change is absent.
func priorOutcomes(rounds []ledgerRound, pc *PriorClassification, comments []beads.Comment, op *config.OperatorConfig) map[FindingKey]Outcome {
	prev := map[FindingKey]Outcome{}
	for _, r := range rounds {
		for _, f := range r.Findings {
			if f.ID != "" {
				prev[f.key()] = f.Outcome
			}
		}
	}
	out := map[FindingKey]Outcome{}
	for key, was := range prev {
		if got := FindingOutcome(was, priorClassification(pc, key.ID), comments, key, op); got != was {
			out[key] = got
		}
	}
	return out
}

// withoutRaised drops from pc's resolved ids any id a finding in raised carries:
// a finding this verdict raises again is not resolved. Unresolved and Regressed
// are kept, and pc and its slices are not changed. A nil pc stays nil.
func withoutRaised(pc *PriorClassification, raised []Finding) *PriorClassification {
	if pc == nil {
		return nil
	}
	again := make(map[string]bool, len(raised))
	for _, f := range raised {
		again[f.ID] = true
	}
	out := &PriorClassification{Unresolved: pc.Unresolved, Regressed: pc.Regressed}
	for _, id := range pc.Resolved {
		if !again[id] {
			out.Resolved = append(out.Resolved, id)
		}
	}
	return out
}

// priorClassification is om's classification of id; regressed wins over the others.
func priorClassification(pc *PriorClassification, id string) Classification {
	switch {
	case pc == nil:
		return ""
	case slices.Contains(pc.Regressed, id):
		return ClassificationRegressed
	case slices.Contains(pc.Unresolved, id):
		return ClassificationUnresolved
	case slices.Contains(pc.Resolved, id):
		return ClassificationResolved
	}
	return ""
}

// Render returns the ledger as the JSON array gt-3l5qy writes for om, each
// lane's rounds together and ascending. Over maxBytes it drops the
// lowest-numbered round among the lanes that still hold more than one (ties:
// the lane that appeared first) until the output fits, so every lane keeps its
// newest round, returned even over the cap; maxBytes <= 0 means DefaultRoundsCap.
// Errors wrap ErrRoundsCorrupt when the ledger cannot be read or the emitted
// rounds break om's ParseRounds rules (checkOMRounds).
func (l *RoundsLedger) Render(maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultRoundsCap
	}
	doc, err := l.load()
	if err != nil {
		return nil, err
	}
	rounds := doc.Rounds
	for {
		out := omRounds(renderRounds(rounds))
		data, err := json.Marshal(out)
		if err != nil {
			return nil, fmt.Errorf("rounds ledger: rendering: %w", err)
		}
		if len(data) <= maxBytes {
			return checkOMRounds(data, out)
		}
		trimmed, ok := dropEarliest(rounds)
		if !ok {
			return checkOMRounds(data, out)
		}
		rounds = trimmed
	}
}

// checkOMRounds returns data, or refuses it when the emitted rounds break om's
// ParseRounds rules (internal/verdict/rounds.go in the om rig): a round number
// below 1, a round number twice, or a finding without an id. A break costs the
// landing its rounds, not the review (gt-2rvuze, gt-smmlw4).
func checkOMRounds(data []byte, rounds []omRound) ([]byte, error) {
	seen := make(map[int]bool, len(rounds))
	for _, r := range rounds {
		if r.Round < 1 {
			return nil, fmt.Errorf("%w: round number %d is below 1", ErrRoundsCorrupt, r.Round)
		}
		if seen[r.Round] {
			return nil, fmt.Errorf("%w: round number %d appears twice", ErrRoundsCorrupt, r.Round)
		}
		seen[r.Round] = true
		for i, f := range r.Findings {
			if f.ID == "" {
				return nil, fmt.Errorf("%w: round %d, finding %d: id is required", ErrRoundsCorrupt, r.Round, i)
			}
		}
	}
	return data, nil
}

// dropEarliest drops the lowest-numbered round among the lanes that still hold
// more than one, ties going to the lane that appeared first, and reports false
// when every lane holds a single round (gt-sp439m). rounds is lane-grouped and
// ascending, so the first match for a round number is the earliest lane's.
func dropEarliest(rounds []ledgerRound) ([]ledgerRound, bool) {
	holds := make(map[string]int, len(rounds))
	for _, r := range rounds {
		holds[r.Lane]++
	}
	drop := -1
	for i, r := range rounds {
		if holds[r.Lane] > 1 && (drop < 0 || r.Round < rounds[drop].Round) {
			drop = i
		}
	}
	if drop < 0 {
		return nil, false
	}
	return append(rounds[:drop], rounds[drop+1:]...), true
}

// FindingOutcome is what became of key, the finding an earlier round raised:
// the mapping the ledger settles by (gt-yphcl). An allowlisted ACCEPTED-RISK
// comment naming the finding accepts it and a REBUTTAL: comment naming it
// rebuts it, whatever the round said. Otherwise the later round's
// classification decides: resolved is fixed, regressed reopens what had been
// fixed, and unresolved — including a round that does not mention the finding
// — leaves the previous outcome standing, so a fixed finding stays fixed and
// a finding nobody settled stays open. op is the operator identities the town
// settings name, which the allowlist reads (gt-ywuip).
func FindingOutcome(prev Outcome, class Classification, comments []beads.Comment, key FindingKey, op *config.OperatorConfig) Outcome {
	if acceptedFinding(comments, key, op) {
		return OutcomeAccepted
	}
	if rebuttedFinding(comments, key, op) {
		return OutcomeRebutted
	}
	switch class {
	case ClassificationResolved:
		return OutcomeFixed
	case ClassificationRegressed:
		return OutcomeOpen
	}
	switch prev {
	case OutcomeFixed, OutcomeAccepted, OutcomeRebutted:
		return prev
	}
	return OutcomeOpen
}

// acceptedFinding reports whether an allowlisted accepted-risk comment names
// key.
func acceptedFinding(comments []beads.Comment, key FindingKey, op *config.OperatorConfig) bool {
	return anyCommentNames(comments, acceptedRiskMarker, key, op)
}

// rebuttedFinding reports whether an allowlisted REBUTTAL: comment names key.
func rebuttedFinding(comments []beads.Comment, key FindingKey, op *config.OperatorConfig) bool {
	return anyCommentNames(comments, rebuttalMarker, key, op)
}

// FindingSettledByDecision reports whether a REBUTTAL: or ACCEPTED-RISK: line
// naming the finding id is written by the overseer or the operator
// (isAcceptedRiskAuthor); a seat's own answer does not settle one. The landing
// ledger keeps its own rule for who may rebut a changed head; this answers only
// whether gt done may lift an unchanged resubmission (gt-bj73dv).
func FindingSettledByDecision(comments []beads.Comment, id string, op *config.OperatorConfig) bool {
	key := FindingKey{ID: strings.TrimSpace(id)}
	if key.ID == "" {
		return false
	}
	return acceptedFinding(comments, key, op) || rebuttedFinding(comments, key, op)
}

// anyCommentNames reports whether a comment that opens with marker and whose
// author may write it names key.
func anyCommentNames(comments []beads.Comment, marker string, key FindingKey, op *config.OperatorConfig) bool {
	for _, c := range comments {
		if text, ok := decisionComment(c, marker, op); ok && commentNamesFinding(text, marker, key) {
			return true
		}
	}
	return false
}

// commentNamesFinding reports whether a line of text opens with marker and names
// key's id as the word after it. One line settles one id, and text that merely
// mentions an id, or a file, settles nothing. Files and base names are never
// matched: a comment names an id, and the ledger's identity is the (file, id)
// pair. An id is matched exactly, so a comment that names F1 does not settle F10.
func commentNamesFinding(text, marker string, key FindingKey) bool {
	if key.ID == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), marker)
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		// "ACCEPTED-RISK:F2" and "ACCEPTED-RISK: F2:" name the same id.
		if strings.Trim(fields[0], ":.,;()") == key.ID {
			return true
		}
	}
	return false
}

// findingText is the ledger's text for a finding: om's title, or its detail
// for a finding om gave no title.
func findingText(f Finding) string {
	if title := strings.TrimSpace(f.Title); title != "" {
		return title
	}
	return strings.TrimSpace(f.Detail)
}

// recordFindings is findings as the ledger stores them: every one open until
// a round or a comment settles it.
func recordFindings(findings []Finding) []ledgerFinding {
	out := make([]ledgerFinding, 0, len(findings))
	for _, f := range findings {
		out = append(out, ledgerFinding{ID: f.ID, File: f.Path, Text: findingText(f), Outcome: OutcomeOpen})
	}
	return out
}

// outcome is what this round recorded for key, reported only when exactly one
// finding carries it: om's findings need not have ids, and id-less ones share
// a key, so a neighbor's outcome is not theirs to inherit.
func (r ledgerRound) outcome(key FindingKey) (Outcome, bool) {
	if key.ID == "" {
		return "", false
	}
	found, out := 0, Outcome("")
	for _, f := range r.Findings {
		if f.key() != key {
			continue
		}
		found, out = found+1, f.Outcome
	}
	return out, found == 1
}

// renderRounds is rounds as Render emits them, oldest first.
func renderRounds(rounds []ledgerRound) []renderedRound {
	out := make([]renderedRound, 0, len(rounds))
	for _, r := range rounds {
		rendered := renderedRound{Round: r.Round, lane: r.Lane, Head: r.Head, Findings: make([]renderedFinding, 0, len(r.Findings))}
		for _, f := range r.Findings {
			rendered.Findings = append(rendered.Findings, renderedFinding{ID: f.ID, File: f.File, Text: f.Text, Outcome: f.Outcome})
			if f.Outcome == OutcomeOpen {
				rendered.OpenAtLand++
			}
		}
		out = append(out, rendered)
	}
	return out
}

// load reads the ledger, and reports a missing file as a landing with no
// rounds yet.
func (l *RoundsLedger) load() (ledgerDoc, error) {
	name, err := l.file()
	if err != nil {
		return ledgerDoc{}, err
	}
	data, err := l.fs().ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return ledgerDoc{Bead: l.Bead}, nil
	}
	if err != nil {
		return ledgerDoc{}, fmt.Errorf("rounds ledger: reading %s: %w", name, err)
	}
	var doc ledgerDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return ledgerDoc{}, fmt.Errorf("%w: %s: %v", ErrRoundsCorrupt, name, err)
	}
	if err := doc.check(name, l.Bead); err != nil {
		return ledgerDoc{}, err
	}
	sortRounds(doc.Rounds)
	return doc, nil
}

// sortRounds orders rounds by lane, lanes in first-appearance order and rounds
// ascending inside one, so a lane's rounds read together (gt-sp439m).
func sortRounds(rounds []ledgerRound) {
	rank := map[string]int{}
	for _, r := range rounds {
		if _, ok := rank[r.Lane]; !ok {
			rank[r.Lane] = len(rank)
		}
	}
	sort.SliceStable(rounds, func(i, j int) bool {
		a, b := rank[rounds[i].Lane], rank[rounds[j].Lane]
		return a < b || a == b && rounds[i].Round < rounds[j].Round
	})
}

// check reports a document that cannot be this landing's ledger: another bead's
// rounds, a round number a landing never has, a round twice in one lane, or an
// outcome the ledger never writes. A round is keyed by its lane too (gt-p28de8).
func (d ledgerDoc) check(name, bead string) error {
	if d.Bead != "" && d.Bead != bead {
		return fmt.Errorf("%w: %s records bead %q, not %q", ErrRoundsCorrupt, name, d.Bead, bead)
	}
	type laneRound struct {
		lane  string
		round int
	}
	seen := make(map[laneRound]bool, len(d.Rounds))
	for _, r := range d.Rounds {
		if r.Round < 1 {
			return fmt.Errorf("%w: %s records round %d", ErrRoundsCorrupt, name, r.Round)
		}
		key := laneRound{lane: r.Lane, round: r.Round}
		if seen[key] {
			return fmt.Errorf("%w: %s records round %d twice in lane %q", ErrRoundsCorrupt, name, r.Round, r.Lane)
		}
		seen[key] = true
		for _, f := range r.Findings {
			if !f.Outcome.valid() {
				return fmt.Errorf("%w: %s records finding %s with outcome %q", ErrRoundsCorrupt, name, f.key(), f.Outcome)
			}
		}
	}
	return nil
}

// save replaces the ledger file: a reader sees either the previous round or
// this one, never a half-written file.
func (l *RoundsLedger) save(doc ledgerDoc) error {
	name, err := l.file()
	if err != nil {
		return err
	}
	doc.Bead = l.Bead
	if doc.Rounds == nil {
		doc.Rounds = []ledgerRound{}
	}
	if err := l.fs().MkdirAll(l.OutDir, 0o700); err != nil {
		return fmt.Errorf("rounds ledger: creating %s: %w", l.OutDir, err)
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("rounds ledger: encoding %s: %w", name, err)
	}
	body = append(body, '\n')
	tmp := name + ".tmp"
	if err := l.fs().WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("rounds ledger: writing %s: %w", tmp, err)
	}
	if err := l.fs().Rename(tmp, name); err != nil {
		_ = l.fs().Remove(tmp)
		return fmt.Errorf("rounds ledger: replacing %s: %w", name, err)
	}
	return nil
}

// file is the ledger's path, refusing a bead id that would leave OutDir.
func (l *RoundsLedger) file() (string, error) {
	if l.OutDir == "" {
		return "", errors.New("rounds ledger: no directory configured")
	}
	if l.Bead == "" || l.Bead != filepath.Base(l.Bead) || strings.ContainsAny(l.Bead, `/\`) {
		return "", fmt.Errorf("rounds ledger: invalid bead id %q", l.Bead)
	}
	return filepath.Join(l.OutDir, "rounds-"+l.Bead+".json"), nil
}

// fs is the filesystem the ledger uses.
func (l *RoundsLedger) fs() LedgerFS {
	if l.FS != nil {
		return l.FS
	}
	return osLedgerFS{}
}

// now is the clock a new round is stamped from.
func (l *RoundsLedger) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}
