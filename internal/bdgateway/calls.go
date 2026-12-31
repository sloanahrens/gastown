package bdgateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// maxCallReadBytes bounds what ReadCalls reads from each live log: its tail,
// where the dashboard's recent window lives. A full 50 MB file is never loaded
// into the gateway's memory.
const maxCallReadBytes int64 = 8 << 20

// CallEntry is one call the log recorded: exactly the fields Log writes, so a
// flag's value, a title or a comment body cannot appear in an entry the
// dashboard serves.
type CallEntry struct {
	TS     string `json:"ts"`
	Class  string `json:"class"`
	Caller string `json:"caller"`
	// Proven is the <class>.<caller> the caller's token proves, beside the header
	// caller and the actor it named. The local bdgw exec path has no token and
	// the line omits it.
	Proven string `json:"proven,omitempty"`
	// Actor is the acting agent the caller named in BEADS_ACTOR, or BD_ACTOR
	// when that is empty. A call naming neither logs no actor.
	Actor string `json:"actor,omitempty"`
	// Origin is the gt command the caller named in X-Gt-Origin.
	Origin string `json:"origin,omitempty"`
	Verb   string `json:"verb"`
	// Subcommand is the command word after a verb that has subcommands, from
	// the fixed table the log keeps (dep, comments, label): "remove" for
	// `bd dep remove`. A verb with no table row, a second word the table does
	// not list and a call with no second command word omit it, so no argument
	// value reaches the line here. A line written before the key existed
	// decodes to an empty subcommand.
	Subcommand string `json:"subcommand,omitempty"`
	// Write reports whether the verb is one that may change beads, so a line
	// says whether the call wrote without the reader knowing the policy. A line
	// written before the key existed decodes to nil: its write is unknown, not
	// a read.
	Write      *bool    `json:"write"`
	Flags      []string `json:"flags"`
	Beads      []string `json:"beads"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	// CPUMS is the CPU time bd's child used, user plus system in milliseconds.
	// A line written before the key existed, or for a call that started no
	// child, omits it.
	CPUMS *int64 `json:"cpu_ms,omitempty"`
	// MaxRSSKB is the peak resident memory bd's child reached, in kilobytes. A
	// line written before the key existed, or for a call that started no child
	// or whose reading failed, omits it; nil is unknown, not zero.
	MaxRSSKB *int64 `json:"max_rss_kb,omitempty"`
	// StdoutBytes is how many bytes of framed stdout bd's child wrote. A line
	// written before the key existed, or whose bytes the executor could not
	// count, omits it; nil is unknown, not zero.
	StdoutBytes *int64 `json:"out_bytes,omitempty"`
	Error       string `json:"error,omitempty"`
	// Refusal is the reason code of a call the gateway refused before exec. A
	// call that ran carries none.
	Refusal string `json:"refusal,omitempty"`
	// RefusedFlag is the flag an unplaceable argv was refused for, as the scan
	// spells it (--version, -x) and never its value. Only an ambiguous-flag
	// refusal carries one, and the line omits it when empty.
	RefusedFlag string `json:"refused_flag,omitempty"`
	Conflict    bool   `json:"conflict,omitempty"`
}

// stamped is one parsed call log line with its stamp, the key ReadCalls merges on.
type stamped struct {
	entry CallEntry
	ts    time.Time
}

// ReadCalls returns the call log entries stamped after since, oldest first, at
// most limit. dir holds the live call.log and, under --log-per-pod, one
// subdirectory per pod with its own call.log. Every such file is read as its
// last maxCallReadBytes, never a rotated one; the entries of all of them are
// merged by stamp, and since and limit apply to the merged list. A missing log
// is no entries and no error. A pod log that cannot be read is an error that
// names its directory: skipping it would show a partial window as the whole.
func ReadCalls(dir string, since time.Time, limit int) ([]CallEntry, error) {
	return readCallsMode(dir, since, limit, os.ReadDir, false, nil)
}

// ReadNewestCalls returns the newest limit entries stamped after since, oldest
// first, reading and refusing as ReadCalls does.
func ReadNewestCalls(dir string, since time.Time, limit int) ([]CallEntry, error) {
	return readCallsMode(dir, since, limit, os.ReadDir, true, nil)
}

// ReadMatchingCalls is ReadCalls or ReadNewestCalls, keeping only the entries
// whose JSON line match matches. The match is applied to every line in the window
// before limit cuts the answer, so a match reaches as far back as the read does.
// A nil match keeps every entry.
func ReadMatchingCalls(dir string, since time.Time, limit int, newest bool, match *regexp.Regexp) ([]CallEntry, error) {
	return readCallsMode(dir, since, limit, os.ReadDir, newest, match)
}

// readCalls is ReadCalls with the directory listing injected: a real directory
// cannot fail a listing without permissions a test cannot set portably, so a
// test passes a listing that fails.
func readCalls(dir string, since time.Time, limit int, readDir func(string) ([]os.DirEntry, error)) ([]CallEntry, error) {
	return readCallsMode(dir, since, limit, readDir, false, nil)
}

// readCallsMode is the read and merge ReadCalls, ReadNewestCalls and
// ReadMatchingCalls share; newest keeps the newest limit entries, still oldest
// first, and match keeps only the lines it matches.
func readCallsMode(dir string, since time.Time, limit int, readDir func(string) ([]os.DirEntry, error), newest bool, match *regexp.Regexp) ([]CallEntry, error) {
	if dir == "" {
		return nil, errors.New("bdgateway: read calls needs a log directory")
	}
	if limit <= 0 {
		return nil, errors.New("bdgateway: read calls needs a positive limit")
	}
	kept, err := readCallFile(filepath.Join(dir, DefaultCallLogName), since, match)
	if err != nil {
		return nil, err
	}
	pods, err := podLogDirs(dir, readDir)
	if err != nil {
		return nil, err
	}
	for _, pod := range pods {
		entries, err := readCallFile(filepath.Join(pod, DefaultCallLogName), since, match)
		if err != nil {
			return nil, fmt.Errorf("bdgateway: read pod call log in %s: %w", pod, err)
		}
		kept = append(kept, entries...)
	}
	// Log stamps a call before it queues the line, and each pod writes its own
	// file, so the merged list can be out of stamp order. The stable sort keeps
	// the root log's lines ahead of a pod's on a tie, and the pods in name order.
	slices.SortStableFunc(kept, func(a, b stamped) int { return a.ts.Compare(b.ts) })
	if len(kept) > limit {
		if newest {
			kept = kept[len(kept)-limit:]
		} else {
			kept = kept[:limit]
		}
	}
	out := make([]CallEntry, len(kept))
	for i, s := range kept {
		out[i] = s.entry
	}
	return out, nil
}

// podLogDirs lists dir's subdirectories, the per-pod directories --log-per-pod
// writes, in name order. A missing dir has none; any other listing failure is
// an error, never an empty list.
func podLogDirs(dir string, readDir func(string) ([]os.DirEntry, error)) ([]string, error) {
	entries, err := readDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bdgateway: list call log directory: %w", err)
	}
	var pods []string
	for _, e := range entries {
		if e.IsDir() {
			pods = append(pods, filepath.Join(dir, e.Name()))
		}
	}
	return pods, nil
}

var stampPrefix = []byte(`{"ts":"`)
var tsToken = []byte(`"ts"`)   // quoted ts key: JSON matches keys case-insensitively
var longS = []byte{0xC5, 0xBF} // U+017F: JSON folds the long s to s

// readCallFile parses the entries of one call log file stamped after since, each
// with its stamp, in file order, keeping only the lines match matches when it is
// set. A missing file is no entries and no error. A torn line, or one whose stamp
// does not parse, is skipped: it cannot be placed in the merge.
func readCallFile(path string, since time.Time, match *regexp.Regexp) ([]stamped, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bdgateway: open call log: %w", err)
	}
	data, readErr := readCallLogTail(f)
	if closeErr := f.Close(); readErr == nil && closeErr != nil {
		readErr = fmt.Errorf("bdgateway: close call log: %w", closeErr)
	}
	if readErr != nil {
		return nil, readErr
	}

	var out []stamped
	for len(data) > 0 {
		line := data
		data = nil
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line, data = line[:i], line[i+1:]
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if raw, ok := leadingStamp(line); ok {
			if ts, err := time.Parse(time.RFC3339Nano, string(raw)); err != nil || !ts.After(since) {
				continue
			}
		}
		var e CallEntry
		if err := json.Unmarshal(line, &e); err != nil {
			// A torn line is one crash wide; the lines around it still read, as
			// the landings file's reader does.
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil {
			// Without a stamp the entry cannot be placed in the merge.
			continue
		}
		if !ts.After(since) || (match != nil && !match.Match(line)) {
			continue
		}
		out = append(out, stamped{entry: e, ts: ts})
	}
	return out, nil
}

// leadingStamp returns the raw stamp of a line opening `{"ts":"`, without a
// decode, when it holds exactly one quoted "ts" key in any ASCII case, no long s
// and no escape; otherwise it reports false for the full decode, which keeps the last key.
func leadingStamp(line []byte) ([]byte, bool) {
	rest, found := bytes.CutPrefix(line, stampPrefix)
	if !found || bytes.Contains(line, longS) || bytes.IndexByte(line, '\\') >= 0 {
		return nil, false
	}
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return nil, false
	}
	for n, i := 0, 0; ; {
		j := bytes.IndexByte(line[i:], '"')
		if j < 0 || i+j+len(tsToken) > len(line) {
			return rest[:end], n == 1
		}
		i += j
		if bytes.EqualFold(line[i:i+len(tsToken)], tsToken) {
			n++
		}
		i++
	}
}

// callLogFile is the part of *os.File readCallLogTail uses; a test substitutes
// one whose calls fail to drive each error path.
type callLogFile interface {
	Stat() (os.FileInfo, error)
	Seek(offset int64, whence int) (int64, error)
	Read(p []byte) (int, error)
}

// readCallLogTail reads at most the last maxCallReadBytes of f, plus the byte
// before them, into one buffer of the measured size; a fragment up to the first
// newline is dropped, a newline opens on a whole line, and a short read is an error.
func readCallLogTail(f callLogFile) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("bdgateway: measure call log: %w", err)
	}
	offset := max(info.Size()-maxCallReadBytes, 0)
	lead := min(offset, 1)
	if _, err := f.Seek(offset-lead, io.SeekStart); err != nil {
		return nil, fmt.Errorf("bdgateway: seek call log: %w", err)
	}
	data := make([]byte, info.Size()-offset+lead)
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, fmt.Errorf("bdgateway: read call log: %w", err)
	}
	if lead == 0 {
		return data, nil
	}
	if data[0] == '\n' {
		return data[1:], nil
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return data[i+1:], nil
	}
	return nil, nil
}
