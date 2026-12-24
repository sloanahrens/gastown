// Package outbox defines the file a sandbox seat writes when it ends and the
// decoder the host uses to read it.
//
// A seat writes two files into its outbox directory: result.json, a single JSON
// object, and notes.md, the prose it would have written with `gt bead note`. The
// shape of result.json is:
//
//	{
//	  "bead_id": "gt-swfo9e",
//	  "status": "done",
//	  "title": "DISPROVEN: the retry resets; the counter is reset at the call site",
//	  "acceptance": "## Acceptance\n- [x] the refusal names the verb",
//	  "ticked_boxes": [0, 2],
//	  "findings": ["the retry never resets its counter"],
//	  "escalation": {"text": "HELP: the acceptance list names a missing file"},
//	  "submission": {"branch": "polecat/capable/gt-swfo9e", "head": "0123abcd", "target": "main",
//	                 "submitted_at": "2026-11-16T18:40:48Z"}
//	}
//
// bead_id is the bead the seat was given. The seat omits a field it has nothing
// to report for. title and acceptance are the edits a file-mode `gt bead
// update` makes: the new title, and the whole replacement criteria block, as
// bd's --acceptance means it. submission is the branch a file-mode `gt done`
// pushed for landing, which the host writes as the READY TO LAND block once it
// has read origin and found the branch tip is that head (OriginTip).
// needs_split is the reason a deferred seat gives when its branch is too large
// to land in one piece; it stands alone, with no escalation or submission.
//
// The package does no I/O: the host reads the two files and hands their contents
// to Validate.
package outbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// The names a seat's outbox lives under, under the seat's root: the directory
// the host copies out of a sandbox and the notes file a file-mode write
// appends to.
const (
	// Dir is the outbox directory under a seat's root.
	Dir = ".gt/outbox"
	// NotesFile is the seat's notes inside Dir, which `gt bead note` appends
	// to in file mode.
	NotesFile = "notes.md"
	// ResultFile is the seat's result inside Dir, which `gt bead update`
	// rewrites in file mode.
	ResultFile = "result.json"
)

const (
	// maxFindings is the most findings one outbox may carry.
	maxFindings = 5
	// maxFindingBytes is the longest a single finding may be.
	maxFindingBytes = 2 << 10
	// maxResultBytes caps result.json; a longer file is refused.
	maxResultBytes = 64 << 10
	// maxNotesBytes caps notes.md; a longer file is refused.
	maxNotesBytes = 256 << 10
	// maxSplitBytes caps a needs_split reason; a longer one is refused.
	maxSplitBytes = 2 << 10
)

// Status is how a seat finished the task it was given.
type Status string

const (
	// StatusDone is a task the seat finished and submitted.
	StatusDone Status = "done"
	// StatusDeferred is a task the seat could not finish, with why in the notes
	// or the escalation.
	StatusDeferred Status = "deferred"
)

// Result is a decoded outbox: the outcome a seat reports for its task, with the
// notes it wrote alongside.
type Result struct {
	Status Status
	// Title is the title the seat set, or nil when it changed none.
	Title *string
	// Acceptance is the whole criteria block the seat set, or nil when it
	// replaced none.
	Acceptance *string
	// Ticked is the zero-based indexes into the bead's acceptance list that the
	// seat ticked.
	Ticked []int
	// Findings are the texts of the defects the seat met outside its task.
	Findings []string
	// Escalation is the seat's request for help, or nil when it asked for none.
	Escalation *Escalation
	// Submission is the branch the seat pushed for landing, or nil when it
	// submitted none.
	Submission *Submission
	// NeedsSplit is why a deferred seat returned its bead as too large to land
	// in one piece, or empty when it returned none.
	NeedsSplit string
	// Notes is the text of the seat's notes.md.
	Notes string
}

// Submission is what a seat pushed for landing: the branch, its head on the
// seat's remote and the branch it lands onto. The worker that submitted it is
// not part of it: the host names the seat the outbox is applied for, so a
// result.json cannot claim another worker's submission (gt-1m9gr).
type Submission struct {
	Branch string
	Head   string
	Target string
	// SubmittedAt is the seat's own stamp for the submission. Zero when the
	// seat wrote none; the READY TO LAND block then carries no Submitted line
	// and the landing worker orders the bead by its update time.
	SubmittedAt time.Time
}

// wireSubmission is the submission object's shape as the seat writes it.
type wireSubmission struct {
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Target      string `json:"target"`
	SubmittedAt string `json:"submitted_at"`
}

// Escalation is a seat's request that the host raise an escalation for it.
type Escalation struct {
	// Text is the request the host raises the escalation with.
	Text string `json:"text"`
}

// wireResult is result.json's shape as the seat writes it.
type wireResult struct {
	BeadID      string          `json:"bead_id"`
	Status      Status          `json:"status"`
	Title       *string         `json:"title"`
	Acceptance  *string         `json:"acceptance"`
	TickedBoxes []int           `json:"ticked_boxes"`
	Findings    []string        `json:"findings"`
	Escalation  *Escalation     `json:"escalation"`
	Submission  *wireSubmission `json:"submission"`
	// NeedsSplit is omitted when empty, so a result with no reason encodes
	// as it did before the field existed.
	NeedsSplit string `json:"needs_split,omitempty"`
}

// Validate decodes the seat's result.json (raw) and notes.md (notes) into a
// Result for beadID, the bead the seat was given.
//
// It refuses, with an error and no Result: an empty beadID; a result.json over
// 64 KB or a notes.md over 256 KB; a result.json or notes.md that is not valid
// UTF-8; a raw that is not exactly one JSON object of the shape the package doc
// gives; an unknown field, which is how it refuses a label, assignee, close or
// other-bead field; a bead_id that is not beadID; a status other than StatusDone
// or StatusDeferred; a title or acceptance that is empty or only spaces; more
// than 5 findings; a finding over 2 KB; a negative or repeated ticked box; an
// escalation whose text is empty; a submission with a status other than
// StatusDone, an empty branch, head or target, a branch or target git would not
// accept as a ref, a head that is not an abbreviated or full commit sha, or a
// submitted_at that is not an RFC 3339 time; and a needs_split that is only
// spaces, over 2 KB, set on a result that is not deferred, or set with an
// escalation or a submission.
func Validate(raw []byte, notes []byte, beadID string) (Result, error) {
	if beadID == "" {
		return Result{}, errors.New("outbox: no bead id was given to validate against")
	}
	if len(raw) > maxResultBytes {
		return Result{}, fmt.Errorf("outbox: result.json is %d bytes, more than the %d-byte cap", len(raw), maxResultBytes)
	}
	if !utf8.Valid(raw) {
		return Result{}, errors.New("outbox: result.json is not valid UTF-8")
	}
	if len(notes) > maxNotesBytes {
		return Result{}, fmt.Errorf("outbox: notes.md is %d bytes, more than the %d-byte cap", len(notes), maxNotesBytes)
	}
	if !utf8.Valid(notes) {
		return Result{}, errors.New("outbox: notes.md is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var wire *wireResult
	if err := dec.Decode(&wire); err != nil {
		return Result{}, fmt.Errorf("outbox: decode result.json: %w", err)
	}
	if wire == nil {
		return Result{}, errors.New("outbox: decode result.json: null is not a result")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Result{}, errors.New("outbox: decode result.json: trailing data after the object")
	}
	if wire.BeadID != beadID {
		return Result{}, errors.New("outbox: result.json bead_id is not the bead the seat was given")
	}
	switch wire.Status {
	case StatusDone, StatusDeferred:
	default:
		return Result{}, fmt.Errorf("outbox: result.json status is neither %q nor %q", StatusDone, StatusDeferred)
	}
	if wire.NeedsSplit != "" && strings.TrimSpace(wire.NeedsSplit) == "" {
		return Result{}, errors.New("outbox: result.json needs_split is only spaces")
	}
	if len(wire.NeedsSplit) > maxSplitBytes {
		return Result{}, fmt.Errorf("outbox: result.json needs_split is %d bytes, more than the %d allowed", len(wire.NeedsSplit), maxSplitBytes)
	}
	if wire.NeedsSplit != "" && wire.Status != StatusDeferred {
		return Result{}, errors.New("outbox: result.json needs_split is set on a result that is not deferred")
	}
	if wire.NeedsSplit != "" && (wire.Escalation != nil || wire.Submission != nil) {
		return Result{}, errors.New("outbox: result.json needs_split is set with an escalation or a submission")
	}
	// A title of nothing leaves the bead unnamed, and an acceptance of nothing
	// replaces the criteria with none, which gt done reads as every box
	// satisfied (gt-9smgr). The seat's own update refuses both, and a hand-built
	// result must not get past the decoder with them either.
	if wire.Title != nil && strings.TrimSpace(*wire.Title) == "" {
		return Result{}, errors.New("outbox: result.json title is empty")
	}
	if wire.Acceptance != nil && strings.TrimSpace(*wire.Acceptance) == "" {
		return Result{}, errors.New("outbox: result.json acceptance is empty, so it replaces the criteria with nothing")
	}
	if len(wire.Findings) > maxFindings {
		return Result{}, fmt.Errorf("outbox: result.json has %d findings, more than the %d allowed", len(wire.Findings), maxFindings)
	}
	for i, finding := range wire.Findings {
		if len(finding) > maxFindingBytes {
			return Result{}, fmt.Errorf("outbox: result.json finding %d is %d bytes, more than the %d allowed", i, len(finding), maxFindingBytes)
		}
	}
	seen := make(map[int]bool, len(wire.TickedBoxes))
	for i, box := range wire.TickedBoxes {
		if box < 0 {
			return Result{}, fmt.Errorf("outbox: result.json ticked box %d is negative (%d)", i, box)
		}
		if seen[box] {
			return Result{}, fmt.Errorf("outbox: result.json ticked box %d repeats an earlier index (%d)", i, box)
		}
		seen[box] = true
	}
	if wire.Escalation != nil && wire.Escalation.Text == "" {
		return Result{}, errors.New("outbox: result.json escalation text is empty")
	}
	var submission *Submission
	if wire.Submission != nil {
		submission = &Submission{
			Branch: strings.TrimSpace(wire.Submission.Branch),
			Head:   strings.TrimSpace(wire.Submission.Head),
			Target: strings.TrimSpace(wire.Submission.Target),
		}
		if err := SubmissionProblem(submission, wire.Status); err != nil {
			return Result{}, fmt.Errorf("outbox: result.json %w", err)
		}
		if wire.Submission.SubmittedAt != "" {
			at, err := time.Parse(time.RFC3339, wire.Submission.SubmittedAt)
			if err != nil {
				return Result{}, errors.New("outbox: result.json submission submitted_at is not an RFC 3339 time")
			}
			submission.SubmittedAt = at
		}
	}
	return Result{
		Status:     wire.Status,
		Title:      wire.Title,
		Acceptance: wire.Acceptance,
		Ticked:     wire.TickedBoxes,
		Findings:   wire.Findings,
		Escalation: wire.Escalation,
		Submission: submission,
		NeedsSplit: wire.NeedsSplit,
		Notes:      string(notes),
	}, nil
}

// SubmissionProblem returns why s is not a landing the host can write, or nil
// when it is one. Validate refuses through it what a seat wrote, and Apply
// through it what a hand-built Result carries, so neither path marks a bead
// ready to land for a branch or target git would refuse or a head that is not a
// commit sha: the block's values reach git as a ref to fetch and a commit to
// merge, and a seat is not the authority on what git accepts. A host calls it
// before it reads origin, so a branch a result.json wrote never reaches git
// (gt-e1sd0v).
func SubmissionProblem(s *Submission, status Status) error {
	if s == nil {
		return nil
	}
	// A deferred seat submits nothing: gt done with DEFERRED pushes no branch,
	// and a block written for one would queue a landing the seat never asked
	// for.
	if status != StatusDone {
		return fmt.Errorf("a submission under status %q; only a %q result submits a branch", status, StatusDone)
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"branch", s.Branch},
		{"head", s.Head},
		{"target", s.Target},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("the submission names no %s", field.name)
		}
	}
	if !validBranch(s.Branch) {
		return fmt.Errorf("the submission's branch %q is not a name git accepts", s.Branch)
	}
	if !validBranch(s.Target) {
		return fmt.Errorf("the submission's target %q is not a name git accepts", s.Target)
	}
	if !validHead(s.Head) {
		return fmt.Errorf("the submission's head %q is not a git commit sha", s.Head)
	}
	return nil
}

// validBranch reports whether branch is a name git accepts for a branch, so a
// seat-written result.json never reaches git as an option or a malformed ref.
// It follows git check-ref-format --branch: not "HEAD" or "@", no leading '-',
// no control character or space, none of "~^:?*[\\", no "..", "@{" or "//", no
// leading or trailing '/', no component starting with '.', and no component
// ending in ".lock".
func validBranch(branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "@" || strings.HasPrefix(branch, "-") {
		return false
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return false
		}
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") {
		return false
	}
	if strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, component := range strings.Split(branch, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

// validHead reports whether head is a commit sha a landing can fetch: 7 to 64
// lowercase hex digits, the shortest prefix this code accepts a landing head by
// and the widest object id git writes.
func validHead(head string) bool {
	if len(head) < 7 || len(head) > 64 {
		return false
	}
	for _, r := range head {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Encode returns the result.json bytes for beadID: every field of r, in the
// shape Validate decodes, which is the only shape the host applies. A seat
// writes all of r rather than the field it changed, so a later write keeps what
// an earlier one recorded: an escalation raised after an update still carries
// the update.
//
// Every field of the shape is a string, a string pointer, an int list, a list
// of strings or a submission of strings, so the encoding has no failure to
// report; a caller validates the bytes it gets, and Validate refuses what the
// encoder could not have written as a result the host applies.
func Encode(beadID string, r Result) []byte {
	wire := wireResult{
		BeadID:      beadID,
		Status:      r.Status,
		Title:       r.Title,
		Acceptance:  r.Acceptance,
		TickedBoxes: r.Ticked,
		Findings:    r.Findings,
		Escalation:  r.Escalation,
		NeedsSplit:  r.NeedsSplit,
	}
	if r.Submission != nil {
		wire.Submission = &wireSubmission{
			Branch: r.Submission.Branch,
			Head:   r.Submission.Head,
			Target: r.Submission.Target,
		}
		if !r.Submission.SubmittedAt.IsZero() {
			wire.Submission.SubmittedAt = r.Submission.SubmittedAt.UTC().Format(time.RFC3339)
		}
	}
	raw, _ := json.MarshalIndent(wire, "", "  ") //nolint:errcheck // wireResult holds only strings and ints; MarshalIndent cannot fail for it
	return append(raw, '\n')
}
