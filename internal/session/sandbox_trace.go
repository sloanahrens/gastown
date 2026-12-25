package session

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// SandboxTrace times the phases of one sling, so the spec dispatcher's tick log
// can say where a slow sling spent its time (gt-0uh64, gt-7nctk). A nil
// *SandboxTrace times nothing, so callers never guard it.
//
// A trace belongs to one sling and Phase, Mark and Note are not safe for
// concurrent use. CountBD and CountGit are, so a call made on another goroutine
// during the sling is still counted.
type SandboxTrace struct {
	now    func() time.Time
	began  time.Time
	last   time.Time
	phases []tracePhase
	bd     atomic.Int64
	git    atomic.Int64
	// bdAt and gitAt are the counts at the last record, so each phase is
	// charged only the calls since the record before it.
	bdAt  int64
	gitAt int64
	// w and reportErr are set by ReportTo; reportErr is the first failed write.
	w         io.Writer
	reportErr error
	// unguarded are the beads whose description write went out with no
	// revision guard, in the order the writes ran.
	unguarded []string
}

type tracePhase struct {
	name string
	took time.Duration
	note string
	bd   int64
	git  int64
}

// NewSandboxTrace starts a trace whose total runs from now, read through now.
func NewSandboxTrace(now func() time.Time) *SandboxTrace {
	t := now()
	return &SandboxTrace{now: now, began: t, last: t}
}

// Phase runs fn and records how long it took under name. A phase that fails
// is recorded like one that succeeds: a refused start still shows the time it
// spent before the refusal.
func (t *SandboxTrace) Phase(name string, fn func() error) error {
	if t == nil {
		return fn()
	}
	start := t.now()
	err := fn()
	t.record(name, start)
	return err
}

// Mark records the time since the last phase ended under name. It covers the
// work between two timed phases that no Phase wraps, such as the agent's
// launch after the sandbox is filled.
func (t *SandboxTrace) Mark(name string) {
	if t == nil {
		return
	}
	t.record(name, t.last)
}

// Steps is Mark as a callback, for a caller that hands its step timer down a
// call chain so those steps land in this trace; a nil trace yields nil.
func (t *SandboxTrace) Steps() func(name string) {
	if t == nil {
		return nil
	}
	return t.Mark
}

// PhaseLinePrefix begins each line ReportTo writes as a phase ends.
const PhaseLinePrefix = "sling-phase: "

// ReportTo writes a line as each later phase ends, replacing any earlier
// writer and clearing its failure; phases recorded before the call are not
// replayed. A nil trace or a nil w reports nothing.
func (t *SandboxTrace) ReportTo(w io.Writer) {
	if t == nil {
		return
	}
	t.w = w
	t.reportErr = nil
}

// traceNoteMax is the most of a note the summary keeps. A note is text from
// outside the trace, such as a gateway's condition message, and the summary is
// one log line: a long message is cut rather than allowed to flood the tick log.
const traceNoteMax = 200

// Note attaches text to the phase recorded last, which the summary shows in
// parentheses after that phase's duration. The text is localized to one line
// first, because the summary is one log line and the text can come from a
// gateway. It is a no-op for a nil trace, a note with no visible text, or a
// trace with no phase yet, so a wait with nothing to say adds nothing to the log.
func (t *SandboxTrace) Note(note string) {
	if t == nil || len(t.phases) == 0 {
		return
	}
	note = noteLine(note)
	if note == "" {
		return
	}
	t.phases[len(t.phases)-1].note = note
}

// ansiCSI matches a terminal control sequence: the escape byte, its parameter
// and intermediate bytes, then its final byte. Gateway text can carry color,
// and the summary's reader is a terminal that would act on it.
var ansiCSI = regexp.MustCompile(`\x1b\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]`)

// noteLine is note as the summary can carry it: one line, its CSI escape
// sequences (ansiCSI) removed whole and its whitespace runs and other control
// characters, which include the lead byte of any other escape sequence,
// collapsed to a single space, cut to traceNoteMax runes and marked with an
// ellipsis when longer.
func noteLine(note string) string {
	note = ansiCSI.ReplaceAllString(note, "")
	note = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, note)
	note = strings.Join(strings.Fields(note), " ")
	if r := []rune(note); len(r) > traceNoteMax {
		return string(r[:traceNoteMax]) + " …"
	}
	return note
}

// CountBD counts one bd call made under the trace. The call is charged to the
// first phase recorded after it; a call made after the last phase has no phase
// to show it on. It is a no-op for a nil trace and safe for concurrent use.
func (t *SandboxTrace) CountBD() {
	if t == nil {
		return
	}
	t.bd.Add(1)
}

// CountGit counts one git call made under the trace, as CountBD counts bd.
func (t *SandboxTrace) CountGit() {
	if t == nil {
		return
	}
	t.git.Add(1)
}

// Unguarded records that a description write on beadID had no revision guard,
// so an edit made in between is overwritten. A nil trace records nothing.
func (t *SandboxTrace) Unguarded(beadID string) {
	if t != nil {
		t.unguarded = append(t.unguarded, beadID)
	}
}

// UnguardedBeads is the beads Unguarded recorded, in order; a nil trace has none.
func (t *SandboxTrace) UnguardedBeads() []string {
	if t == nil {
		return nil
	}
	return t.unguarded
}

func (t *SandboxTrace) record(name string, from time.Time) {
	end := t.now()
	bd, git := t.bd.Load(), t.git.Load()
	t.phases = append(t.phases, tracePhase{
		name: name,
		took: end.Sub(from),
		bd:   bd - t.bdAt,
		git:  git - t.gitAt,
	})
	t.bdAt, t.gitAt = bd, git
	t.last = end
	t.report(t.phases[len(t.phases)-1])
}

// report writes p unbuffered as it ends so a sling killed at its bound keeps
// the line (gt-p97r7p). The first failure is kept and stops later writes, so
// a broken writer is tried once and Summary names its loss.
func (t *SandboxTrace) report(p tracePhase) {
	if t.w == nil || t.reportErr != nil {
		return
	}
	_, t.reportErr = fmt.Fprintf(t.w, "%s%s %s\n", PhaseLinePrefix, p.name, p.took.Round(time.Millisecond))
}

// Breakdown is a trace as numbers: the phases that were named, the time no
// phase named and the total since the trace began. Named plus Other is the
// total by construction, so the property worth asserting is how small Other is.
type Breakdown struct {
	Phases []NamedPhase
	Other  time.Duration
	Total  time.Duration
}

// NamedPhase is one phase of a Breakdown.
type NamedPhase struct {
	Name string
	Took time.Duration
}

// Named is the time the named phases account for.
func (b Breakdown) Named() time.Duration {
	var sum time.Duration
	for _, p := range b.Phases {
		sum += p.Took
	}
	return sum
}

// Took is the time of the first phase called name, 0 when there is none.
func (b Breakdown) Took(name string) time.Duration {
	for _, p := range b.Phases {
		if p.Name == name {
			return p.Took
		}
	}
	return 0
}

// Breakdown reads the trace as numbers. A nil trace has none.
func (t *SandboxTrace) Breakdown() Breakdown {
	if t == nil {
		return Breakdown{}
	}
	b := Breakdown{Total: t.now().Sub(t.began)}
	for _, p := range t.phases {
		b.Phases = append(b.Phases, NamedPhase{Name: p.name, Took: p.took})
	}
	if rest := b.Total - b.Named(); rest > 0 {
		b.Other = rest
	}
	return b
}

// Summary is the trace on one line: each phase with its duration, then the
// total since the trace began. A phase that made bd or git calls shows them
// after its duration as "[bd N, git M]", and a phase with none shows no field.
// The time no phase named is reported as "other", so the phases always add up
// to the total and a gap is visible rather than folded into a neighbor
// (gt-7nctk). A failed ReportTo write is named last as "phase report failed:
// <error>". It is "" when no phase ran, which is how a sling that never
// touched a sandbox is left out of the log.
func (t *SandboxTrace) Summary() string {
	if t == nil || len(t.phases) == 0 {
		return ""
	}
	parts := make([]string, 0, len(t.phases)+2)
	var timed time.Duration
	for _, p := range t.phases {
		timed += p.took
		part := fmt.Sprintf("%s %s", p.name, p.took.Round(time.Millisecond))
		if p.bd > 0 || p.git > 0 {
			part += fmt.Sprintf(" [bd %d, git %d]", p.bd, p.git)
		}
		if p.note != "" {
			part += " (" + p.note + ")"
		}
		parts = append(parts, part)
	}
	total := t.now().Sub(t.began)
	if rest := total - timed; rest > 0 {
		parts = append(parts, fmt.Sprintf("other %s", rest.Round(time.Millisecond)))
	}
	parts = append(parts, fmt.Sprintf("total %s", total.Round(time.Millisecond)))
	if t.reportErr != nil {
		parts = append(parts, "phase report failed: "+t.reportErr.Error())
	}
	return strings.Join(parts, ", ")
}
