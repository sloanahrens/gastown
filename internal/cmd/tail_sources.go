package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/buildsrc"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemonlog"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/report"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/version"
)

// tailOnce remembers the last failure a source printed, so a source that
// keeps failing the same way prints one line, not one per poll. A success
// clears it, so the next failure prints again.
type tailOnce struct{ last string }

// tailTitleCacheSize bounds the titles one run remembers. A run that outlives
// this many distinct beads evicts its least recently used title for each new
// one, so the cache never grows past this bound; an evicted bead is read again
// the next time its title is asked for.
const tailTitleCacheSize = 512

// dashboardTitleCacheSize bounds the titles the dashboard's reader keeps. One
// reader serves two readers of titles: the landings page, which shows up to
// recentLandingRows rows and needs a title for each, and the event feed, whose
// working set is what tailTitleCacheSize was sized for (a gt tail run keeps the
// same stream). A bound under the page's row count evicts titles the page still
// shows before the fill reads them, and the fill never settles (gt-bjhc3r), so
// the bound is the page's rows plus the feed's own share.
const dashboardTitleCacheSize = recentLandingRows + tailTitleCacheSize

// tailMissingCacheSize bounds the not-found ids one run remembers. A bead
// deleted a moment after it was created is asked about once per journal record
// that names it, and every ask is a bd show that fails slowly, so the ids are
// remembered; the oldest is dropped when the cache is full.
const tailMissingCacheSize = 1024

// tailMissingTTL is how long a not-found answer is trusted. bd can say a bead
// is missing a moment before it can read it (a bead just created, a store still
// catching up), so the id is asked about again once this window has passed
// rather than for the life of the process.
const tailMissingTTL = 5 * time.Minute

// tailSubmitterTTL is how long one bead's submitter answer is reused. The
// dashboard asks it for every ops row on every poll, and each ask is a bd
// comments subprocess, while a submission comment is written once and then
// stays put (gt-f1fc2f). A resubmission by another actor can lag by this
// window; five minutes mirrors the not-found answer above.
const tailSubmitterTTL = 5 * time.Minute

// tailSubmitterCacheSize bounds the submitter answers one run keeps. A town
// with more ops landings than this inside the window keeps the newest answers
// and re-reads the rest rather than growing without an end.
const tailSubmitterCacheSize = 256

// submitterUnknown is what a bead's submitter reads when its comments cannot
// be read: the page's mark for a source that could not be read (gt-72xqp).
// It is never the operator fallback, which would claim the operator submitted
// a landing whose submitter was merely unreadable (gt-f1fc2f).
const submitterUnknown = "?"

// tailSubmitter is one cached submitter answer and when it was read.
type tailSubmitter struct {
	at    time.Time
	actor string
}

// tailBeads resolves the two bead facts gt tail prints beside an events line:
// the title of a create, close, status change or dependency line, and the
// verdict a comment or a note carries. It is the run's one door to bd — a
// title costs one bd show per bead, and the verdict read is the caller's to
// bound.
//
// Every read is read-only, and every failure is silence: a title that cannot
// be read prints no title, never an error line, because a stream about the
// town's health must not become a stream about bd's.
//
// The cache lives for the process, not one poll: gt dashboard keeps one
// tailBeads for as long as it serves. So a read that failed is NOT cached — a
// transient failure must not blank that bead's title for the rest of the
// process — and the cache evicts the least recently used id rather than
// freezing once it is full (gt-2czgm). One failure is cached for a while: a
// bead bd answered "not found" for (beads.ErrNotFound) is remembered in a
// bounded set for tailMissingTTL and not asked about in that window. Any other
// failure — a timeout, an outage — is retried as above.
type tailBeads struct {
	show func(rig, id string) (*beads.Issue, error)
	// comments reads one bead's comments. It is nil for a reader built without
	// a comment source, and then submittedBy names no one.
	comments func(rig, id string) ([]beads.Comment, error)
	// samples reads the town's cost sample rows. It is nil for a reader built
	// without a store opener, and then costSamples reports that.
	samples func(kind string, since time.Time, limit int) ([]beads.Sample, error)
	// showMany reads many beads in one batched bd show, which routes each id
	// to the store that owns it. It is nil for a reader built without a store
	// opener, and then rejectedBeadFields reports that.
	showMany func(ids []string) (map[string]*beads.Issue, error)
	// seatAgent reads the agent a seat's intent record names, "" when it names
	// none; nil uses townSeatAgentRecord, and a test replaces it.
	seatAgent func(townRoot, rigName, polecatName string) (string, error)
	max       int

	mu     sync.Mutex
	titles map[string]string
	// used is the tick of each cached id's last read, so the least recently
	// used one can be evicted when the cache is full.
	used  map[string]uint64
	clock uint64
	// fetching marks the ids a read is already in flight for. The sources
	// poll concurrently and share this cache, so two of them can ask about
	// the same bead in the same instant; the marker keeps that from becoming
	// two bd shows, and the second line prints without a title, which is what
	// a failed read does too.
	fetching map[string]bool
	// missing is the ids bd said do not exist, each with when it last said so;
	// missingOrder is their arrival order, so the oldest is the one dropped
	// when the set is full. now is the clock those answers age on.
	missing      map[string]time.Time
	missingOrder []string
	// submitters is each bead's last successful submitter answer and when it
	// was read; an answer older than tailSubmitterTTL is asked for again.
	submitters map[string]tailSubmitter
	now        func() time.Time
}

// newTailBeads wraps show with the process-lifetime title cache, which keeps at
// most max titles.
func newTailBeads(show func(rig, id string) (*beads.Issue, error), max int) *tailBeads {
	return &tailBeads{
		show:       show,
		max:        max,
		titles:     map[string]string{},
		used:       map[string]uint64{},
		fetching:   map[string]bool{},
		missing:    map[string]time.Time{},
		submitters: map[string]tailSubmitter{},
		now:        time.Now,
	}
}

// issue reads one bead now: the caller wants what the bead says at this moment
// (its notes, its comments), so a bead that exists is never cached. A bead bd
// reported as not found is: it answers nil without a bd show until the
// not-found window passes.
func (b *tailBeads) issue(rig, id string) *beads.Issue {
	if b == nil || b.show == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	gone := b.isMissing(id)
	b.mu.Unlock()
	if gone {
		return nil
	}
	issue, err := b.show(rig, id)
	if err != nil {
		if errors.Is(err, beads.ErrNotFound) {
			b.remember(id)
		}
		return nil
	}
	return issue
}

// isMissing reports whether id is inside its not-found window. Caller holds b.mu.
func (b *tailBeads) isMissing(id string) bool {
	at, ok := b.missing[id]
	return ok && b.now().Sub(at) < tailMissingTTL
}

// remember records an id bd reported as not found, dropping the oldest one
// when the set is full. An id already in the set starts a new window.
func (b *tailBeads) remember(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, known := b.missing[id]; known {
		b.missing[id] = b.now()
		return
	}
	if len(b.missingOrder) >= tailMissingCacheSize {
		delete(b.missing, b.missingOrder[0])
		b.missingOrder = b.missingOrder[1:]
	}
	b.missing[id] = b.now()
	b.missingOrder = append(b.missingOrder, id)
}

// title reads one bead's title, caching a successful read until it is evicted.
// A read that failed caches nothing, so the next ask retries it; a not-found
// is remembered by issue for tailMissingTTL instead. A read already in flight
// answers "" rather than starting a second one: the sources poll concurrently,
// and the town scan must not fan one bead's read out into one per source.
func (b *tailBeads) title(rig, id string) string {
	if b == nil || b.show == nil || id == "" {
		return ""
	}
	b.mu.Lock()
	if b.isMissing(id) {
		b.mu.Unlock()
		return ""
	}
	if title, ok := b.titles[id]; ok {
		b.clock++
		b.used[id] = b.clock
		b.mu.Unlock()
		return title
	}
	if b.fetching[id] {
		b.mu.Unlock()
		return ""
	}
	b.fetching[id] = true
	b.mu.Unlock()

	var issue *beads.Issue
	title := ""
	if issue = b.issue(rig, id); issue != nil {
		title = issue.Title
	}

	b.mu.Lock()
	delete(b.fetching, id)
	if issue != nil {
		b.cache(id, title)
	}
	b.mu.Unlock()
	return title
}

// cachedTitle answers a bead's title from the cache alone: it never starts a
// bd read. settled is true when the reader already has a final answer for the
// bead — a remembered title, or a not-found within tailMissingTTL, which reads
// as "". It is false for a bead never read, or whose last read failed, so the
// caller decides whether to spend a read on it.
func (b *tailBeads) cachedTitle(id string) (title string, settled bool) {
	if b == nil || id == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isMissing(id) {
		return "", true
	}
	title, ok := b.titles[id]
	if !ok {
		return "", false
	}
	b.clock++
	b.used[id] = b.clock
	return title, true
}

// townSeatAgentRecord is the agent a polecat's intent record names, "" when it
// names none; an unreadable record is an error, never a free seat.
func townSeatAgentRecord(townRoot, rigName, polecatName string) (string, error) {
	facts, err := seatfacts.Read(townRoot, polecatIntentSeat(rigName, polecatName))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(facts.Agent), nil
}

// rejectedBeadFields reads what a bead carries for a rejected Landings row that
// has no landed record: the priority it was filed at, its sp: estimate, and
// the agent that built it, from the polecat's intent record or, when silent,
// the identity bead its assignee names (gt-4ppnp3, gt-44ragj). The beads are
// read in one batched bd show and the unnamed seats' identity beads in a
// second, so a poll costs two reads rather than one per row; townRoot is the
// town whose routes name each rig's bead prefix. A bead that cannot be read is
// left out of the answer, and a field the bead does not carry is empty, but a
// failed read returns its error: the caller then leaves the rows as they were
// rather than drawing a guess.
func (b *tailBeads) rejectedBeadFields(townRoot string, keys []rejectedBeadKey) (map[rejectedBeadKey]rejectedBeadFields, error) {
	if b == nil || b.showMany == nil {
		return nil, fmt.Errorf("no beads store is open to read rejected rows from")
	}
	ids := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k.Bead == "" || seen[k.Bead] {
			continue
		}
		seen[k.Bead] = true
		ids = append(ids, k.Bead)
	}
	issues, err := b.showMany(ids)
	if err != nil {
		return nil, err
	}
	// The agent is the seat's intent record's when it names one; otherwise the
	// polecat identity bead the assignee "<rig>/polecats/<name>" names, whose
	// rig must be the row's. A record that cannot be read is an error, never a
	// row drawn as unassigned.
	readSeatRecord := b.seatAgent
	if readSeatRecord == nil {
		readSeatRecord = townSeatAgentRecord
	}
	fromRecord := make(map[rejectedBeadKey]string, len(keys))
	agentOf := make(map[rejectedBeadKey]string, len(keys))
	agentIDs := make([]string, 0, len(keys))
	asked := map[string]bool{}
	for _, k := range keys {
		rig, name, ok := assigneePolecat(issues[k.Bead])
		if !ok || rig != k.Rig {
			continue
		}
		agent, err := readSeatRecord(townRoot, rig, name)
		if err != nil {
			return nil, err
		}
		if agent != "" {
			fromRecord[k] = agent
			continue
		}
		id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(townRoot, rig), rig, name)
		if id == "" {
			continue
		}
		agentOf[k] = id
		if !asked[id] {
			asked[id] = true
			agentIDs = append(agentIDs, id)
		}
	}
	agents := map[string]string{}
	if len(agentIDs) > 0 {
		identity, err := b.showMany(agentIDs)
		if err != nil {
			return nil, err
		}
		for id, issue := range identity {
			if issue == nil {
				continue
			}
			agents[id] = strings.TrimSpace(beads.ParseAgentFields(issue.Description).Agent)
		}
	}
	out := make(map[rejectedBeadKey]rejectedBeadFields, len(keys))
	for _, k := range keys {
		issue := issues[k.Bead]
		if issue == nil {
			continue
		}
		priority := issue.Priority
		agent, recorded := fromRecord[k]
		if !recorded {
			agent = agents[agentOf[k]]
		}
		f := rejectedBeadFields{Priority: &priority, Agent: agent}
		if points, ok := storypoints.EstimateOf(issue.Labels); ok {
			f.SPEstimate = &points
		}
		out[k] = f
	}
	return out, nil
}

// assigneePolecat reads the rig and polecat name a bead's assignee names,
// "<rig>/polecats/<name>". Any other shape names no polecat, so it yields no
// identity bead.
func assigneePolecat(issue *beads.Issue) (rig, name string, ok bool) {
	if issue == nil {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSpace(issue.Assignee), "/")
	if len(parts) != 3 || parts[1] != "polecats" || parts[0] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[0], parts[2], true
}

// submittedBy names the actor of a bead's newest "Submitted for landing"
// comment, the builder a landing on the reserved ops branch shows: the comment
// is gt done's own record of who submitted the bead (gt-6ua0sn). A successful
// read names "" when the comments name no submission, which the page draws as
// an operator landing; a read that fails names submitterUnknown, so an
// unreadable source is never drawn as the operator's own (gt-f1fc2f).
//
// A successful answer is reused for tailSubmitterTTL, because the dashboard
// asks it on every poll and each ask is a bd comments subprocess; a failed
// read is not cached, so the next ask retries it.
func (b *tailBeads) submittedBy(rig, id string) string {
	// The id reaches bd's argv, so it is checked before it can: an id shaped
	// like a flag would choose bd's behavior instead of naming a bead
	// (gt-ecfaa).
	if b == nil || b.comments == nil || !beads.IsBeadIDToken(id) {
		return ""
	}
	b.mu.Lock()
	if cached, ok := b.submitters[id]; ok && b.now().Sub(cached.at) < tailSubmitterTTL {
		b.mu.Unlock()
		return cached.actor
	}
	b.mu.Unlock()

	comments, err := b.comments(rig, id)
	if err != nil {
		return submitterUnknown
	}
	actor := ""
	for i := len(comments) - 1; i >= 0; i-- {
		if submissionCommentRE.MatchString(strings.TrimSpace(comments[i].Text)) {
			actor = strings.TrimSpace(comments[i].Author)
			break
		}
	}
	b.mu.Lock()
	b.rememberSubmitter(id, actor)
	b.mu.Unlock()
	return actor
}

// rememberSubmitter stores one successfully read submitter answer, dropping
// expired answers and then the oldest one when the cache is full. Caller holds
// b.mu.
func (b *tailBeads) rememberSubmitter(id, actor string) {
	for key, cached := range b.submitters {
		if b.now().Sub(cached.at) >= tailSubmitterTTL {
			delete(b.submitters, key)
		}
	}
	if _, ok := b.submitters[id]; !ok && len(b.submitters) >= tailSubmitterCacheSize {
		oldest := ""
		var at time.Time
		for key, cached := range b.submitters {
			if oldest == "" || cached.at.Before(at) {
				oldest, at = key, cached.at
			}
		}
		delete(b.submitters, oldest)
	}
	b.submitters[id] = tailSubmitter{at: b.now(), actor: actor}
}

// cache stores one successfully read title, evicting the least recently used
// id when the cache is full so a long-lived reader keeps taking new titles.
// Caller holds b.mu.
func (b *tailBeads) cache(id, title string) {
	if _, ok := b.titles[id]; !ok && len(b.titles) >= b.max {
		oldest := ""
		for key := range b.titles {
			if oldest == "" || b.used[key] < b.used[oldest] {
				oldest = key
			}
		}
		if oldest != "" {
			delete(b.titles, oldest)
			delete(b.used, oldest)
		}
	}
	b.clock++
	b.titles[id] = title
	b.used[id] = b.clock
}

// lineTitle is the title an events line carries, "" for a line that names no
// bead the reader needs to recognize.
func (b *tailBeads) lineTitle(l tailLine) string {
	id, ok := tailTitleBeadID(l)
	if !ok || l.Deleted {
		return ""
	}
	return b.title(l.Rig, id)
}

// tailTitleBeadID reads the bead a title belongs to off an events line, and
// whether the line is one a title is appended to: a create, a close, a
// dependency, or an update that moved the bead's status. The line's text is
// "<op> <id> [status=<s>] [actor=<a>] seq=<n>".
func tailTitleBeadID(l tailLine) (string, bool) {
	if l.Kind != tailKindEvents || l.Verdict != "" {
		return "", false
	}
	f := strings.Fields(l.Text)
	if len(f) < 2 {
		return "", false
	}
	switch f[0] {
	case "create", "close", "dep_add":
		return f[1], true
	case "update":
		for _, field := range f[2:] {
			if strings.HasPrefix(field, "status=") {
				return f[1], true
			}
		}
	}
	return "", false
}

// tailStore is the slice of one rig's bead store the tail reader uses. The
// production store is *beads.Beads; a test drives the same reads with a fake.
type tailStore interface {
	Show(id string) (*beads.Issue, error)
	ShowMultiple(ids []string) (map[string]*beads.Issue, error)
	Comments(id string) ([]beads.Comment, error)
	ReadCostSamples(ctx context.Context, kind string, since time.Time, limit int) ([]beads.Sample, error)
}

// tailTownRig names the town's own store in the reader's opener: the database
// whose samples table holds the cost rows gt usage sample appends to.
const tailTownRig = "hq"

// newTailBeadsFromStore builds the reader over one store opener. A title and a
// landing's submitter are asked of the same store, so the opener's own cache
// opens a rig's store once for both.
func newTailBeadsFromStore(open func(rig string) (tailStore, error), max int) *tailBeads {
	b := newTailBeads(func(rig, id string) (*beads.Issue, error) {
		s, err := open(rig)
		if err != nil {
			return nil, err
		}
		return s.Show(id)
	}, max)
	b.comments = func(rig, id string) ([]beads.Comment, error) {
		s, err := open(rig)
		if err != nil {
			return nil, err
		}
		return s.Comments(id)
	}
	b.samples = func(kind string, since time.Time, limit int) ([]beads.Sample, error) {
		s, err := open(tailTownRig)
		if err != nil {
			return nil, err
		}
		return s.ReadCostSamples(context.Background(), kind, since, limit)
	}
	b.showMany = func(ids []string) (map[string]*beads.Issue, error) {
		// bd show routes each id to the store that owns it, so the town's
		// store answers for a bead in any rig (see openTailBeads).
		s, err := open(tailTownRig)
		if err != nil {
			return nil, err
		}
		return s.ShowMultiple(ids)
	}
	return b
}

// costSamples reads the town's cost sample rows of kind, newest first, through
// the store this reader already opens (gt-hutsr6). A reader with no opener
// reports that, never an empty series, which would read as a town with no rows.
func (b *tailBeads) costSamples(kind string, since time.Time, limit int) ([]beads.Sample, error) {
	if b == nil || b.samples == nil {
		return nil, fmt.Errorf("no beads store is open to read %s rows from", kind)
	}
	return b.samples(kind, since, limit)
}

// openTailBeads is the production tailBeads.show: the store that owns a rig's
// beads, opened once per rig. The store is read with bd show, which routes by
// issue id, so one store answers for any bead the monitor asks about. max is
// the title bound the reader keeps.
func openTailBeads(townRoot string, max int) *tailBeads {
	var mu sync.Mutex
	stores := map[string]tailStore{}
	open := func(rig string) (tailStore, error) {
		mu.Lock()
		defer mu.Unlock()
		if s, ok := stores[rig]; ok {
			return s, nil
		}
		dir := doltserver.FindRigBeadsDir(townRoot, rig)
		if dir == "" {
			return nil, fmt.Errorf("no beads directory for %s", rig)
		}
		s := beads.NewWithBeadsDir(townRoot, dir)
		stores[rig] = s
		return s, nil
	}
	return newTailBeadsFromStore(open, max)
}

// openDashboardBeads is the dashboard's reader: openTailBeads bounded at
// dashboardTitleCacheSize, so the landings page keeps every title it reads.
func openDashboardBeads(townRoot string) *tailBeads {
	return openTailBeads(townRoot, dashboardTitleCacheSize)
}

func (o *tailOnce) first(msg string) bool {
	if msg == o.last {
		return false
	}
	o.last = msg
	return true
}

func (o *tailOnce) clear() { o.last = "" }

// landingsSource tails one rig's landings file.
type landingsSource struct {
	rig    string
	reader *landings.Reader
	cutoff time.Time
	now    func() time.Time

	started bool
	failed  tailOnce
}

func (s *landingsSource) Poll() []tailLine {
	now := s.now()
	backlog := !s.started
	recs, bad, err := s.reader.ReadNew()
	if err != nil {
		// started stays false: the retry is still a backlog read, cut at the
		// cutoff.
		if s.failed.first(err.Error()) {
			return []tailLine{{At: now, Rig: s.rig, Kind: tailKindLandings, Text: "read failed: " + err.Error()}}
		}
		return nil
	}
	s.started = true
	s.failed.clear()
	var out []tailLine
	// A line that is not a record is counted, never echoed: the stream must
	// not republish whatever text ended up in the file. It has no timestamp
	// to cut at, so on the backlog read it is not printed as if it were
	// current. The count still goes out, at the moment of the read: a file
	// the operator cannot fully read is a fact about the file, and dropping
	// it silently hides the damage for the rest of the run.
	var unreadable int
	for _, b := range bad {
		if backlog {
			unreadable++
			continue
		}
		out = append(out, tailLine{At: now, Rig: s.rig, Kind: tailKindLandings, Text: fmt.Sprintf("unreadable landings line (%d bytes)", len(b))})
	}
	if unreadable > 0 {
		out = append(out, tailLine{At: now, Rig: s.rig, Kind: tailKindLandings, Text: fmt.Sprintf("skipped %d unreadable landings line(s) in backlog", unreadable)})
	}
	for _, r := range recs {
		at := r.LandedAt
		if backlog && !at.IsZero() && at.Before(s.cutoff) {
			continue
		}
		if at.IsZero() {
			at = now
		}
		text := fmt.Sprintf("landed %s %s -> %s commit=%s patch=%s gate=%s om=%s/%.2f route=%s",
			orDash(r.Bead), orDash(r.Branch), orDash(r.Target), orDash(shortHash(r.LandedCommit)), orDash(shortHash(r.PatchID)),
			orDash(r.GateResult), orDash(r.OMVerdict), r.OMScore, orDash(r.Route))
		out = append(out, tailLine{At: at, Rig: s.rig, Kind: tailKindLandings, Text: text})
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// tailWatchAlert is one line of a watch feed file: the alerts.jsonl schema
// (gt-z2pdg) that the operator's monitor scripts write and the daemon's
// attention transitions (internal/attention) reuse. Unknown keys are ignored,
// so an attention line's key and state fields need no handling here.
type tailWatchAlert struct {
	TS       time.Time `json:"ts"`
	Class    string    `json:"class"`
	Severity string    `json:"severity"`
	Text     string    `json:"text"`
}

// tailWatchSeverityClass is the class a watch line is drawn in: the schema's
// low and medium are yellow, high is red. false is a severity the schema does
// not name, which makes the line unreadable rather than drawable.
func tailWatchSeverityClass(severity string) (tailClass, bool) {
	switch strings.TrimSpace(severity) {
	case string(attention.SeverityLow), string(attention.SeverityMedium):
		return tailClassWarning, true
	case string(attention.SeverityHigh):
		return tailClassFailure, true
	}
	return tailClassPlain, false
}

// tailWatchText is an alert's line: the class names what kind of condition it
// is, the text says it. A line missing either prints the other alone.
func tailWatchText(a tailWatchAlert) string {
	text, class := strings.TrimSpace(a.Text), strings.TrimSpace(a.Class)
	switch {
	case class == "":
		return text
	case text == "":
		return class
	}
	return class + ": " + text
}

// parseTailWatchLine reads one line as an alert. A line is unreadable when it
// is not JSON, carries no timestamp, or names a severity the schema does not:
// none of those can be drawn, and guessing a color would misreport them.
func parseTailWatchLine(line []byte) (tailWatchAlert, bool) {
	var a tailWatchAlert
	if err := json.Unmarshal(line, &a); err != nil {
		return a, false
	}
	if a.TS.IsZero() {
		return a, false
	}
	if _, ok := tailWatchSeverityClass(a.Severity); !ok {
		return a, false
	}
	return a, true
}

// tailWatchFile tails one watch feed file by byte offset. Each read returns the
// complete lines appended since the previous one; a trailing line with no
// newline yet is left for the next read, so a writer's half-written line is
// never reported as a bad one. A missing file has no alerts and is not an
// error. A file that shrank or was replaced — its writer rotates it at 1 MB —
// is read again from its start.
type tailWatchFile struct {
	path string
	name string // the base name, which is how a note names the file

	// failed is this file's own last failure. One per file, because the two
	// files fail for their own reasons: a shared record makes two failing
	// files overwrite each other's message and reprint on every poll.
	failed tailOnce
	// offset and info are the previous read's end and the file it ended in,
	// so a replaced file is recognized rather than read as a longer one.
	offset int64
	info   os.FileInfo
}

func newTailWatchFile(path string) *tailWatchFile {
	return &tailWatchFile{path: path, name: filepath.Base(path)}
}

// tailWatchItem is one complete line of a watch file, in file order: an alert
// the stream prints, or the bytes of a line that is not one. The two travel
// together so a skipped-line note prints where its line was.
type tailWatchItem struct {
	Alert tailWatchAlert
	Bad   string // the line itself, when it is not an alert
}

// readNew returns the complete lines appended since the last read.
func (f *tailWatchFile) readNew() (items []tailWatchItem, err error) {
	file, err := os.Open(f.path)
	if errors.Is(err, os.ErrNotExist) {
		f.offset, f.info = 0, nil
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", f.name, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("checking %s: %w", f.name, err)
	}
	if f.info != nil && (!os.SameFile(f.info, info) || info.Size() < f.offset) {
		f.offset = 0
	}
	f.info = info
	if info.Size() == f.offset {
		return nil, nil
	}
	if _, err := file.Seek(f.offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seeking %s: %w", f.name, err)
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()-f.offset))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", f.name, err)
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil, nil
	}
	f.offset += int64(end + 1)
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		alert, ok := parseTailWatchLine(line)
		if !ok {
			items = append(items, tailWatchItem{Bad: string(line)})
			continue
		}
		items = append(items, tailWatchItem{Alert: alert})
	}
	return items, nil
}

// tailWatchSource reads the town's watch feed: the operator monitors' alerts
// and the daemon's attention transitions. Both are one alert per line in one
// schema and both print under the tag "watch", so the operator reads them
// where they happened rather than in a second command.
type tailWatchSource struct {
	files  []*tailWatchFile
	cutoff time.Time
	now    func() time.Time

	// started is set by the first poll that read every file, so a first poll
	// that failed is retried as a backlog read cut at the cutoff.
	started bool
	// backlogUnreadable carries the bad-line count across polls: a failing
	// sibling holds the backlog open, while the files that did read have
	// already advanced past their bad lines and will not offer them again.
	backlogUnreadable int
}

// newTailWatchSource is the production watch source: the two files, in the
// order their lines print when their times tie.
func newTailWatchSource(townRoot string, cutoff time.Time, now func() time.Time) *tailWatchSource {
	return &tailWatchSource{
		files: []*tailWatchFile{
			newTailWatchFile(filepath.Join(constants.TownRuntimePath(townRoot), "watch", "alerts.jsonl")),
			newTailWatchFile(attention.EventsPath(townRoot)),
		},
		cutoff: cutoff,
		now:    now,
	}
}

// newTailWatchAttentionSource is the watch source over the daemon's attention
// transitions alone, dropping the first of newTailWatchSource's pair: the
// monitors' stale alerts file, which gt tail keeps (gt-d9djvn).
func newTailWatchAttentionSource(townRoot string, cutoff time.Time, now func() time.Time) *tailWatchSource {
	s := newTailWatchSource(townRoot, cutoff, now)
	s.files = s.files[1:]
	return s
}

func (s *tailWatchSource) line(at time.Time, format string, args ...any) tailLine {
	return tailLine{At: at, Rig: tailKindWatch, Kind: tailKindWatch, Text: fmt.Sprintf(format, args...)}
}

func (s *tailWatchSource) Poll() []tailLine {
	now := s.now()
	backlog := !s.started
	var out []tailLine
	read := true
	// A line that is not an alert has no timestamp to cut at, so on the
	// backlog read it is left out with the rest of the history --since
	// excludes. It is counted, never echoed: the stream must not republish
	// whatever text ended up in the file, but a file the operator cannot fully
	// read must not look clean for the rest of the run either.
	for _, f := range s.files {
		items, err := f.readNew()
		if err != nil {
			read = false
			if f.failed.first(err.Error()) {
				out = append(out, s.line(now, "cannot read %s: %v", f.name, err))
			}
			continue
		}
		f.failed.clear()
		for _, item := range items {
			if item.Bad != "" {
				if backlog {
					s.backlogUnreadable++
					continue
				}
				out = append(out, s.line(now, "skipped unreadable watch line in %s (%d bytes)", f.name, len(item.Bad)))
				continue
			}
			if backlog && item.Alert.TS.Before(s.cutoff) {
				continue
			}
			class, _ := tailWatchSeverityClass(item.Alert.Severity)
			out = append(out, tailLine{At: item.Alert.TS, Rig: tailKindWatch, Kind: tailKindWatch, Class: class, Text: tailWatchText(item.Alert)})
		}
	}
	// Only the poll that completes the backlog reports the count: a file that
	// failed keeps started false, so reporting on that poll would repeat the
	// same lines every tick until the read recovers.
	if read {
		if s.backlogUnreadable > 0 {
			out = append(out, s.line(now, "skipped %d unreadable watch line(s) in backlog", s.backlogUnreadable))
			s.backlogUnreadable = 0
		}
		s.started = true
	}
	return out
}

// tailSummaryMaxSeats bounds the polecat:bead pairs the summary line lists;
// the rest are counted, not named.
const tailSummaryMaxSeats = 6

// tailSummarySpendFresh is how old the DeepSeek spend reading may be and still
// be reported. An older one describes a rate that has stopped being measured,
// so the field drops out rather than reporting it as current.
const tailSummarySpendFresh = 15 * time.Minute

// tailSummaryFresh is how often gt tail -f may reprint the summary line, even
// when one of its fields moved. The line is a state line, not an event: what
// the operator reads it for is the change, and a line that reprints every poll
// is the noise this bead exists to remove.
const tailSummaryFresh = 5 * time.Minute

// tailSummaryFields is the town state the summary line reports. Each part is
// optional: a part that could not be read is left out of the line rather than
// reported as zero, so a store that is down does not read as an idle town.
type tailSummaryFields struct {
	Seats        []string // "<rig>/<polecat>:<bead>", sorted
	SeatsUsed    int
	SeatsCap     int
	HasSeats     bool
	ReadyToLand  int
	HasReady     bool
	MainTip      string // origin/main's short sha
	InstalledGT  string // the running binary's short sha
	Behind       int
	HasMain      bool
	Escalations  int
	HasEscalate  bool
	SpendPerHour float64
	HasSpend     bool
	// HasDeploy and Deploy are the speed the town is shipping at, read off
	// the dispatch-to-deploy tracker. They are absent until a landing is
	// tracked: a town with no landings has no median to report.
	HasDeploy bool
	Deploy    tailDeploySummary
}

// line is the one dim line the summary prints, "" when no field could be
// read. The deploy fields lead: the line is truncated to the terminal's
// width, and the median is the town's headline number, so a narrow terminal
// must not cut it off the end.
func (f tailSummaryFields) line() string {
	parts := tailDeploySummaryParts(f)
	if f.HasSeats {
		seats := fmt.Sprintf("seats %d", f.SeatsUsed)
		if f.SeatsCap > 0 {
			seats = fmt.Sprintf("seats %d/%d", f.SeatsUsed, f.SeatsCap)
		}
		if len(f.Seats) > 0 {
			shown := f.Seats
			more := ""
			if len(shown) > tailSummaryMaxSeats {
				more = fmt.Sprintf(", +%d more", len(shown)-tailSummaryMaxSeats)
				shown = shown[:tailSummaryMaxSeats]
			}
			seats += " [" + strings.Join(shown, ", ") + more + "]"
		}
		parts = append(parts, seats)
	}
	if f.HasReady {
		parts = append(parts, fmt.Sprintf("ready %d", f.ReadyToLand))
	}
	if f.HasMain {
		main := fmt.Sprintf("main %s vs gt %s", f.MainTip, f.InstalledGT)
		if f.Behind > 0 {
			main += fmt.Sprintf(" (+%d behind)", f.Behind)
		}
		parts = append(parts, main)
	}
	if f.HasEscalate {
		parts = append(parts, fmt.Sprintf("escalations %d", f.Escalations))
	}
	if f.HasSpend {
		parts = append(parts, fmt.Sprintf("DeepSeek $%.2f/h", f.SpendPerHour))
	}
	if len(parts) == 0 {
		return ""
	}
	return tailSummaryIcon + " " + strings.Join(parts, tailSummarySep)
}

// tailDeploySummaryParts is the shipping-speed half of the summary line: the
// median dispatched-to-deployed minutes over the beads that landed in the
// last hour, and the landed beads still waiting for a deploy.
func tailDeploySummaryParts(f tailSummaryFields) []string {
	if !f.HasDeploy {
		return nil
	}
	var parts []string
	if f.Deploy.HasMedian {
		parts = append(parts, fmt.Sprintf("dispatch→deploy %s median (%d)",
			tailDeployMinutesOf(f.Deploy.MedianMin), f.Deploy.MedianBeads))
	}
	waiting := fmt.Sprintf("waiting %d", f.Deploy.Waiting)
	if f.Deploy.Waiting > 0 && f.Deploy.HasOldest {
		waiting += " (oldest " + report.Age(f.Deploy.OldestWaiting) + ")"
	}
	return append(parts, waiting)
}

// tailSummaryIcon leads the summary line, and tailSummarySep joins its fields.
const (
	tailSummaryIcon = "📊"
	tailSummarySep  = " · "
)

// readTailSummary reads the town's live state for the summary line. Every part
// is optional and every failure is silence: the line reports what it could
// read. It only reads — no bd write, no fetch, no reservation cleanup.
func readTailSummary(townRoot string, deploys *tailDeploys, why *dashWhyLog) tailSummaryFields {
	var f tailSummaryFields
	if seats, cap, pairs, err := tailSeatPicture(townRoot); err == nil {
		f.HasSeats, f.SeatsUsed, f.SeatsCap, f.Seats = true, seats, cap, pairs
	}
	if n, err := tailReadyToLand(townRoot); err == nil {
		f.HasReady, f.ReadyToLand = true, n
	}
	if tip, installed, behind, err := tailMainPicture(townRoot, why); err == nil {
		f.HasMain, f.MainTip, f.InstalledGT, f.Behind = true, tip, installed, behind
	}
	if n, err := tailOpenEscalations(townRoot); err == nil {
		f.HasEscalate, f.Escalations = true, n
	}
	if perHour, at, err := tailSpend(townRoot); err == nil && !at.IsZero() {
		f.HasSpend, f.SpendPerHour = true, perHour
	}
	// The tracker is in-memory, so the deploy reading costs nothing here; it
	// is absent only until the first landing reaches it.
	if s := deploys.snapshot(); s.Landed > 0 {
		f.HasDeploy, f.Deploy = true, s
	}
	return f
}

// tailSeatPicture counts the town's polecat seats in use and its cap, and names
// the work each one holds. A seat is in use when its intent record names a
// hooked bead. A record that is silent names no hook, so such a seat is not
// counted and not paired: the town's records name no work for it, and the agent
// bead is never asked. The cap is the scheduler's, and 0 when the town runs
// uncapped.
//
// A rig whose polecat directory cannot be read is an error, not a skip:
// counting it as zero would make an unreadable rig read as an idle town,
// which is the one report the field exists to prevent.
func tailSeatPicture(townRoot string) (used, cap int, pairs []string, err error) {
	return tailSeatPictureReading(townRoot, nil)
}

// tailSeatPictureReading is tailSeatPicture with the seat read replaced; nil is
// townSeatAgentFields. Each seat is read once for its hook and other fields with
// nil bead fields, and a failed read is an error naming the seat.
func tailSeatPictureReading(townRoot string, seatRead seatFieldsReader) (used, cap int, pairs []string, err error) {
	if seatRead == nil {
		seatRead = townSeatAgentFields
	}
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, rigName := range rigs {
		rigPath := filepath.Join(townRoot, rigName)
		names, err := listPolecatDirectoryNames(rigPath)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("polecat directory of %s: %w", rigName, err)
		}
		if len(names) == 0 {
			continue
		}
		fieldsBySeat := make(map[string]*beads.AgentFields, len(names))
		for _, name := range names {
			fields, err := seatRead(townRoot, rigName, name, nil)
			if err != nil {
				return 0, 0, nil, fmt.Errorf("seat %s/polecats/%s: %w", rigName, name, err)
			}
			fieldsBySeat[name] = fields
		}
		hooks := polecatHookBeads(names, func(name string) *beads.AgentFields {
			return fieldsBySeat[name]
		})
		for name, bead := range hooks {
			used++
			pairs = append(pairs, fmt.Sprintf("%s/%s:%s", rigName, name, bead))
		}
	}
	sort.Strings(pairs)
	max, err := configuredSchedulerMaxPolecats(townRoot)
	if err != nil {
		return 0, 0, nil, err
	}
	if max < 0 {
		// The scheduler answers -1 for "no cap configured"; a town that runs
		// uncapped is not a town with a cap of minus one.
		max = 0
	}
	return used, max, pairs, nil
}

// tailReadyToLand counts the beads waiting to land. The label lives on the
// work bead in the rig that owns it, so every store is asked.
func tailReadyToLand(townRoot string) (int, error) {
	stores := []string{"hq"}
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return 0, err
	}
	stores = append(stores, rigs...)
	total := 0
	for _, store := range stores {
		dir := doltserver.FindRigBeadsDir(townRoot, store)
		if dir == "" {
			continue
		}
		issues, err := beads.NewWithBeadsDir(townRoot, dir).List(beads.ListOptions{
			Label: land.LabelReadyToLand, Priority: -1,
		})
		if err != nil {
			return 0, err
		}
		for _, issue := range issues {
			if beads.HasLabel(issue, land.LabelReadyToLand) && beads.IssueStatus(issue.Status).IsActionable() {
				total++
			}
		}
	}
	return total, nil
}

// tailMainPicture is main against the binary running this stream: the two
// short shas and how many commits the binary is behind. It reads the local
// refs only — the summary line must not put a fetch in front of the operator
// every five minutes. why logs which repository answered; nil logs nothing.
func tailMainPicture(townRoot string, why *dashWhyLog) (tip, installed string, behind int, err error) {
	return tailMainPictureIn(townRoot, version.BuildCommit(), why, os.Stat, version.CheckStaleBinaryOf)
}

// tailMainPictureIn is tailMainPicture for the binary built from binary, with
// the filesystem look and the staleness check injected. The check is asked about
// the repository tailDeployRepo picks.
func tailMainPictureIn(townRoot, binary string, why *dashWhyLog, stat func(string) (fs.FileInfo, error), check func(repo, binary string) *version.StaleBinaryInfo) (tip, installed string, behind int, err error) {
	repo, fellBack, err := tailDeployRepo(townRoot, stat)
	why.note(dashDeployReadSource, dashWhy(err))
	if err != nil {
		return "", "", 0, err
	}
	why.deployRepo(fellBack)
	info := check(repo, binary)
	if info == nil || info.Error != nil || info.Skipped {
		err = fmt.Errorf("staleness of the installed gt is unknown: %s", staleReason(info))
		why.note(dashMainPictureSource, dashWhy(err))
		return "", "", 0, err
	}
	if info.BinaryCommit == "" || info.RepoCommit == "" {
		err = fmt.Errorf("commit of the installed gt or of %s is unknown", info.CompareRef)
		why.note(dashMainPictureSource, dashWhy(err))
		return "", "", 0, err
	}
	why.note(dashMainPictureSource, dashWhy(nil))
	return version.ShortCommit(info.RepoCommit), version.ShortCommit(info.BinaryCommit), info.CommitsBehind, nil
}

// staleReason names why the staleness check gave no answer.
func staleReason(info *version.StaleBinaryInfo) string {
	switch {
	case info == nil:
		return "the check gave no answer"
	case info.Error != nil:
		return info.Error.Error()
	case info.SkipReason != "":
		return info.SkipReason
	}
	return "the check was skipped"
}

// tailOpenEscalations counts the town's open escalations, both bead planes,
// minus the mail carriers that delivered them.
func tailOpenEscalations(townRoot string) (int, error) {
	issues, err := beads.ListEscalationsAcrossRigs(beads.New(beads.ResolveBeadsDir(townRoot)))
	if err != nil {
		return 0, err
	}
	return len(issues), nil
}

// tailSpend reads the DeepSeek spend rate: <town>/.runtime/watch/spend.json
// is {"ts", "per_hour", "balance"}, written by the daemon's deepseek_balance
// patrol and the gt dashboard spend read. A file older than
// tailSummarySpendFresh reports nothing.
func tailSpend(townRoot string) (perHour float64, at time.Time, err error) {
	path := filepath.Join(constants.TownRuntimePath(townRoot), "watch", "spend.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, time.Time{}, err
	}
	var f struct {
		TS      time.Time `json:"ts"`
		PerHour float64   `json:"per_hour"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return 0, time.Time{}, err
	}
	if f.TS.IsZero() {
		return 0, time.Time{}, fmt.Errorf("spend.json carries no timestamp")
	}
	if time.Since(f.TS) > tailSummarySpendFresh {
		return 0, time.Time{}, fmt.Errorf("spend.json is %s old", time.Since(f.TS).Round(time.Second))
	}
	return f.PerHour, f.TS, nil
}

// tailRigs labels a daemon.log line with the rig it belongs to. The town's
// routes.jsonl is the table — the same one bd routes a bead by — so a bead's
// prefix resolves through the existing routing helper rather than a second
// list. A line the table cannot place stays "town": the daemon's own town-wide
// lines, and a bead whose prefix has no route.
type tailRigs struct {
	prefix map[string]string // "gt-" -> "gastown"
	names  map[string]bool   // every rig in the table
}

// loadTailRigs reads the town's routes. A missing or unreadable routes file
// yields a table that places nothing, so every line stays town.
func loadTailRigs(townRoot string) *tailRigs {
	r := &tailRigs{prefix: map[string]string{}, names: map[string]bool{}}
	routes, err := beads.LoadRoutes(filepath.Join(townRoot, ".beads"))
	if err != nil {
		return r
	}
	for _, route := range routes {
		rig := strings.SplitN(route.Path, "/", 2)[0]
		// A "." path is the town store, which the daemon labels "town".
		if rig == "" || rig == "." {
			continue
		}
		r.prefix[route.Prefix] = rig
		r.names[rig] = true
	}
	return r
}

// line returns the rig a daemon.log line belongs to, or "town" for the town's
// own lines. A nil table (a source built without one) places nothing.
//
// A per-rig component names its rig first — "patrol_scan: gastown: checked 8
// polecat(s)", "landing_worker: om: pass: 1 landed" — so the leading
// "<component>: " is read off and the token after it looked up in the table.
// The component is no list to keep: what makes a line per-rig is that its
// second token is a rig the town routes to, and a town-wide line of any
// component ("jsonl_git_backup: not due: last run 5m0s ago") stays "town".
// A "[land] <bead>: ..." line names no rig at all: it carries only the bead,
// so its rig comes from the bead's prefix. Everything else the daemon logs —
// enabled, upgrade-restart, townhealth, dispatcher ticks — is town-wide.
func (r *tailRigs) line(text string) string {
	if r == nil {
		return "town"
	}
	rest := text
	if _, after, ok := strings.Cut(text, ": "); ok {
		rest = after
	}
	if rig := r.leadingRig(rest); rig != "" {
		return rig
	}
	if rest, ok := strings.CutPrefix(rest, "[land] "); ok {
		if bead, _, ok := strings.Cut(rest, ":"); ok {
			return r.bead(bead)
		}
	}
	return "town"
}

// leadingRig returns the rig when text opens with "<rig>: ", naming one the
// table knows, and "" otherwise. Membership is the test, not the shape: the
// town-wide "tier_sweep: WARNING: ..." opens with a token that is not a rig.
func (r *tailRigs) leadingRig(text string) string {
	name, _, ok := strings.Cut(text, ": ")
	if !ok || !r.names[name] {
		return ""
	}
	return name
}

// bead returns the rig a bead id routes to, or "town" when no route claims its
// prefix.
func (r *tailRigs) bead(id string) string {
	if rig := r.prefix[beads.ExtractPrefix(id)]; rig != "" {
		return rig
	}
	return "town"
}

// daemonSource tails ~/gt/daemon/daemon.log by byte offset. The first poll
// also reads the rotated backups that can hold lines after the cutoff. A
// line with no timestamp belongs to the previous timestamped line.
type daemonSource struct {
	dir       string
	cutoff    time.Time
	loc       *time.Location
	now       func() time.Time
	rigFilter *regexp.Regexp // nil = every line
	// rigName is the rig rigFilter selects. A line that belongs to it without
	// naming it — "[land] gt-x: ..." names its bead — is kept too, so --rig
	// shows the rig's landing lines, not just the ones that spell it.
	rigName string
	// rigs labels a line with the rig it belongs to; nil leaves every line
	// "town".
	rigs *tailRigs

	// started is set by the first successful daemon.log read; until then
	// every line is cut at the cutoff. backupsRead keeps a retried first
	// read from printing the backups twice.
	started     bool
	backupsRead bool
	offset      int64
	info        os.FileInfo
	parser      *daemonlog.Parser
	failed      tailOnce
}

// tailRigFilter matches a line naming rig as a whole word: "gastown" in
// "(from gastown)" and "gastown/jade", not in "gastownish" or "gastown-x". A
// daemonSource applies it together with the line's own rig, so a line that
// belongs to the rig without naming it ("[land] gt-x: ...") is kept too.
func tailRigFilter(rig string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(rig) + `($|[^A-Za-z0-9_.-])`)
}

func (s *daemonSource) line(at time.Time, text string) tailLine {
	return tailLine{At: at, Rig: "town", Kind: tailKindDaemon, Text: text}
}

// rigOf is the rig a daemon.log line belongs to, "town" for the town's own.
func (s *daemonSource) rigOf(text string) string {
	return s.rigs.line(text)
}

// keeps reports whether a --rig run shows this line: the line names the rig,
// or the rig is the one it belongs to.
func (s *daemonSource) keeps(text string) bool {
	return s.rigFilter == nil || s.rigFilter.MatchString(text) || s.rigOf(text) == s.rigName
}

func (s *daemonSource) Poll() []tailLine {
	now := s.now()
	var out []tailLine
	backlog := !s.started
	emit := func(raw string) {
		at, text := s.parse(raw)
		if backlog && (at.IsZero() || at.Before(s.cutoff)) {
			return
		}
		if at.IsZero() {
			at = now
		}
		if !s.keeps(text) {
			return
		}
		out = append(out, tailLine{At: at, Rig: s.rigOf(text), Kind: tailKindDaemon, Text: text})
	}
	if !s.backupsRead {
		s.backupsRead = true
		for _, b := range daemonlog.Backups(s.dir, s.cutoff) {
			if err := daemonlog.ReadBackup(b, emit); err != nil {
				out = append(out, s.line(now, "cannot read "+filepath.Base(b)+": "+err.Error()))
			}
		}
	}
	if note, err := s.readCurrent(emit); err != nil {
		if s.failed.first(err.Error()) {
			out = append(out, s.line(now, "cannot read daemon.log: "+err.Error()))
		}
	} else {
		s.started = true
		s.failed.clear()
		if note != "" {
			// The notice goes before the new file's lines.
			out = append([]tailLine{s.line(now, note)}, out...)
		}
	}
	return out
}

// parse splits a daemon.log line into its time and text. A line without the
// stamp keeps its whole text and the previous line's time.
func (s *daemonSource) parse(raw string) (time.Time, string) {
	if s.parser == nil {
		s.parser = &daemonlog.Parser{Loc: s.loc}
	}
	return s.parser.Parse(raw)
}

// readCurrent reads daemon.log's complete lines past the offset. A file that
// was replaced (lumberjack renamed it to a backup) or shrank is read from
// its start, and note says so. Lines the old file gained between the last
// poll and the rename are not read: they are in the newest backup.
func (s *daemonSource) readCurrent(emit func(string)) (note string, err error) {
	f, err := os.Open(filepath.Join(s.dir, "daemon.log"))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if s.info != nil && (!os.SameFile(s.info, info) || info.Size() < s.offset) {
		s.offset = 0
		note = "daemon.log was rotated; reading the new file from its start"
	}
	s.info = info
	if _, err := f.Seek(s.offset, io.SeekStart); err != nil {
		return note, err
	}
	br := bufio.NewReader(io.LimitReader(f, info.Size()-s.offset))
	for {
		line, err := br.ReadString('\n')
		if err == io.EOF {
			// A line with no newline yet is still being written: leave it.
			return note, nil
		}
		if err != nil {
			return note, err
		}
		s.offset += int64(len(line))
		emit(strings.TrimRight(line, "\r\n"))
	}
}

// --- dispatched to deployed ---

// tailDeployWindow is how far back the deploy tracker reads the daemon log:
// at least an hour, so the summary's rolling median sees the hour it names
// even when --since is shorter.
const tailDeployWindow = time.Hour

// tailDeployGitTimeout bounds one ancestry check. The check is a local git
// call, so a hang means the source checkout is on a stuck mount; the bead
// stays waiting rather than stalling the stream.
const tailDeployGitTimeout = 10 * time.Second

// The daemon log's dispatch-to-deploy facts, each read off lines the source
// already parses. The landed line comes in two wordings — the landing worker's
// own "landed <sha> on origin/main" and its repair of a bead already on main,
// "already landed as <sha>" — and both name the same landing.
var (
	tailDeployDispatchRe = regexp.MustCompile(`spec_dispatch: dispatched: (\S+): slung`)
	tailDeployMergeRe    = regexp.MustCompile(`\[land\] (\S+): merged `)
	tailDeployLandedRe   = regexp.MustCompile(`\[land\] (\S+): (?:already )?landed (?:as )?([0-9a-f]{7,40})`)
	// A restart names the commit it installed in one of two lines: the upgrade
	// restart's "covers marker" line, or the daemon's start line. Every start
	// writes the start line, so a pod image roll, which writes no restart line,
	// still ships the landings its build carries (gt-6qc3nw.17).
	tailDeployRestartRe   = regexp.MustCompile(`(?:upgrade-restart: running (\S+) covers marker|daemon-start: running (\S+))`)
	tailDeployBuildFreeRe = regexp.MustCompile(`deploy pair check: (\S+): green/([0-9a-f]{12}) changes no build path`)
)

// tailAncestry answers whether commit is an ancestor of of. ok is false when
// the question cannot be answered — a git error — and the caller then leaves
// the bead waiting rather than counting it deployed.
type tailAncestry func(commit, of string) (ancestor, ok bool)

// tailDeployRecord is one bead's trip, read off the daemon log. A zero time
// is a step the log has not shown.
type tailDeployRecord struct {
	bead       string
	dispatched time.Time
	merged     time.Time
	landed     time.Time
	sha        string
	deployed   time.Time
	buildFree  time.Time // a build-free green contains it: no roll is coming
}

// dispatchTime is the dispatch the tracker counts: the first line, and only
// when it came before the landing. A redispatch after a landing is the rework
// loop, not this bead's start.
func (r *tailDeployRecord) dispatchTime() time.Time {
	if r.dispatched.IsZero() || r.dispatched.After(r.landed) {
		return time.Time{}
	}
	return r.dispatched
}

// tailDeploys tracks each bead from the spec dispatcher's sling to the moment
// it is shipped. It reads the daemon log's four facts and decides deployment
// of a bead in the restart rig by ancestry: the landed commit must be an
// ancestor of the installed one, because a restart can install a binary built
// before the bead landed. Every question it cannot answer leaves the bead
// waiting.
//
// A landing in an app rig is shipped by that rig's staging deploy instead, so
// the same record is completed by the staging lookup rather than by a restart:
// the daemon restart never installs an app rig's commit (gt-lqqjj).
type tailDeploys struct {
	now      func() time.Time
	ancestor tailAncestry
	from     time.Time // the run's cutoff: no deploy line older than this

	// The town's ship definitions, unset by a tracker nobody configured —
	// gt tail, and the tests — where every landing is shipped by a restart as
	// it always was. restartRig is the rig whose commits the daemon restart
	// installs; rigOf resolves a bead to the rig that holds it; staging
	// answers what an app rig's staging workflow has done with a landing.
	restartRig string
	rigOf      func(bead string) string
	staging    tailShipStaging

	// horizon is how far back the table this tracker feeds can still show a
	// landing; the tracker reads the daemon log at least that far, so every
	// landing the table draws has a record. Zero leaves the run's own window
	// as the whole of the read, which is what gt tail's stream wants.
	horizon time.Duration

	// slung answers the events journal's dispatch clock, for a landing the
	// daemon log holds no dispatch line for: a bead slung by hand rather than
	// by the spec dispatcher (gt-04hbp5). Unset leaves the tracker reading the
	// daemon log alone, which is what gt tail's stream wants. why is where a
	// journal read that fails is traced, so an undated landing is not a dash
	// with no reason anywhere; nil records nothing.
	slung tailDispatchSlung
	why   *dashWhyLog

	mu      sync.Mutex
	records map[string]*tailDeployRecord
	order   []string // first-seen order, which for landed beads is landing order

	// firstReadInProgress hides the summary until the first daemon-log read
	// settles on one that started the source; firstReadSettled keeps it from
	// coming back. A tracker fed by observe alone never sets either (gt-cpr9eh).
	firstReadInProgress bool
	firstReadSettled    bool
}

// tailShipStaging answers what a rig's staging workflow has done with a landed
// commit. ok is false for a rig with no staging ship definition — a repository
// that could not be read, or one with no staging runs.
type tailShipStaging func(rig, commit string, landed time.Time) (dashboard.StagingShip, bool)

// tailDispatchSlung answers when the run a bead landed from was slung, read
// from the events journal: the dispatch of the run its latest run end at or
// before before closed, or of the run still open then. ok is false when the
// journal holds no such sling, and an error is a journal that cannot be read:
// the landing is then shown without a ship time, never with a guessed one, and
// the tracker's why-log keeps the reason (gt-oz9qn2).
type tailDispatchSlung func(bead string, before time.Time) (time.Time, bool, error)

// dashJournalDispatchSource keys the journal's dispatch clock in the why-log
// ("journal dispatch clock read failed: ..."), so the clock's failure dedupes
// on a line of its own rather than against another read's.
const dashJournalDispatchSource = "journal dispatch clock"

// newTailDeploys returns a tracker that reads the daemon log back to the
// run's cutoff, from the run's clock, and answers deployment with ancestor.
func newTailDeploys(now func() time.Time, ancestor tailAncestry, from time.Time) *tailDeploys {
	return &tailDeploys{now: now, ancestor: ancestor, from: from, records: map[string]*tailDeployRecord{}}
}

// setShipDefinitions gives the tracker the town's ship definitions: the rig
// whose landings the daemon restart installs, how a bead resolves to its rig,
// and the staging lookup for the app rigs. A tracker that is never given them
// ships every landing by restart, which is what gt tail and the tests want.
func (t *tailDeploys) setShipDefinitions(restartRig string, rigOf func(bead string) string, staging tailShipStaging) {
	t.restartRig, t.rigOf, t.staging = restartRig, rigOf, staging
}

// setHorizon gives the tracker how far back the table it feeds can still show
// a landing. A tracker nobody gives one reads no further back than the run's
// own window, which is what gt tail's stream — bounded by --since — wants.
func (t *tailDeploys) setHorizon(horizon time.Duration) {
	t.horizon = horizon
}

// setSlungClock gives the tracker the events journal's dispatch clock, the
// record the Polecats table dates a seat's sling from, and the why-log that
// keeps the reason a journal read failed. It is what dates a landing the daemon
// log has no dispatch line for — a bead the operator slung by hand while
// dispatch was held (gt-04hbp5). A tracker nobody gives one reads the daemon
// log alone, which is what gt tail's stream wants; a nil why records nothing.
func (t *tailDeploys) setSlungClock(slung tailDispatchSlung, why *dashWhyLog) {
	t.slung, t.why = slung, why
}

// inRestartRig reports whether a bead's landings ship when the daemon restart
// installs their commits. A tracker nobody gave ship definitions says yes to
// every bead: that is the one ship definition there was before app rigs had
// theirs, and it is also what a town whose own checkout could not be resolved
// keeps. A bead the routes table cannot place keeps it too — such a bead is
// not known to be an app rig's, and taking its ship time away would be a
// silent regression for it.
func (t *tailDeploys) inRestartRig(bead string) bool {
	if t.rigOf == nil || t.restartRig == "" {
		return true
	}
	rig := t.rigOf(bead)
	return rig == "" || rig == t.restartRig
}

// tailRestartRig names the rig whose landings the daemon restart installs: the
// rig holding the town's gt source checkout, which is the code a restart
// upgrades. A town with no checkout, or one whose checkout is not under a rig,
// names no rig, and then the tracker keeps its old reading of every landing.
func tailRestartRig(townRoot string) string {
	repo, err := version.GetRepoRootForTown(townRoot)
	if err != nil {
		return ""
	}
	// A build checkout is <town>/.runtime/build-src/<rig>, so the rig is the
	// checkout's own directory name. Any other checkout is named by its first
	// path segment under the town.
	if buildsrc.IsBuildCheckout(repo) {
		return filepath.Base(repo)
	}
	rel, err := filepath.Rel(townRoot, repo)
	if err != nil {
		return ""
	}
	rig, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if rig == "" || rig == "." || rig == ".." {
		return ""
	}
	return rig
}

// logCutoff is how far back the daemon log is read to feed the tracker: the
// run's cutoff, an hour back when that is shorter, or the tracker's own
// horizon when that reaches further back than either. The read is what builds
// a landing's record, so a landing the read does not reach reads as a dash
// however it shipped (gt-b5hw2).
func (t *tailDeploys) logCutoff(runCutoff time.Time) time.Time {
	cut := runCutoff
	if want := t.now().Add(-tailDeployWindow); want.Before(cut) {
		cut = want
	}
	if t.horizon > 0 {
		if want := t.now().Add(-t.horizon); want.Before(cut) {
			cut = want
		}
	}
	return cut
}

// startFirstRead marks the first daemon-log read in progress until one settles.
func (t *tailDeploys) startFirstRead() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.firstReadSettled {
		t.firstReadInProgress = true
	}
}

// finishFirstRead settles the mark when the poll's read started the source; a
// failed first read stays in progress (gt-cpr9eh).
func (t *tailDeploys) finishFirstRead(started bool) {
	if !started {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.firstReadInProgress, t.firstReadSettled = false, true
}

func (t *tailDeploys) record(bead string) *tailDeployRecord {
	r, ok := t.records[bead]
	if !ok {
		r = &tailDeployRecord{bead: bead}
		t.records[bead] = r
		t.order = append(t.order, bead)
	}
	return r
}

// observe feeds a batch of daemon lines to the tracker and returns one line
// for each bead the batch deploys. Lines the run's window excludes still feed
// it: the summary's median and waiting count are state, not stream.
func (t *tailDeploys) observe(lines []tailLine) []tailLine {
	if t == nil {
		return nil
	}
	var out []tailLine
	for _, ln := range lines {
		at, installed, green, restart := t.feed(ln)
		if green != "" {
			t.markBuildFree(ln.At, green)
		}
		if !restart {
			continue
		}
		// The ancestry checks shell out to git with their own timeouts, so
		// deployAt runs unlocked: a stuck mount must not hold the summary and
		// the Landings table off the tracker. feed keeps its own critical
		// section under a deferred unlock rather than a manual pair.
		out = append(out, t.deployAt(at, installed)...)
	}
	return out
}

// feed records one daemon line and reports the restart or build-free green it announced.
func (t *tailDeploys) feed(ln tailLine) (time.Time, string, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ln.Kind != tailKindDaemon {
		return time.Time{}, "", "", false
	}
	// One line carries one fact, so the first shape that matches wins and
	// the rest are not tried.
	if m := tailDeployDispatchRe.FindStringSubmatch(ln.Text); m != nil {
		if r := t.record(m[1]); r.dispatched.IsZero() {
			r.dispatched = ln.At
		}
	} else if m := tailDeployLandedRe.FindStringSubmatch(ln.Text); m != nil {
		if r := t.record(m[1]); r.landed.IsZero() {
			r.landed, r.sha = ln.At, m[2]
		}
	} else if m := tailDeployMergeRe.FindStringSubmatch(ln.Text); m != nil {
		if r := t.record(m[1]); r.merged.IsZero() {
			r.merged = ln.At
		}
	} else if m := tailDeployBuildFreeRe.FindStringSubmatch(ln.Text); m != nil && t.restartRig != "" && m[1] == t.restartRig {
		return time.Time{}, "", m[2], false
	} else if m := tailDeployRestartRe.FindStringSubmatch(ln.Text); m != nil {
		// Only one of the two groups matched: the wording names the commit.
		installed := m[1]
		if installed == "" {
			installed = m[2]
		}
		return ln.At, installed, "", true
	}
	return time.Time{}, "", "", false
}

// markBuildFree sets buildFree on each waiting restart-rig bead the green contains.
func (t *tailDeploys) markBuildFree(at time.Time, green string) {
	t.mu.Lock()
	var beads, shas []string
	for _, bead := range t.order {
		if r := t.records[bead]; t.inRestartRig(bead) && !r.landed.IsZero() && r.deployed.IsZero() && r.sha != "" {
			beads, shas = append(beads, bead), append(shas, r.sha)
		}
	}
	t.mu.Unlock()
	var free []string
	for i, bead := range beads {
		if ancestor, ok := t.ancestor(shas[i], green); ok && ancestor {
			free = append(free, bead)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, bead := range free {
		if r := t.records[bead]; r.deployed.IsZero() {
			r.buildFree = at
		}
	}
}

// deployAt marks every waiting landed bead whose commit the installed commit
// contains, and returns their lines. A bead that landed after the restart
// cannot be in a binary built before it, so it is not asked.
func (t *tailDeploys) deployAt(at time.Time, installed string) []tailLine {
	type candidate struct{ bead, sha string }

	// Snapshot the beads the restart could deploy under the lock, then ask
	// git without it. The answers may be stale by the time the lock is taken
	// again, so the record is re-read before it is marked.
	t.mu.Lock()
	var candidates []candidate
	for _, bead := range t.order {
		r := t.records[bead]
		if !t.inRestartRig(bead) || r.landed.IsZero() || !r.deployed.IsZero() || r.sha == "" || r.landed.After(at) {
			continue
		}
		candidates = append(candidates, candidate{bead: bead, sha: r.sha})
	}
	t.mu.Unlock()

	var deployed []candidate
	for _, c := range candidates {
		if ancestor, ok := t.ancestor(c.sha, installed); ok && ancestor {
			deployed = append(deployed, c)
		}
	}

	var out []tailLine
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range deployed {
		r := t.records[c.bead]
		if r.landed.IsZero() || !r.deployed.IsZero() || r.sha != c.sha || r.landed.After(at) {
			continue
		}
		r.deployed = at
		if at.Before(t.from) {
			continue
		}
		out = append(out, t.deployedLine(r))
	}
	return out
}

// deployedLine is the one line a deployed bead prints: how long it took and
// the stages it broke into. A hand-slung bead has no dispatch line, so it
// prints its landed-to-deployed part alone.
func (t *tailDeploys) deployedLine(r *tailDeployRecord) tailLine {
	dispatched := r.dispatchTime()
	var parts []string
	total := r.deployed.Sub(r.landed)
	if !dispatched.IsZero() {
		total = r.deployed.Sub(dispatched)
		if !r.merged.IsZero() {
			parts = append(parts,
				"work "+tailDeployMinutes(r.merged.Sub(dispatched)),
				"land "+tailDeployMinutes(r.landed.Sub(r.merged)))
		}
	}
	parts = append(parts, "deploy "+tailDeployMinutes(r.deployed.Sub(r.landed)))
	return tailLine{
		At: r.deployed, Rig: "town", Kind: tailKindDaemon, Class: tailClassSuccess,
		Text: fmt.Sprintf("%s deployed in %s (%s)", r.bead, tailDeployMinutes(total), strings.Join(parts, ", ")),
	}
}

// tailShip is one landing's reading for the Landings table's Ship cell: what
// the number means, and what the cell says when there is no number yet.
type tailShip struct {
	// Secs is the ship time in seconds from the spec dispatcher's sling to the
	// deploy that shipped the landing, and Via is what shipped it — "deploy"
	// for the daemon restart that installed the commit, "staging" for the app
	// rig's staging deploy — so the cell's title can say which.
	Secs *float64
	Via  string
	// Pending marks a landing with a dispatch line that has not shipped yet,
	// in a rig that has a ship definition; a rig without one reports nothing
	// at all and the table shows a dash. Failed marks a pending landing whose
	// newest covering staging run failed, carrying that run's own state.
	Pending  bool
	Failed   bool
	RunState string
}

// The two things a ship definition can be, as the cell's title names them.
const (
	tailShipViaDeploy  = "deploy"
	tailShipViaStaging = "staging"
)

// shipStatus is one bead's reading for the Landings table. A bead in the
// restart rig is shipped by the daemon restart that installed its commit; a
// bead in an app rig is shipped by the staging deploy that covered it; a bead
// in a rig with no ship definition reports nothing, and the table shows a dash
// rather than a landing that looks about to ship. A bead with no dispatch line
// is dated from the events journal, the clock the Polecats table reads a seat's
// sling from, and has no total to report when neither record dates it — as has
// a landing whose rig the tracker does not know.
func (t *tailDeploys) shipStatus(rig, bead string) tailShip {
	if t == nil {
		return tailShip{}
	}
	t.mu.Lock()
	r, ok := t.records[bead]
	if !ok {
		t.mu.Unlock()
		return tailShip{}
	}
	dispatched, landed, sha, deployed := r.dispatchTime(), r.landed, r.sha, r.deployed
	t.mu.Unlock()
	// A landing the daemon log gives no dispatch for — a bead the operator
	// slung by hand — is dated by the events journal, asked outside the
	// tracker's lock as the ancestry checks are. A sling the journal dates after
	// the landing is the rework loop, not this landing's start, and a journal
	// that cannot be read leaves the row without a ship time rather than
	// inventing one, its reason traced once per change so the dash is not
	// unexplained (gt-oz9qn2).
	if dispatched.IsZero() && !landed.IsZero() && t.slung != nil {
		at, ok, err := t.slung(bead, landed)
		t.why.note(dashJournalDispatchSource, dashWhy(err))
		if err == nil && ok && at.Before(landed) {
			dispatched = at
		}
	}
	if dispatched.IsZero() {
		return tailShip{}
	}
	if t.inRestartRig(bead) {
		if deployed.IsZero() {
			return tailShip{Pending: true, Via: tailShipViaDeploy}
		}
		v := deployed.Sub(dispatched).Seconds()
		return tailShip{Secs: &v, Via: tailShipViaDeploy}
	}
	if t.staging == nil || sha == "" || landed.IsZero() {
		return tailShip{}
	}
	// The staging lookup is a read of the rig's repository, cached by the
	// reader; the tracker holds no lock across it.
	s, ok := t.staging(rig, sha, landed)
	if !ok {
		return tailShip{}
	}
	switch s.State {
	case dashboard.StagingDeployed:
		v := s.At.Sub(dispatched).Seconds()
		return tailShip{Secs: &v, Via: tailShipViaStaging}
	case dashboard.StagingFailed:
		return tailShip{Pending: true, Failed: true, RunState: s.RunState, Via: tailShipViaStaging}
	default:
		return tailShip{Pending: true, Via: tailShipViaStaging}
	}
}

// tailDeploySummary is the tracker's state for the summary line: the rolling
// median the town is shipping at, and the landings still waiting for a
// restart.
type tailDeploySummary struct {
	Landed        int // landings tracked
	HasMedian     bool
	MedianMin     float64
	MedianBeads   int
	Waiting       int
	OldestWaiting time.Duration
	HasOldest     bool

	// WaitingBeads holds the ids of the beads Waiting counts, oldest first,
	// capped at dashboard.DeployWaitingBeadsMax (gt-becesk).
	WaitingBeads []string
}

// snapshot reads the tracker's state: the median dispatched-to-deployed
// minutes over the beads that landed in the last hour, and the landed beads
// still waiting for a deploy. A hand-slung bead prints its own time but is
// left out of the median: it has no dispatch to measure the town by.
func (t *tailDeploys) snapshot() tailDeploySummary {
	var s tailDeploySummary
	if t == nil {
		return s
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.firstReadInProgress {
		return s
	}
	now := t.now()
	since := now.Add(-tailDeployWindow)
	var mins []float64
	for _, bead := range t.order {
		r := t.records[bead]
		// The summary is the restart rig's: its ship times, its median and its
		// waiting count are what the town's speed is measured by, and an app
		// rig's staging deploy is a different ship definition that does not
		// enter them for now (gt-lqqjj).
		if r.landed.IsZero() || !t.inRestartRig(bead) {
			continue
		}
		s.Landed++
		if r.deployed.IsZero() && r.buildFree.IsZero() {
			s.Waiting++
			if len(s.WaitingBeads) < dashboard.DeployWaitingBeadsMax {
				s.WaitingBeads = append(s.WaitingBeads, bead)
			}
			if age := now.Sub(r.landed); !s.HasOldest || age > s.OldestWaiting {
				s.OldestWaiting, s.HasOldest = age, true
			}
			continue
		}
		// Only a bead with a dispatch, that landed in the window, has a
		// dispatched-to-deployed time to add; a hand-slung bead has none.
		dispatched := r.dispatchTime()
		if dispatched.IsZero() || r.landed.Before(since) || !r.buildFree.IsZero() {
			continue
		}
		mins = append(mins, r.deployed.Sub(dispatched).Minutes())
	}
	if len(mins) > 0 {
		sort.Float64s(mins)
		s.HasMedian, s.MedianBeads = true, len(mins)
		s.MedianMin = tailMedian(mins)
	}
	return s
}

// tailMedian is the middle value of a sorted slice, the mean of the two
// middle values when the count is even.
func tailMedian(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// tailDeployMinutes renders a stage's length in minutes, the unit the
// operator reads the town's speed in.
func tailDeployMinutes(d time.Duration) string {
	return tailDeployMinutesOf(d.Minutes())
}

// tailDeployMinutesOf renders a count of minutes, floored at zero so clock
// skew never prints a negative stage.
func tailDeployMinutesOf(m float64) string {
	if m < 0 {
		m = 0
	}
	return fmt.Sprintf("%.1fm", m)
}

// tailDeploySource is the daemon source with the tracker in front of it:
// every daemon.log line feeds the tracker, the lines the run's window and rig
// filter select pass through, and each bead a restart deploys adds its own
// line. The tracker reads wider than the stream — an hour, for the summary's
// median — so the passthrough, not the read, is what --since and --rig bound.
type tailDeploySource struct {
	inner *daemonSource
	track *tailDeploys
	from  time.Time
	// rigFilter and rigName are the --rig selection the inner source applies
	// to the lines it reads; the wrapper repeats it because the tracker reads
	// wider than the stream. A line belongs to the rig when it names it or
	// when its own rig is the one selected.
	rigFilter *regexp.Regexp
	rigName   string
}

func (s *tailDeploySource) Poll() []tailLine {
	s.track.startFirstRead()
	lines := s.inner.Poll()
	out := make([]tailLine, 0, len(lines))
	for _, ln := range lines {
		if ln.At.Before(s.from) {
			continue
		}
		if s.rigFilter != nil && !s.rigFilter.MatchString(ln.Text) && ln.Rig != s.rigName {
			continue
		}
		out = append(out, ln)
	}
	deployed := s.track.observe(lines)
	// A summary read during the replay would count half the log (gt-cpr9eh).
	s.track.finishFirstRead(s.inner.started)
	return append(out, deployed...)
}

// tailGitAncestry answers the tracker's ancestry question in the town's rig
// repository (see tailDeployRepo). why logs which repository answered, and the
// failure when the bare repo cannot be read; nil logs nothing. A town with no
// repository answers unknown to every question, so no bead is ever called
// deployed on a guess.
func tailGitAncestry(townRoot string, why *dashWhyLog) tailAncestry {
	return tailGitAncestryIn(townRoot, why, os.Stat, tailExecGit)
}

// tailGitAncestryIn is tailGitAncestry with the filesystem look and the git
// runner injected. Every ancestry call picks its repository through
// tailDeployRepo as it is asked, so the answer follows the town as it is now.
func tailGitAncestryIn(townRoot string, why *dashWhyLog, stat func(string) (fs.FileInfo, error), run tailGitRun) tailAncestry {
	return func(commit, of string) (bool, bool) {
		// Resolved on every question, not once at construction: a bare repo
		// that appears, or goes unreadable, after the hub starts is read at the
		// next question, and the why-log says so once per change.
		repo, fellBack, err := tailDeployRepo(townRoot, stat)
		why.note(dashDeployReadSource, dashWhy(err))
		if err != nil {
			return false, false
		}
		why.deployRepo(fellBack)
		return tailGitIsAncestor(run, repo, commit, of)
	}
}

// tailDeployRepo is the repository the deploy tracker's ancestry check and the
// main picture read: <town>/gastown/.repo.git, the bare repo every landing
// refreshes, whose refs/remotes/origin/main is main. A town without one reads
// the source checkout GetRepoRootForTown finds instead, and fellBack names that
// checkout and the reason. Any other failure to look at the bare repo is an
// error, not a fallback: an unreadable path is unknown, not absent.
func tailDeployRepo(townRoot string, stat func(string) (fs.FileInfo, error)) (repo, fellBack string, err error) {
	bare := constants.RigBareRepoPath(filepath.Join(townRoot, "gastown"))
	info, err := stat(bare)
	if err == nil {
		if !info.IsDir() {
			return "", "", fmt.Errorf("%s is not a directory", bare)
		}
		// A directory at the bare path is a repository only when it holds
		// HEAD; an empty or half-copied directory is an error the why-log
		// shows, never a silent fallback to the checkout.
		if _, err := stat(filepath.Join(bare, "HEAD")); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", "", fmt.Errorf("%s is a directory but not a git repository: no HEAD", bare)
			}
			return "", "", err
		}
		return bare, "", nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", "", err
	}
	checkout, err := version.GetRepoRootForTown(townRoot)
	if err != nil {
		return "", "", err
	}
	return checkout, fmt.Sprintf("%s is absent; reading the source checkout %s", bare, checkout), nil
}

// tailGitRun runs git with args in dir and returns its exit code. A git that was
// killed, such as on timeout, returns code -1. err is set only when git did not
// start, so the caller can tell an answer from no answer.
type tailGitRun func(dir string, args ...string) (code int, err error)

// tailExecGit is the tailGitRun the tracker uses: real git under
// tailDeployGitTimeout.
func tailExecGit(dir string, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tailDeployGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// The same detached process group internal/version gives its git calls:
	// the context is the only thing that ends this one.
	util.SetDetachedProcessGroup(cmd)
	return tailGitExit(cmd.Run())
}

// tailGitExit reads the outcome of a git run: its exit code, or err when git did
// not start, so the caller can tell an answer from no answer.
func tailGitExit(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// tailGitIsAncestor runs git merge-base --is-ancestor in repo through run: exit 0
// is an ancestor, exit 1 is not, and any other failure — a bad object, a timeout
// — is unknown.
func tailGitIsAncestor(run tailGitRun, repo, commit, of string) (ancestor, ok bool) {
	code, err := run(repo, "merge-base", "--is-ancestor", commit, of)
	if err != nil {
		return false, false
	}
	switch code {
	case 0:
		return true, true
	case 1:
		return false, true
	}
	return false, false
}
