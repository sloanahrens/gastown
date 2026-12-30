package bdgateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultCallLogSize is the size in bytes at which the live call log rotates,
	// the design's 50 MB (docs/design/bd-container.md, "The call log").
	DefaultCallLogSize int64 = 50 << 20
	// DefaultCallLogFiles is how many call log files are kept, the live file and
	// its backups together: the design's seven files.
	DefaultCallLogFiles = 7
	// DefaultCallLogBuffer is how many lines may wait for the writer before a
	// line is dropped rather than block the call.
	DefaultCallLogBuffer = 1024
	// DefaultCallLogName is the live file's name inside the log directory.
	DefaultCallLogName = "call.log"
)

// The per-verb counter map's bound. bd's allowlist is far smaller than
// maxVerbKeys, so the cap leaves room for a longer list while keeping a
// caller's argv from growing Stats without bound.
const (
	// maxVerbKeys is the most distinct verb keys Stats keeps.
	maxVerbKeys = 128
	// otherVerb is the key every verb past maxVerbKeys is counted under.
	otherVerb = "(other)"
	// maxVerbLen bounds a verb: bd's longest command word is shorter, and the
	// bound keeps a long token from being stored as a verb at all.
	maxVerbLen = 32
	// unparsedVerb is the verb an argv the policy scanner cannot place is
	// counted under, so an unreadable call is still visible in Stats.
	unparsedVerb = "unparsed"
	// maxFieldBytes bounds the class and caller strings: the caller writes
	// X-Gt-Caller, so a long one must not grow a line without bound.
	maxFieldBytes = 64
	// maxProvenBytes bounds the proven identity: the longest token class,
	// operator (8 bytes), a dot, and the caller, which validCaller holds to
	// maxCallerBytes. A bound of maxFieldBytes would cut the caller short.
	maxProvenBytes = 8 + 1 + maxCallerBytes
	// maxErrorBytes bounds the error a refused call logs. It is longer than a
	// field because the cause is what the operator reads, and it stays bounded so
	// a long error cannot grow a line without limit.
	maxErrorBytes = 512
	// maxLoggedItems bounds the flags and the bead ids one entry carries.
	maxLoggedItems = 32
)

// The per-reason refusal counter map's bound, as the verb map's is: a reason is
// a gateway code, and the cap keeps a run of distinct codes from growing Stats.
const (
	// maxRefusalKeys is the most distinct refusal reasons Stats keeps.
	maxRefusalKeys = 16
	// otherRefusal is the key every refusal reason past maxRefusalKeys is counted under.
	otherRefusal = "(other)"
	// maxRecentRefusals is the newest counted refused calls Stats keeps.
	maxRecentRefusals = 128
)

// bdStoreUnavailableExit is bd's store_unavailable exit: the database behind bd
// did not answer. internal/beads names it the same but imports this package, so
// the status is repeated here (bd_failure.go).
const bdStoreUnavailableExit = 25

// unknownRefusal is the refusal a line carries when the value is not one of the
// gateway's refusal codes. It is kept apart from otherRefusal, the stats key for
// a reason past maxRefusalKeys.
const unknownRefusal = "(unknown)"

// refusalCodes is the set of refusal codes the gateway writes, named from the
// code constants of server.go. A code the gateway adds belongs here too: a value
// missing from the set is logged as unknownRefusal.
var refusalCodes = map[string]bool{
	codeBadRequest:         true,
	codeUnauthorized:       true,
	codeForbidden:          true,
	codeSQLNotReadOnly:     true,
	codeSQLNotCataloged:    true,
	codeStdinTooLarge:      true,
	codeTooManyCalls:       true,
	codeUnavailable:        true,
	codeMethod:             true,
	codeNotFound:           true,
	codeInternal:           true,
	codeRefusalsSuppressed: true,
}

// The per-actor counter map's bound, as the verb map's is: an actor is the
// caller's own word, so a long run of distinct names cannot grow Stats.
const (
	// maxActorKeys is the most distinct named actors Stats keeps.
	maxActorKeys = 32
	// otherActor is the key every named actor past maxActorKeys is counted under.
	otherActor = "(other)"
	// noneActor is the key a call that named no actor is counted under.
	noneActor = "(none)"
	// namedNoneActor is the key an actor the caller named "(none)" is counted
	// under, so it never merges with noneActor's bucket.
	namedNoneActor = "(named:none)"
	// namedOtherActor is the key an actor the caller named "(other)" is counted
	// under, so it never merges with otherActor's bucket.
	namedOtherActor = "(named:other)"
)

// CallLogOptions configures a CallLog.
type CallLogOptions struct {
	// Dir is the mounted log volume's directory; it is created if missing.
	Dir string
	// Policy is the loaded verbs file whose scanner reads argv for the log, so
	// the log and the policy can never disagree about which token is a flag, a
	// flag's value or an operand. It is required.
	Policy *Policy
	// MaxBytes is the size the live file may not exceed when the next line would
	// cross it; zero means DefaultCallLogSize.
	MaxBytes int64
	// MaxFiles counts the live file and its rotated backups; zero means
	// DefaultCallLogFiles.
	MaxFiles int
	// Buffer is how many lines wait for the writer; zero means
	// DefaultCallLogBuffer.
	Buffer int
	// BeadPrefixes names every bead id prefix the town uses, without the hyphen
	// ("gt", "hq"). A token is logged as a bead id only when its prefix is named
	// here, so a title that merely looks like an id is not.
	BeadPrefixes []string
	// Now stamps each line; nil means time.Now.
	Now func() time.Time
}

// CallRecord is one bd call as the gateway observed it.
type CallRecord struct {
	// Class is the caller's token class (auth).
	Class string
	// Caller is the X-Gt-Caller name.
	Caller string
	// Proven is the <class>.<caller> the caller's token proves, as the token
	// file name names it: the identity the gateway authenticated, not the
	// X-Gt-Caller header the caller wrote. Empty on the local bdgw exec path,
	// which has no token, and the line omits it then.
	Proven string
	// Actor is the acting agent the caller named, BEADS_ACTOR or BD_ACTOR, or
	// empty when it named none.
	Actor string
	// Argv is bd's arguments. Its verb, flag names and the bead ids among the
	// scanner's operands are logged; every other operand, and a value the scan
	// consumes for a known root flag, is data and stays out. An id-shaped value
	// of an unknown command flag is logged as an operand, since the scan cannot
	// tell it from one.
	Argv []string
	// Write reports whether the authorized verb may change beads; a read verb
	// leaves it false.
	Write bool
	// ExitCode is bd's exit status; non-zero counts the call as an error.
	ExitCode int
	// Duration is how long the call took.
	Duration time.Duration
	// CPUMS is the CPU time bd's child used, user plus system in milliseconds,
	// as the executor reported it. Nil when the call started no child, and the
	// line omits it then.
	CPUMS *int64
	// StdoutBytes is how many bytes of framed stdout bd's child wrote, as the
	// executor reported it. Nil when no child ran or a pump outlived the call.
	StdoutBytes *int64
	// MaxRSSKB is bd's child's peak resident memory in kilobytes, as the executor
	// reported it. Nil when no child ran or the peak could not be read, and the
	// line omits it then.
	MaxRSSKB *int64
	// Error is the cause the gateway recorded for a refused call, or bd's own
	// first stderr line for a call bd failed. For a failure inside the gateway
	// the caller reads a fixed message and the text stays in the log; a call
	// refused at the concurrency cap is logged with the text the caller was
	// given. SetStderrError fills it from bd's stderr when the gateway set no
	// text of its own.
	Error string
	// Conflict is whether bd's stderr carried a Dolt commit conflict during the
	// call. The line carries it only when it is true.
	Conflict bool
	// Refusal is the reason code of a call the gateway refused before exec, such
	// as forbidden or too_many_calls. The line carries it only when it is set,
	// and Stats counts it per reason. The code is the gateway's own word: a value
	// that is not one of its codes is logged as unknownRefusal, never as written.
	Refusal string
	// Origin is the gt command the call came from, as X-Gt-Origin named it. The
	// line carries it only when it matches originRe.
	Origin string
}

// SetStderrError fills Error from the start of bd's stderr for a call bd itself
// failed: a non-zero exit with no error text the gateway set. A zero exit, an
// empty stderr and a call that already carries the gateway's own text keep the
// value they had. The line keeps bd's first stderr line; Log bounds it and
// strips control characters.
func (rec *CallRecord) SetStderrError(stderrHead string) {
	if rec.Error != "" || rec.ExitCode == 0 || stderrHead == "" {
		return
	}
	rec.Error = firstLine(stderrHead)
}

// firstLine returns text up to its first line break, so a failed call's log
// line keeps bd's first stderr line rather than every line bd wrote.
func firstLine(text string) string {
	if i := strings.IndexAny(text, "\r\n"); i >= 0 {
		return text[:i]
	}
	return text
}

// Stats is a snapshot of the log's counters, which GET /v1/stats serves.
type Stats struct {
	// Calls is how many calls Log was given.
	Calls uint64 `json:"calls"`
	// Errors is how many of them exited non-zero.
	Errors uint64 `json:"errors"`
	// Unreachable is how many of them bd failed at its store_unavailable exit
	// (25), the burst an operator can be woken by, counted apart from Errors.
	Unreachable uint64 `json:"unreachable"`
	// Dropped is how many log lines were not written: the buffer was full, the
	// log was closed, the line could not be marshaled, or the writer could not
	// store it.
	Dropped uint64 `json:"dropped"`
	// CPUMSTotal is the sum of the counted calls' CPUMS, the CPU time bd's
	// children used since the log started, in milliseconds. A call with no
	// reading adds nothing.
	CPUMSTotal uint64 `json:"cpu_ms_total"`
	// Verbs counts calls by their verb, the first command word of argv. An argv
	// the scanner cannot place is counted under unparsedVerb. The key set is
	// bounded: past maxVerbKeys distinct verbs, calls fall under otherVerb.
	Verbs map[string]uint64 `json:"verbs"`
	// Conflicts is how many of the counted calls had a Dolt commit conflict in
	// bd's stderr.
	Conflicts uint64 `json:"conflicts"`
	// ConflictVerbs counts those conflicts by verb, bounded like Verbs. It is
	// omitted when no conflict has been counted.
	ConflictVerbs map[string]uint64 `json:"conflict_verbs,omitempty"`
	// Refusals counts the refused calls by their reason code, bounded like Verbs:
	// past maxRefusalKeys distinct reasons, calls fall under otherRefusal. It is
	// omitted when no refusal has been counted.
	Refusals map[string]uint64 `json:"refusals,omitempty"`
	// RecentRefusals holds the newest maxRecentRefusals counted refused calls, oldest first.
	RecentRefusals []RecentRefusal `json:"recent_refusals,omitempty"`
	// Actors counts calls by the acting agent the caller named, bounded: a call
	// with no actor counts under noneActor, and named actors past maxActorKeys
	// count under otherActor.
	Actors map[string]ActorStats `json:"actors"`
}

// RecentRefusal is one newest counted refused call: its time, actor and verb.
type RecentRefusal struct {
	At    time.Time `json:"at"`
	Actor string    `json:"actor"`
	Verb  string    `json:"verb"`
}

// ActorStats is one acting agent's share of the counted calls: its reads and
// writes by the call's Write flag, and the calls whose bd stderr carried a Dolt
// commit conflict. A conflicting call is counted as a read or a write as well.
type ActorStats struct {
	Reads     uint64 `json:"reads"`
	Writes    uint64 `json:"writes"`
	Conflicts uint64 `json:"conflicts"`
}

// entry is one JSONL line with CallEntry's fixed field set, so argv data cannot
// ride along unseen and the writer and the reader cannot drift.
type entry = CallEntry

// CallLog writes one JSONL line per bd call behind a buffered channel, rotates
// the file by size, and counts calls for GET /v1/stats.
type CallLog struct {
	// sendMu is held read while a line is queued and write while the channel is
	// closed, so a queued line can never follow a close.
	sendMu sync.RWMutex
	// mu guards the counters, err and closed; the writer takes it only to record
	// a write error.
	mu         sync.Mutex
	closed     bool
	err        error
	calls      uint64
	errors     uint64
	dropped    uint64
	cpuMSTotal uint64
	verbs      map[string]uint64

	// unreachable counts the counted calls bd failed at its store_unavailable
	// exit.
	unreachable uint64

	conflicts     uint64
	conflictVerbs map[string]uint64

	// refusals counts the refused calls by reason, bounded by maxRefusalKeys.
	refusals       map[string]uint64
	recentRefusals recentRefusals

	// actors holds the per-actor counters; namedActors counts the distinct
	// non-empty actor names kept, which the maxActorKeys cap bounds.
	actors      map[string]ActorStats
	namedActors int

	ch   chan []byte
	done chan struct{}

	dir      string
	now      func() time.Time
	prefixes map[string]bool
	policy   *Policy
}

// NewCallLog opens the live log in opts.Dir and starts its writer.
func NewCallLog(opts CallLogOptions) (*CallLog, error) {
	return newCallLog(opts, nil)
}

// newCallLog is NewCallLog with a test seam: a non-nil hook writes each line
// instead of the file, so a test can park the writer without a disk.
func newCallLog(opts CallLogOptions, hook func([]byte) error) (*CallLog, error) {
	if opts.Dir == "" {
		return nil, errors.New("bdgateway: call log needs a directory")
	}
	if opts.Policy == nil {
		return nil, errors.New("bdgateway: call log needs the policy that scans argv")
	}
	prefixes, err := prefixSet(opts.BeadPrefixes)
	if err != nil {
		return nil, err
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultCallLogSize
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = DefaultCallLogFiles
	}
	if opts.Buffer <= 0 {
		opts.Buffer = DefaultCallLogBuffer
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	var w *logWriter
	if hook == nil {
		w = newLogWriter(filepath.Join(opts.Dir, DefaultCallLogName), opts.MaxBytes, opts.MaxFiles)
		if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
			return nil, fmt.Errorf("bdgateway: create call log directory: %w", err)
		}
		if err := w.open(); err != nil {
			return nil, err
		}
	} else {
		w = &logWriter{hook: hook}
	}
	l := &CallLog{
		ch:            make(chan []byte, opts.Buffer),
		done:          make(chan struct{}),
		dir:           opts.Dir,
		now:           now,
		prefixes:      prefixes,
		policy:        opts.Policy,
		verbs:         make(map[string]uint64),
		conflictVerbs: make(map[string]uint64),
		refusals:      make(map[string]uint64),
		actors:        make(map[string]ActorStats),
	}
	go l.run(w)
	return l, nil
}

// prefixSet validates the configured bead id prefixes and returns them as a set.
// A missing list is refused rather than guessed from the token's shape: without
// prefixes a title like "refactor-sling" would read as a bead id and be logged.
func prefixSet(prefixes []string) (map[string]bool, error) {
	if len(prefixes) == 0 {
		return nil, errors.New("bdgateway: call log needs the town's bead id prefixes")
	}
	set := make(map[string]bool, len(prefixes))
	for _, p := range prefixes {
		if !prefixRe.MatchString(p) {
			return nil, fmt.Errorf("bdgateway: call log bead prefix %q is not a prefix", p)
		}
		set[p] = true
	}
	return set, nil
}

var (
	// prefixRe is a bead id prefix: lowercase letters and digits, starting with a
	// letter, without the hyphen it is joined to the id with.
	prefixRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
	// beadSuffixRe is what follows the prefix and hyphen: lowercase alphanumerics
	// with hyphen or dot segments (gt-s3rec.7, hq-cv-abc).
	beadSuffixRe = regexp.MustCompile(`^[a-z0-9]+(?:[-.][a-z0-9]+){0,3}$`)
	// originRe is the form an X-Gt-Origin value must match to reach the line.
	originRe = regexp.MustCompile(`^[a-z][a-z-]{0,23}$`)
)

// Log records one call and counts it for GET /v1/stats. It never blocks: a full
// buffer or a closed log drops the line and counts the drop, and a line is
// discarded rather than delay the call.
func (l *CallLog) Log(rec CallRecord) {
	l.log(rec, true, true)
}

// LogUncounted records a call's line without moving the counters Log keeps for
// GET /v1/stats: a call refused at the concurrency cap is counted there by the
// executor's too_many_calls instead. A line this log cannot store still counts
// as dropped, which is the log's health and not the call's.
func (l *CallLog) LogUncounted(rec CallRecord) {
	l.log(rec, false, true)
}

// CountOnly counts a call exactly as Log does and writes no line.
func (l *CallLog) CountOnly(rec CallRecord) {
	l.log(rec, true, false)
}

// log writes rec's line and, when counted, moves the call, error, CPU-time and
// verb counters with it.
func (l *CallLog) log(rec CallRecord, counted, write bool) {
	parsed := l.parseArgv(rec.Argv)
	origin := rec.Origin
	if !originRe.MatchString(origin) {
		origin = ""
	}
	at := l.now().UTC()
	e := entry{
		TS:          at.Format(time.RFC3339Nano),
		Class:       boundText(rec.Class),
		Caller:      boundText(rec.Caller),
		Proven:      boundTextTo(rec.Proven, maxProvenBytes),
		Actor:       boundText(rec.Actor),
		Verb:        parsed.verb,
		Subcommand:  parsed.subcommand,
		Write:       &rec.Write,
		Flags:       parsed.flags,
		Beads:       parsed.beads,
		ExitCode:    rec.ExitCode,
		DurationMS:  rec.Duration.Milliseconds(),
		CPUMS:       rec.CPUMS,
		MaxRSSKB:    rec.MaxRSSKB,
		StdoutBytes: rec.StdoutBytes,
		Error:       boundTextTo(rec.Error, maxErrorBytes),
		Refusal:     refusalValue(rec.Refusal),
		RefusedFlag: parsed.refusedFlag,
		Conflict:    rec.Conflict,
		Origin:      origin,
	}
	line, marshalErr := json.Marshal(e)

	l.sendMu.RLock()
	l.mu.Lock()
	if counted {
		l.calls++
		if rec.CPUMS != nil {
			l.cpuMSTotal += uint64(*rec.CPUMS)
		}
		if rec.ExitCode != 0 {
			l.errors++
		}
		if rec.ExitCode == bdStoreUnavailableExit {
			l.unreachable++
		}
		if parsed.verb != "" {
			countVerb(l.verbs, parsed.verb)
		}
		if rec.Conflict {
			l.conflicts++
			if parsed.verb != "" {
				countVerb(l.conflictVerbs, parsed.verb)
			}
		}
		if e.Refusal != "" {
			countRefusal(l.refusals, e.Refusal)
			l.recentRefusals.add(RecentRefusal{At: at, Actor: e.Actor, Verb: e.Verb})
		}
		l.countActor(e.Actor, rec.Write, rec.Conflict)
	}
	if !write {
		l.mu.Unlock()
		l.sendMu.RUnlock()
		return
	}
	if marshalErr != nil {
		l.dropped++
		if l.err == nil {
			l.err = fmt.Errorf("bdgateway: marshal call log line: %w", marshalErr)
		}
		l.mu.Unlock()
		l.sendMu.RUnlock()
		return
	}
	if l.closed {
		l.dropped++
		l.mu.Unlock()
		l.sendMu.RUnlock()
		return
	}
	l.mu.Unlock()
	select {
	case l.ch <- append(line, '\n'):
	default:
		l.mu.Lock()
		l.dropped++
		l.mu.Unlock()
	}
	l.sendMu.RUnlock()
}

// countVerb counts one call under verb in counts, keeping the map bounded. The
// caller holds l.mu.
func countVerb(counts map[string]uint64, verb string) {
	if _, ok := counts[verb]; !ok && len(counts) >= maxVerbKeys {
		verb = otherVerb
	}
	counts[verb]++
}

// refusalValue is the refusal a line carries for a call's code: the code as
// written when it is one of refusalCodes, empty when the call was not refused,
// and unknownRefusal for any other value, so request text never reaches a line.
func refusalValue(code string) string {
	if code == "" || refusalCodes[code] {
		return code
	}
	return unknownRefusal
}

// countRefusal counts one refused call under its reason in counts, keeping the
// map bounded. The caller holds l.mu.
func countRefusal(counts map[string]uint64, reason string) {
	if _, ok := counts[reason]; !ok && len(counts) >= maxRefusalKeys {
		reason = otherRefusal
	}
	counts[reason]++
}

// sentinelNamedKey maps an actor whose name is one of the call log's sentinel
// buckets to a key of its own, so a caller cannot be counted as that sentinel.
// It reports false for every other actor, the empty one included, so the empty
// actor's meaning stays with the caller.
func sentinelNamedKey(actor string) (string, bool) {
	switch actor {
	case noneActor:
		return namedNoneActor, true
	case otherActor:
		return namedOtherActor, true
	}
	return "", false
}

// countActor counts one call under its actor: a read or a write by write, and a
// conflict too when conflict is set. An empty actor counts under noneActor, and
// a named actor that would be the maxActorKeys+1st counts under otherActor. An
// actor named like a sentinel counts under its own key, which takes no slot of
// the maxActorKeys cap. The actor is the bounded value the line
// carries (boundText: control characters stripped, cut to maxFieldBytes), so
// two longer names that share that prefix share one counter. The
// caller holds l.mu.
func (l *CallLog) countActor(actor string, write, conflict bool) {
	key := actor
	_, known := l.actors[key]
	sentinelKey, sentinel := sentinelNamedKey(actor)
	switch {
	case sentinel:
		key = sentinelKey
	case key == "":
		key = noneActor
	case known:
	case l.namedActors >= maxActorKeys:
		key = otherActor
	default:
		l.namedActors++
	}
	s := l.actors[key]
	if write {
		s.Writes++
	} else {
		s.Reads++
	}
	if conflict {
		s.Conflicts++
	}
	l.actors[key] = s
}

// Stats returns a copy of the counters.
func (l *CallLog) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	verbs := make(map[string]uint64, len(l.verbs))
	for verb, n := range l.verbs {
		verbs[verb] = n
	}
	return Stats{
		Calls:         l.calls,
		Errors:        l.errors,
		Unreachable:   l.unreachable,
		Dropped:       l.dropped,
		CPUMSTotal:    l.cpuMSTotal,
		Verbs:         verbs,
		Conflicts:     l.conflicts,
		ConflictVerbs: copyConflictVerbs(l.conflictVerbs),
		Refusals:      copyRefusals(l.refusals),
		Actors:        copyActors(l.actors),

		RecentRefusals: l.recentRefusals.snapshot(),
	}
}

// recentRefusals is the ring of the newest counted refused calls; guarded by l.mu.
type recentRefusals struct {
	items   [maxRecentRefusals]RecentRefusal
	next, n int
}

// add stores rr, replacing the oldest entry once the ring is full.
func (r *recentRefusals) add(rr RecentRefusal) {
	r.items[r.next] = rr
	r.next = (r.next + 1) % maxRecentRefusals
	r.n = min(r.n+1, maxRecentRefusals)
}

// snapshot copies the ring oldest first, or nil when empty.
func (r *recentRefusals) snapshot() []RecentRefusal {
	if r.n == 0 {
		return nil
	}
	out := make([]RecentRefusal, r.n)
	start := (r.next + maxRecentRefusals - r.n) % maxRecentRefusals
	for i := range r.n {
		out[i] = r.items[(start+i)%maxRecentRefusals]
	}
	return out
}

// copyRefusals returns a copy of counts, or nil when it is empty, so a snapshot
// with no refusals carries no refusals key.
func copyRefusals(counts map[string]uint64) map[string]uint64 {
	if len(counts) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(counts))
	for reason, n := range counts {
		out[reason] = n
	}
	return out
}

// copyActors returns a copy of counts, so a snapshot cannot change the log's
// per-actor counters.
func copyActors(counts map[string]ActorStats) map[string]ActorStats {
	out := make(map[string]ActorStats, len(counts))
	for actor, s := range counts {
		out[actor] = s
	}
	return out
}

// copyConflictVerbs returns a copy of counts, or nil when it is empty, so a
// snapshot with no conflicts carries no conflict_verbs key.
func copyConflictVerbs(counts map[string]uint64) map[string]uint64 {
	if len(counts) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(counts))
	for verb, n := range counts {
		out[verb] = n
	}
	return out
}

// Dir is the directory the live log is written in; GET /v1/calls reads the
// recent entries from the same one, so the reader cannot be pointed at another.
func (l *CallLog) Dir() string { return l.dir }

// Close stops the writer after the lines already queued, and returns the first
// write error seen.
func (l *CallLog) Close() error {
	l.sendMu.Lock()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		l.sendMu.Unlock()
		<-l.done
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.err
	}
	l.closed = true
	close(l.ch)
	l.mu.Unlock()
	l.sendMu.Unlock()
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// run writes every queued line in order and exits when Close closes the queue.
func (l *CallLog) run(w *logWriter) {
	defer close(l.done)
	defer func() {
		if err := w.close(); err != nil {
			l.setErr(err)
		}
	}()
	for line := range l.ch {
		if err := w.write(line); err != nil {
			l.setErr(err)
			l.drop()
		}
	}
}

// setErr keeps the first error: later ones are consequences of it.
func (l *CallLog) setErr(err error) {
	l.mu.Lock()
	if l.err == nil {
		l.err = err
	}
	l.mu.Unlock()
}

// drop counts a line the writer could not store, so Stats reports a failing log
// as failing rather than clean.
func (l *CallLog) drop() {
	l.mu.Lock()
	l.dropped++
	l.mu.Unlock()
}

// logParts is the part of argv a line keeps.
type logParts struct {
	verb        string
	subcommand  string
	flags       []string
	beads       []string
	refusedFlag string
}

// parseArgv reads argv with the policy's own scanner: the scan decides the
// verb, the flags and which tokens are operands, and the log adds only the
// bead-id filter and the per-field bounds on top. It keeps the first command
// word as the verb, the word after it only when the fixed table lists it under
// that verb (subcommandOf), each flag's name (never a value), and
// the operands that are bead ids in any position. Operands that are
// not bead ids — titles, descriptions, comment bodies — are never kept.
//
// An id-shaped value of an unknown command flag is an operand to the scanner,
// which cannot tell `--reason gt-abc` from `--force gt-abc` once the verb is
// settled, so the log keeps it: a dropped id is the bug and an
// extra id-shaped value is a harmless over-log. Do not add a value-skipping
// rule back here; a known value-taking root flag already takes its value inside
// the scan, so that value is never an operand.
//
// An argv the scanner cannot place is counted under unparsedVerb, so an
// unreadable call is visible rather than blank. It keeps no
// ids. Its flag names are kept only once a command word was read: before the
// first word, an unknown flag may take that word as its value, so the scan
// refuses with no word read and its flags list stays empty. The one flag the
// scan refused still reaches the line, in refusedFlag, named without its value.
// After a word, the flags the scan placed up to the token it could
// not are named too, so a refused call's flags reach its line.
func (l *CallLog) parseArgv(argv []string) logParts {
	parts := logParts{flags: []string{}, beads: []string{}}
	scan, err := l.policy.scanArgs(argv)
	if err != nil {
		parts.verb = unparsedVerb
		parts.refusedFlag = scan.refusedFlag
		if len(scan.words) > 0 {
			parts.flags = loggedFlags(scan.flags)
		}
		return parts
	}
	if len(scan.words) > 0 && isVerb(scan.words[0]) {
		parts.verb = scan.words[0]
		parts.subcommand = subcommandOf(scan.words)
	}
	parts.flags = loggedFlags(scan.flags)
	parts.beads = beadOperands(scan.operands, l.prefixes)
	return parts
}

// verbSubcommands is the fixed table a line's subcommand comes from: the second
// command word each verb may log. The table is the authority, so a token it does
// not list under the verb is never stored.
var verbSubcommands = map[string]map[string]bool{
	"dep":      {"add": true, "remove": true, "list": true, "tree": true, "cycles": true},
	"comments": {"add": true, "list": true},
	"label":    {"add": true, "remove": true, "list": true},
}

// subcommandOf returns the subcommand words may log: the command word after the
// verb, only when the table lists it under that verb. A verb with no table row,
// a word outside its row and a call with one command word return empty, so no
// argument value reaches the line here.
func subcommandOf(words []string) string {
	if len(words) < 2 || !verbSubcommands[words[0]][words[1]] {
		return ""
	}
	return words[1]
}

// beadOperands returns the bead ids among the scanner's operands, in order, up
// to maxLoggedItems. The scanner alone decides which tokens are operands,
// including the ones after "--"; the log adds only the prefix and id-form
// filter, so the log and the policy cannot disagree about a token's place.
func beadOperands(operands []string, prefixes map[string]bool) []string {
	ids := []string{}
	for _, token := range operands {
		if len(ids) >= maxLoggedItems {
			break
		}
		if isBeadID(token, prefixes) {
			ids = append(ids, token)
		}
	}
	return ids
}

// loggedFlags is the spelling of each flag name a line may keep, up to
// maxLoggedItems. Only the first name in a token is kept, since a clustered
// shorthand's later letters may be part of the first one's value.
func loggedFlags(flags []flagToken) []string {
	out := []string{}
	for _, flag := range flags {
		if flag.clustered || !bareFlag.MatchString(flag.name) {
			continue
		}
		if len(out) >= maxLoggedItems {
			break
		}
		out = append(out, flag.spelling)
	}
	return out
}

// isVerb reports whether token may be stored and counted as a verb: a bd
// command word, bounded in length so a long argv token is not kept as one.
func isVerb(token string) bool {
	return len(token) <= maxVerbLen && pathWord.MatchString(token)
}

// isBeadID reports whether token is "<known prefix>-<id>" in bead id form.
func isBeadID(token string, prefixes map[string]bool) bool {
	prefix, rest, ok := strings.Cut(token, "-")
	if !ok || !prefixes[prefix] || len(rest) > 64 {
		return false
	}
	return beadSuffixRe.MatchString(rest)
}

// boundText strips control characters and truncates s to maxFieldBytes without
// splitting a rune.
func boundText(s string) string {
	return boundTextTo(s, maxFieldBytes)
}

// boundTextTo strips control characters and truncates s to limit bytes without
// splitting a rune.
func boundTextTo(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > limit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// logFile is the part of *os.File the writer uses; a test substitutes one whose
// methods fail to drive each error path.
type logFile interface {
	Write([]byte) (int, error)
	Stat() (os.FileInfo, error)
	Close() error
}

// logWriter owns the live file and its rotation. Only the writer goroutine
// touches it after construction.
type logWriter struct {
	path     string
	maxBytes int64
	maxFiles int
	file     logFile
	size     int64
	hook     func([]byte) error

	openFile func(string) (logFile, error)
	rename   func(oldpath, newpath string) error
	remove   func(name string) error
}

func newLogWriter(path string, maxBytes int64, maxFiles int) *logWriter {
	return &logWriter{
		path: path, maxBytes: maxBytes, maxFiles: maxFiles,
		openFile: func(name string) (logFile, error) {
			return os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		},
		rename: os.Rename,
		remove: os.Remove,
	}
}

func (w *logWriter) open() error {
	f, err := w.openFile(w.path)
	if err != nil {
		return fmt.Errorf("bdgateway: open call log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		// Both failures matter and both are reported: the close error would
		// otherwise vanish behind the stat error.
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
		return fmt.Errorf("bdgateway: stat call log: %w", err)
	}
	w.file = f
	w.size = info.Size()
	return nil
}

// write appends one line, rotating first when it would carry the live file over
// maxBytes. A single line larger than maxBytes is written to a file of its own;
// a line is never split. Rotation and write failures are returned, never
// swallowed.
func (w *logWriter) write(line []byte) error {
	if w.hook != nil {
		return w.hook(line)
	}
	if w.file == nil {
		if err := w.open(); err != nil {
			return err
		}
	}
	if w.size > 0 && w.size+int64(len(line)) > w.maxBytes {
		if err := w.rotate(); err != nil {
			return err
		}
		if err := w.open(); err != nil {
			return err
		}
	}
	n, err := w.file.Write(line)
	w.size += int64(n)
	if err != nil {
		return fmt.Errorf("bdgateway: write call log: %w", err)
	}
	return nil
}

// rotate closes the live file, shifts name.N to name.N+1 up to the kept files,
// and renames the live file to name.1. With one file kept the live file is
// removed instead.
func (w *logWriter) rotate() error {
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		w.size = 0
		if err != nil {
			return fmt.Errorf("bdgateway: close call log for rotation: %w", err)
		}
	}
	if w.maxFiles <= 1 {
		return w.removeIfExists(w.path)
	}
	if err := w.removeIfExists(backupPath(w.path, w.maxFiles-1)); err != nil {
		return err
	}
	for i := w.maxFiles - 2; i >= 1; i-- {
		if err := w.renameIfExists(backupPath(w.path, i), backupPath(w.path, i+1)); err != nil {
			return err
		}
	}
	return w.renameIfExists(w.path, backupPath(w.path, 1))
}

func (w *logWriter) close() error {
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	if err != nil {
		return fmt.Errorf("bdgateway: close call log: %w", err)
	}
	return nil
}

func backupPath(path string, n int) string {
	return path + "." + strconv.Itoa(n)
}

func (w *logWriter) removeIfExists(path string) error {
	err := w.remove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("bdgateway: remove call log %s: %w", path, err)
}

func (w *logWriter) renameIfExists(from, to string) error {
	err := w.rename(from, to)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("bdgateway: rotate call log %s to %s: %w", from, to, err)
}
