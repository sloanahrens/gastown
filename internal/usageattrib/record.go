package usageattrib

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/usagerecord"
	"github.com/steveyegge/gastown/internal/workspaceid"
)

// SessionUsage is one session's usage as the caller read it from its transcripts.
type SessionUsage struct {
	ID string
	// Main is the session's own transcript. Subagent holds the messages of every
	// subagents/agent-*.jsonl file the session started.
	Main     []Message
	Subagent []Message
	// Tools holds the session's tool calls. Build counts them as the run's tool activity.
	Tools []ToolSpan
	// Complete is false when a transcript was missing or unreadable, or had a
	// line that did not parse: its totals may understate the run.
	Complete bool
}

// Facts is what the caller knows about a run: which bead it served and when it ran.
type Facts struct {
	Bead      string
	Kind      string // dashboard.UsageKindWork or dashboard.UsageKindOM
	Class     string
	Rig       string
	Seat      *string
	Workspace string
	Start     time.Time
	End       time.Time
	// Complete is true when the run finished: its done event, or the review's return.
	Complete bool
}

// storedRecord is a record file as Write keeps it: the usage record plus the ids of the
// sessions already counted in it. The dashboard and tokensrc decoders ignore the extra fields.
type storedRecord struct {
	dashboard.UsageRecord
	Sessions []string `json:"sessions"`
	// Batches holds one entry per Write that added sessions: the ids it counted and the
	// accounting it wrote for them. A repeat of those ids is checked against it.
	Batches []countedBatch `json:"batches,omitempty"`
	// Error names why the run's transcripts could not be listed, set by MarkIncomplete.
	// A record with an Error is incomplete.
	Error string `json:"error,omitempty"`
}

// countedBatch is the accounting one Write counted for its sessions.
type countedBatch struct {
	Sessions   []string   `json:"sessions"`
	Accounting accounting `json:"accounting"`
}

// accounting is the part of a record that depends on the sessions counted in it. Two records of
// the same sessions have equal accounting.
type accounting struct {
	Totals     dashboard.UsageTotals           `json:"totals"`
	Models     map[string]dashboard.UsageModel `json:"models"`
	EstCostUSD float64                         `json:"est_cost_usd"`
	WallS      int64                           `json:"wall_s"`
	Subagents  dashboard.UsageSubagents        `json:"subagents"`
	Activity   dashboard.UsageActivity         `json:"activity"`
}

func accountingOf(rec dashboard.UsageRecord) accounting {
	return accounting{rec.Totals, rec.Models, rec.EstCostUSD, rec.WallS, rec.Subagents, rec.Activity}
}

// Build sums sessions into the usage record for one run. A session counts once however many
// times it is passed; the record is complete only when the run finished, it had at least one
// session, and every session was read whole.
func Build(f Facts, sessions []SessionUsage) dashboard.UsageRecord {
	rec := dashboard.UsageRecord{
		Bead:      f.Bead,
		Kind:      f.Kind,
		Class:     f.Class,
		Rig:       f.Rig,
		Workspace: f.Workspace,
		Seat:      f.Seat,
		Start:     f.Start,
		End:       f.End,
		Models:    map[string]dashboard.UsageModel{},
	}
	complete := f.Complete && len(sessions) > 0
	seen := map[string]bool{}
	var subCalls, subUncached int64
	var activity dashboard.UsageActivity
	var toolSpans []ToolSpan
	for _, s := range sessions {
		if s.ID == "" {
			complete = false
			continue
		}
		if seen[s.ID] {
			continue
		}
		seen[s.ID] = true
		if !s.Complete {
			complete = false
		}
		var stamps []time.Time
		add := func(m Message, sub bool) {
			slot := rec.Models[m.Model]
			slot.Calls++
			slot.Input += m.Input
			slot.CacheCreation += m.CacheCreation
			slot.CacheRead += m.CacheRead
			slot.Output += m.Output
			rec.Models[m.Model] = slot
			if sub {
				subCalls++
				subUncached += m.Input + m.CacheCreation + m.Output
			}
			// A timestamp that does not parse makes the record incomplete and its cost unknown,
			// but the tokens were still read, so they stay counted.
			t, err := ParseTS(m.TS)
			if err != nil {
				complete = false
				return
			}
			stamps = append(stamps, t)
			cost, priced, err := EstCost(m.Model, m.Input, m.CacheCreation, m.CacheRead, m.Output, m.TS)
			if err != nil {
				complete = false
				return
			}
			if priced {
				slot = rec.Models[m.Model]
				slot.EstCostUSD += cost
				rec.Models[m.Model] = slot
				rec.EstCostUSD += cost
			}
		}
		for _, m := range s.Main {
			add(m, false)
		}
		for _, m := range s.Subagent {
			add(m, true)
		}
		// Tool activity is every span of the sessions counted here. The first word of a
		// command cannot tell a test from a build, so no run is counted as a test.
		for _, sp := range s.Tools {
			activity.ToolCalls++
			switch sp.Name {
			case "Edit", "Write", "MultiEdit", "NotebookEdit":
				activity.Edits++
			}
			if sp.Open {
				activity.OpenToolCalls++
			}
		}
		toolSpans = append(toolSpans, s.Tools...)
		// Wall time is the span of each session's own timestamps, summed over sessions, so
		// a second session adds its own minutes rather than the gap between the two.
		if len(stamps) > 0 {
			lo, hi := stamps[0], stamps[0]
			for _, t := range stamps[1:] {
				if t.Before(lo) {
					lo = t
				}
				if t.After(hi) {
					hi = t
				}
			}
			rec.WallS += int64(math.RoundToEven(hi.Sub(lo).Seconds()))
		}
	}
	activity.ToolS = toolUnionS(toolSpans)
	activity.LongestTools = longestTools(toolSpans, 3)
	rec.Activity = activity
	rec.Totals = totalsOf(rec.Models)
	rec.Subagents = dashboard.UsageSubagents{
		Calls:    subCalls,
		Uncached: subUncached,
		Share:    subagentShare(subUncached, rec.Totals.Uncached),
	}
	rec.Complete = complete
	return rec
}

// toolUnionS is the whole seconds the spans cover together; an Open span counts to its End.
func toolUnionS(spans []ToolSpan) int64 {
	ivs := slices.Clone(spans)
	slices.SortFunc(ivs, func(a, b ToolSpan) int { return a.Start.Compare(b.Start) })
	var total time.Duration
	for i := 0; i < len(ivs); {
		start, end := ivs[i].Start, ivs[i].End
		j := i + 1
		for ; j < len(ivs) && !ivs[j].Start.After(end); j++ {
			if ivs[j].End.After(end) {
				end = ivs[j].End
			}
		}
		total += end.Sub(start)
		i = j
	}
	return int64(math.RoundToEven(total.Seconds()))
}

// longestTools is the n longest spans as records, longest first; the earlier Start wins a tie.
func longestTools(spans []ToolSpan, n int) []usagerecord.ToolSpanRecord {
	sec := func(sp ToolSpan) int64 { return int64(math.RoundToEven(sp.End.Sub(sp.Start).Seconds())) }
	ranked := slices.Clone(spans)
	slices.SortStableFunc(ranked, func(a, b ToolSpan) int {
		if as, bs := sec(a), sec(b); as != bs {
			return cmp.Compare(bs, as)
		}
		return a.Start.Compare(b.Start)
	})
	var out []usagerecord.ToolSpanRecord
	for _, sp := range ranked[:min(n, len(ranked))] {
		out = append(out, usagerecord.ToolSpanRecord{Tool: sp.Name, Cmd: sp.Cmd, S: sec(sp), Open: sp.Open})
	}
	return out
}

// totalsOf sums the per-model rows. Uncached is input, cache creation and output, the tokens
// the run paid full price for.
func totalsOf(models map[string]dashboard.UsageModel) dashboard.UsageTotals {
	var t dashboard.UsageTotals
	for _, m := range models {
		t.Calls += m.Calls
		t.Input += m.Input
		t.Output += m.Output
		t.CacheCreation += m.CacheCreation
		t.CacheRead += m.CacheRead
	}
	t.Uncached = t.Input + t.CacheCreation + t.Output
	return t
}

// addTotals sums two runs' totals field by field; Uncached is recomputed from its parts.
func addTotals(a, b dashboard.UsageTotals) dashboard.UsageTotals {
	t := dashboard.UsageTotals{
		Calls:         a.Calls + b.Calls,
		Input:         a.Input + b.Input,
		Output:        a.Output + b.Output,
		CacheCreation: a.CacheCreation + b.CacheCreation,
		CacheRead:     a.CacheRead + b.CacheRead,
	}
	t.Uncached = t.Input + t.CacheCreation + t.Output
	return t
}

// subagentShare is the fraction of the run's uncached tokens spent in subagents, zero for a
// run that spent none.
func subagentShare(sub, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(sub) / float64(total)
}

// unsafeFileChars matches the characters usage-attrib's safe() replaces in a bead name (gt-6qc3nw).
var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// recordsSubdir is the directory under the usage root that holds one record file per bead and kind.
const recordsSubdir = "beads"

// WorkRecordPath is the file a bead's work usage record is written to under usageDir.
func WorkRecordPath(usageDir, bead string) string {
	return recordPath(usageDir, bead, dashboard.UsageKindWork)
}

// recordPath is <usageDir>/beads/<bead>.<kind>.json, with the bead cleaned so no bead name
// can reach outside the beads directory.
func recordPath(usageDir, bead, kind string) string {
	return filepath.Join(usageDir, recordsSubdir, unsafeFileChars.ReplaceAllString(bead, "_")+"."+kind+".json")
}

// writeMu serializes Write within this process, so two goroutines of one daemon cannot
// interleave a read-merge-write of the same file. It does not guard against another process
// writing the same file.
var writeMu sync.Mutex

// writer writes record files. create makes the temporary file each write goes through; a test
// replaces it to make the write fail, which does not depend on who runs the test.
type writer struct {
	create func(dir, pattern string) (*os.File, error)
}

// Write merges rec into its bead's record file under usageDir and adds sessionIDs to the
// file's counted sessions. rec must be built from exactly sessionIDs. Sessions already in
// the file make the write a no-op, so writing the same session twice leaves the file as it
// was; a repeat whose accounting differs from what was counted for those sessions is
// refused. A record that mixes counted and new sessions is refused, since its totals cannot
// be split.
func Write(usageDir string, rec dashboard.UsageRecord, sessionIDs []string) error {
	_, err := Merge(usageDir, rec, sessionIDs)
	return err
}

// Merge is Write, returning the record the file holds once the merge is done and the sessions
// it counts. A caller that files the run a second way, its row beside its file, writes that
// copy from the returned record so a bead's earlier runs are not lost.
func Merge(usageDir string, rec dashboard.UsageRecord, sessionIDs []string) (Stored, error) {
	return writer{create: os.CreateTemp}.merge(usageDir, rec, sessionIDs)
}

// checkRecord refuses a record that cannot be filed: no bead, no workspace, or a kind neither
// work nor om.
func checkRecord(rec dashboard.UsageRecord) error {
	if rec.Bead == "" {
		return errors.New("usageattrib: record has no bead")
	}
	// A record with no workspace would total as unattributed spend, which no workspace may claim.
	if rec.Workspace == "" {
		return fmt.Errorf("usageattrib: %s: record has no workspace", rec.Bead)
	}
	if rec.Kind != dashboard.UsageKindWork && rec.Kind != dashboard.UsageKindOM {
		return fmt.Errorf("usageattrib: %s: kind %q is neither %q nor %q", rec.Bead, rec.Kind, dashboard.UsageKindWork, dashboard.UsageKindOM)
	}
	return nil
}

// MarkIncomplete writes the record of a run whose transcripts could not be listed, so no
// session of it can be counted. The record is incomplete and names reason in its error field.
// A record the file already holds keeps its counted sessions and totals; only its completeness
// and error change. f must match the file's facts, as Write requires.
func MarkIncomplete(usageDir string, f Facts, reason string) error {
	return writer{create: os.CreateTemp}.MarkIncomplete(usageDir, f, reason)
}

func (w writer) MarkIncomplete(usageDir string, f Facts, reason string) error {
	rec := Build(f, nil)
	if err := checkRecord(rec); err != nil {
		return err
	}
	if reason == "" {
		return fmt.Errorf("usageattrib: %s: incomplete record has no reason", rec.Bead)
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	path := recordPath(usageDir, rec.Bead, rec.Kind)
	stored := storedRecord{UsageRecord: rec, Sessions: []string{}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// The first record for this bead and kind.
	case err != nil:
		return fmt.Errorf("usageattrib: reading %s: %w", path, err)
	default:
		var cur storedRecord
		if err := json.Unmarshal(data, &cur); err != nil {
			return fmt.Errorf("usageattrib: %s is not a record this package wrote, left as it is: %w", path, err)
		}
		if cur.Sessions == nil {
			return fmt.Errorf("usageattrib: %s has no sessions list, so its sessions cannot be told apart: left as it is", path)
		}
		if err := sameRun(cur.UsageRecord, rec); err != nil {
			return err
		}
		stored = cur
		stored.Complete = false
	}
	stored.Error = reason
	out, err := json.MarshalIndent(stored, "", " ")
	if err != nil {
		return fmt.Errorf("usageattrib: encoding the record for %s: %w", rec.Bead, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("usageattrib: creating the beads directory: %w", err)
	}
	return w.writeFileAtomic(path, append(out, '\n'))
}

// distinctIDs is the session ids of one run, each once, in order. An empty id is refused.
func distinctIDs(bead string, sessionIDs []string) ([]string, error) {
	ids := []string{}
	for _, id := range sessionIDs {
		if id == "" {
			return nil, fmt.Errorf("usageattrib: %s: a session has no id", bead)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Replace writes rec as its bead's work record with sessionIDs as the sessions it counts, in
// place of whatever the file held. The scan rebuilds a bead's record from every one of its
// sessions, so a merge would count the earlier ones twice. A non-empty reason makes the record
// incomplete and is stored as its error.
func Replace(usageDir string, rec dashboard.UsageRecord, sessionIDs []string, reason string) error {
	return writer{create: os.CreateTemp}.Replace(usageDir, rec, sessionIDs, reason)
}

func (w writer) Replace(usageDir string, rec dashboard.UsageRecord, sessionIDs []string, reason string) error {
	if err := checkRecord(rec); err != nil {
		return err
	}
	ids, err := distinctIDs(rec.Bead, sessionIDs)
	if err != nil {
		return err
	}
	stored := storedRecord{UsageRecord: rec, Sessions: ids}
	if len(ids) > 0 {
		stored.Batches = []countedBatch{{Sessions: ids, Accounting: accountingOf(rec)}}
	}
	if reason != "" {
		stored.Complete = false
		stored.Error = reason
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	path := recordPath(usageDir, rec.Bead, rec.Kind)
	out, err := json.MarshalIndent(stored, "", " ")
	if err != nil {
		return fmt.Errorf("usageattrib: encoding the record for %s: %w", rec.Bead, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("usageattrib: creating the beads directory: %w", err)
	}
	return w.writeFileAtomic(path, append(out, '\n'))
}

// Stored is a bead's record as its file holds it.
type Stored struct {
	Record   dashboard.UsageRecord
	Sessions []string
	Error    string
}

// ReadRecordFile reads one record file of either kind, work or om. A missing file is an error
// wrapping fs.ErrNotExist; a file this package did not write is an error too.
func ReadRecordFile(path string) (Stored, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Stored{}, fmt.Errorf("usageattrib: reading %s: %w", path, err)
	}
	var s storedRecord
	if err := json.Unmarshal(data, &s); err != nil {
		return Stored{}, fmt.Errorf("usageattrib: %s is not a record this package wrote: %w", path, err)
	}
	return storedOf(s), nil
}

// ReadWork reads the work record of bead under usageDir.
func ReadWork(usageDir, bead string) (Stored, error) {
	if !validBead(bead) {
		return Stored{}, fmt.Errorf("usageattrib: %q is not a bead id", bead)
	}
	return ReadRecordFile(WorkRecordPath(usageDir, bead))
}

// RecordFilePaths lists the work and om record files under usageDir's beads directory, sorted
// bytewise. A directory, a file of another kind and a write's temporary file are left out; a
// missing directory is an error wrapping fs.ErrNotExist.
func RecordFilePaths(usageDir string) ([]string, error) {
	dir := filepath.Join(usageDir, recordsSubdir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("usageattrib: reading the records directory: %w", err)
	}
	paths := []string{}
	for _, e := range entries {
		if !e.IsDir() && isRecordFile(e.Name()) {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// isRecordFile reports whether name is the record file of a bead and kind, as recordPath writes it.
func isRecordFile(name string) bool {
	return strings.HasSuffix(name, "."+dashboard.UsageKindWork+".json") ||
		strings.HasSuffix(name, "."+dashboard.UsageKindOM+".json")
}

func (w writer) Write(usageDir string, rec dashboard.UsageRecord, sessionIDs []string) error {
	_, err := w.merge(usageDir, rec, sessionIDs)
	return err
}

func (w writer) merge(usageDir string, rec dashboard.UsageRecord, sessionIDs []string) (Stored, error) {
	if err := checkRecord(rec); err != nil {
		return Stored{}, err
	}
	ids, err := distinctIDs(rec.Bead, sessionIDs)
	if err != nil {
		return Stored{}, err
	}
	if len(ids) == 0 {
		if rec.Totals.Calls != 0 {
			return Stored{}, fmt.Errorf("usageattrib: %s: mismatch: the record counts %d calls but names no session", rec.Bead, rec.Totals.Calls)
		}
		return Stored{}, fmt.Errorf("usageattrib: %s: no sessions to count", rec.Bead)
	}
	acct := accountingOf(rec)

	// Read, merge and rename must not interleave: two runs for one bead ending together would
	// otherwise each merge into the old file and one run's sessions would be lost.
	writeMu.Lock()
	defer writeMu.Unlock()

	path := recordPath(usageDir, rec.Bead, rec.Kind)
	merged := storedRecord{UsageRecord: rec, Sessions: ids, Batches: []countedBatch{{Sessions: ids, Accounting: acct}}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// The first write for this bead and kind.
	case err != nil:
		return Stored{}, fmt.Errorf("usageattrib: reading %s: %w", path, err)
	default:
		var cur storedRecord
		if err := json.Unmarshal(data, &cur); err != nil {
			return Stored{}, fmt.Errorf("usageattrib: %s is not a record this package wrote, left as it is: %w", path, err)
		}
		if cur.Sessions == nil {
			return Stored{}, fmt.Errorf("usageattrib: %s has no sessions list, so its sessions cannot be told apart: left as it is", path)
		}
		if err := sameRun(cur.UsageRecord, rec); err != nil {
			return Stored{}, err
		}
		var fresh []string
		for _, id := range ids {
			if !slices.Contains(cur.Sessions, id) {
				fresh = append(fresh, id)
			}
		}
		if len(fresh) == 0 {
			if err := repeatMatches(cur, rec.Bead, ids, acct); err != nil {
				return Stored{}, err
			}
			return storedOf(cur), nil
		}
		if len(fresh) != len(ids) {
			return Stored{}, fmt.Errorf("usageattrib: %s: %d of %d sessions are already counted; build the record from the new sessions only",
				rec.Bead, len(ids)-len(fresh), len(ids))
		}
		merged = storedRecord{
			UsageRecord: mergeRecords(cur.UsageRecord, rec),
			Sessions:    append(slices.Clone(cur.Sessions), ids...),
			Batches:     append(slices.Clone(cur.Batches), countedBatch{Sessions: ids, Accounting: acct}),
			Error:       cur.Error,
		}
	}

	out, err := json.MarshalIndent(merged, "", " ")
	if err != nil {
		return Stored{}, fmt.Errorf("usageattrib: encoding the record for %s: %w", rec.Bead, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Stored{}, fmt.Errorf("usageattrib: creating the beads directory: %w", err)
	}
	if err := w.writeFileAtomic(path, append(out, '\n')); err != nil {
		return Stored{}, err
	}
	return storedOf(merged), nil
}

func storedOf(s storedRecord) Stored {
	return Stored{Record: s.UsageRecord, Sessions: s.Sessions, Error: s.Error}
}

// repeatMatches is the write of sessions the record has already counted: it is a no-op when
// the accounting equals what was counted for exactly these sessions, and a mismatch otherwise.
// A file whose batches do not say what these sessions counted is refused, not assumed to match.
func repeatMatches(cur storedRecord, bead string, ids []string, acct accounting) error {
	for _, b := range cur.Batches {
		if !sameSet(b.Sessions, ids) {
			continue
		}
		if !reflect.DeepEqual(b.Accounting, acct) {
			return fmt.Errorf("usageattrib: %s: mismatch: sessions %v were counted with different accounting, left as it is", bead, ids)
		}
		return nil
	}
	return fmt.Errorf("usageattrib: %s: sessions %v are already counted but no earlier write counted exactly them, so they cannot be checked: left as it is", bead, ids)
}

// sameSet reports whether a and b hold the same ids, ignoring order.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}

// sameRun refuses a merge into a record of a different run. Every field here is set by the
// caller, so a mismatch means the caller passed the wrong bead, kind or workspace.
func sameRun(cur, rec dashboard.UsageRecord) error {
	fields := []struct{ name, have, want string }{
		{"bead", cur.Bead, rec.Bead},
		{"kind", cur.Kind, rec.Kind},
		{"class", cur.Class, rec.Class},
		{"rig", cur.Rig, rec.Rig},
		{"workspace", cur.Workspace, rec.Workspace},
	}
	for _, f := range fields {
		if f.have != f.want {
			return fmt.Errorf("usageattrib: %s: the record has %s %q, the new sessions have %q", rec.Bead, f.name, f.have, f.want)
		}
	}
	return nil
}

// mergeRecords adds the totals of b into a. Seat is kept only when both runs had the same one,
// so a record that spans several seats names none.
func mergeRecords(a, b dashboard.UsageRecord) dashboard.UsageRecord {
	m := a
	m.Complete = a.Complete && b.Complete
	m.Start = earliest(a.Start, b.Start)
	m.End = latest(a.End, b.End)
	m.WallS += b.WallS
	m.EstCostUSD += b.EstCostUSD
	// A stored record may lack a models map (an older file, or one the Python tool wrote):
	// it is read with the map initialized, and its totals are kept rather than rebuilt from
	// the models, which it does not have.
	m.Models = maps.Clone(a.Models)
	if m.Models == nil {
		m.Models = map[string]dashboard.UsageModel{}
	}
	for name, row := range b.Models {
		s := m.Models[name]
		s.Calls += row.Calls
		s.Input += row.Input
		s.Output += row.Output
		s.CacheCreation += row.CacheCreation
		s.CacheRead += row.CacheRead
		s.EstCostUSD += row.EstCostUSD
		m.Models[name] = s
	}
	m.Totals = addTotals(a.Totals, b.Totals)
	m.Subagents = dashboard.UsageSubagents{
		Calls:    a.Subagents.Calls + b.Subagents.Calls,
		Uncached: a.Subagents.Uncached + b.Subagents.Uncached,
	}
	m.Subagents.Share = subagentShare(m.Subagents.Uncached, m.Totals.Uncached)
	m.Activity = dashboard.UsageActivity{
		ToolCalls:      a.Activity.ToolCalls + b.Activity.ToolCalls,
		Edits:          a.Activity.Edits + b.Activity.Edits,
		TestRuns:       a.Activity.TestRuns + b.Activity.TestRuns,
		FailedTestRuns: a.Activity.FailedTestRuns + b.Activity.FailedTestRuns,
		// The two runs do not overlap, so their tool time adds rather than needing a union.
		ToolS:         a.Activity.ToolS + b.Activity.ToolS,
		OpenToolCalls: a.Activity.OpenToolCalls + b.Activity.OpenToolCalls,
		LongestTools:  mergeLongestTools(a.Activity.LongestTools, b.Activity.LongestTools),
	}
	if !sameSeat(a.Seat, b.Seat) {
		m.Seat = nil
	}
	return m
}

// mergeLongestTools is the three longest spans of both lists, longest first; a tie keeps
// the first record's span first, since the already-ranked lists stay ordered in a stable sort.
func mergeLongestTools(a, b []usagerecord.ToolSpanRecord) []usagerecord.ToolSpanRecord {
	all := append(slices.Clone(a), b...)
	slices.SortStableFunc(all, func(x, y usagerecord.ToolSpanRecord) int { return cmp.Compare(y.S, x.S) })
	if len(all) > 3 {
		all = all[:3]
	}
	return all
}

func sameSeat(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// earliest and latest treat a zero time as unset, so a record with no bound takes the other's.
func earliest(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case b.Before(a):
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case b.After(a):
		return b
	}
	return a
}

// writeFileAtomic replaces path with data through a temporary file in the same directory, so
// a reader sees the old record or the new one, never a partial file.
func (w writer) writeFileAtomic(path string, data []byte) error {
	f, err := w.create(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("usageattrib: writing %s: %w", path, err)
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		// CreateTemp makes the file 0600, which a reader running as another user could not open.
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		err = errors.Join(err, os.Remove(tmp))
		return fmt.Errorf("usageattrib: writing %s: %w", path, err)
	}
	return nil
}

// WorkspaceOf is the workspace a bead belongs to: the rig prefix (the text before its first
// hyphen) as settings/workspaces.json under townRoot maps it, else the file's default, else
// customer-zero when the file is absent. A malformed file is an error.
func WorkspaceOf(townRoot, bead string) (string, error) {
	m, err := workspaceid.Load(townRoot)
	if err != nil {
		return "", fmt.Errorf("usageattrib: workspace of %s: %w", bead, err)
	}
	return workspaceIn(m, bead)
}

// workspaceIn is WorkspaceOf over a map already read, so a scan reads the file once.
func workspaceIn(m *workspaceid.Map, bead string) (string, error) {
	prefix, _, _ := strings.Cut(bead, "-")
	ws, err := m.For(prefix)
	if err != nil {
		return "", fmt.Errorf("usageattrib: workspace of %s: %w", bead, err)
	}
	return ws, nil
}
