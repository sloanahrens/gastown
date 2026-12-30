package bdgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// fixedNow makes a log's stamps deterministic.
func fixedNow() time.Time {
	return time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
}

// callLogPolicy is the verbs file the log's scanner reads: enough verbs to settle
// the command words the tests use, and one longer path so "dep add" scans as
// two words.
func callLogPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := ParsePolicy(strings.NewReader(`{
		"source": "test",
		"refused_flags": ["db"],
		"verbs": [
			{"path": "show", "class": "read"},
			{"path": "list", "class": "read"},
			{"path": "create", "class": "write"},
			{"path": "update", "class": "write"},
			{"path": "dep", "class": "write"},
			{"path": "dep add", "class": "write"},
			{"path": "dep remove", "class": "write"},
			{"path": "comments", "class": "read"},
			{"path": "comments add", "class": "write"},
			{"path": "label", "class": "write"},
			{"path": "label list", "class": "read"}
		]
	}`))
	if err != nil {
		t.Fatalf("ParsePolicy: %v", err)
	}
	return p
}

func testOptions(t *testing.T) CallLogOptions {
	t.Helper()
	return CallLogOptions{
		Dir:          t.TempDir(),
		Policy:       callLogPolicy(t),
		BeadPrefixes: []string{"gt", "hq"},
		Now:          fixedNow,
	}
}

// readLines reads path and returns its non-empty JSON lines.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	return got
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestCallLogRedaction is acceptance box 1: one JSONL line, exactly the allowed
// fields, and no flag value from argv in it.
func TestCallLogRedaction(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	opts.Buffer = 4
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	// The last three tokens are values of flags: none may reach the file.
	const secretReason = "secret-reason-body"
	const secretTitle = "sk-live-abcdef123456"
	l.Log(CallRecord{
		Class:    "daemon",
		Caller:   "daemon.showRigBead",
		Argv:     []string{"update", "gt-itjuwu", "--status=open", "--reason", secretReason, "--title", secretTitle},
		ExitCode: 0,
		Duration: 35 * time.Millisecond,
	})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	path := filepath.Join(opts.Dir, DefaultCallLogName)
	lines := readLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, secret := range []string{secretReason, secretTitle} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("line holds flag value %q: %s", secret, raw)
		}
	}

	got := decodeLine(t, lines[0])
	// An empty actor is omitted, so a call naming none adds no key; write is
	// always present so a line says whether the call wrote.
	wantKeys := []string{"beads", "caller", "class", "duration_ms", "exit_code", "flags", "ts", "verb", "write"}
	if !reflect.DeepEqual(keys(got), wantKeys) {
		t.Errorf("fields = %v, want %v", keys(got), wantKeys)
	}
	// Every value below is an operand or a flag name, never a flag's value.
	checks := []struct {
		field string
		want  any
	}{
		{"ts", "2026-11-13T12:00:00Z"},
		{"class", "daemon"},
		{"caller", "daemon.showRigBead"},
		{"verb", "update"},
		{"exit_code", float64(0)},
		{"duration_ms", float64(35)},
	}
	for _, c := range checks {
		if got[c.field] != c.want {
			t.Errorf("%s = %v, want %v", c.field, got[c.field], c.want)
		}
	}
	if want := []any{"--status", "--reason", "--title"}; !reflect.DeepEqual(got["flags"], want) {
		t.Errorf("flags = %v, want %v", got["flags"], want)
	}
	if want := []any{"gt-itjuwu"}; !reflect.DeepEqual(got["beads"], want) {
		t.Errorf("beads = %v, want %v", got["beads"], want)
	}
}

// TestCallLogDrop is acceptance box 2's first half: a full buffer drops the line
// and counts it instead of blocking the caller.
func TestCallLogDrop(t *testing.T) {
	t.Parallel()
	taken := make(chan struct{}, 1)
	unblock := make(chan struct{})
	hook := func([]byte) error {
		taken <- struct{}{}
		<-unblock
		return nil
	}
	opts := testOptions(t)
	opts.Buffer = 1
	l, err := newCallLog(opts, hook)
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	rec := CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-itjuwu"}, Duration: time.Millisecond}

	l.Log(rec) // the writer takes this one and parks inside the hook
	select {
	case <-taken: // the writer holds it, so the queue is empty and the buffer free
	case <-waitCtx(t).Done():
		t.Fatal("the writer did not take the first line")
	}
	l.Log(rec) // fills the one-slot buffer
	l.Log(rec) // full: dropped
	l.Log(rec) // full: dropped
	close(unblock)
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats()
	if got.Calls != 4 {
		t.Errorf("calls = %d, want 4", got.Calls)
	}
	if got.Dropped != 2 {
		t.Errorf("dropped = %d, want 2", got.Dropped)
	}
	if got.Verbs["show"] != 4 {
		t.Errorf("verbs[show] = %d, want 4", got.Verbs["show"])
	}
}

// TestCallLogRotate is acceptance box 2's second half: rotation keeps the newest
// file under the size limit and keeps only MaxFiles files.
func TestCallLogRotate(t *testing.T) {
	t.Parallel()
	const (
		maxBytes = 400
		calls    = 40
	)
	opts := testOptions(t)
	opts.MaxBytes = maxBytes
	opts.MaxFiles = 3
	// Room for every line, so this test measures rotation and not a drop.
	opts.Buffer = calls
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	for i := 0; i < calls; i++ {
		l.Log(CallRecord{
			Class:  "daemon",
			Caller: fmt.Sprintf("caller-%02d", i),
			Argv:   []string{"show", "gt-itjuwu"},
		})
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(opts.Dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != opts.MaxFiles {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("kept %d files (%v), want %d", len(entries), names, opts.MaxFiles)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", e.Name(), err)
		}
		if info.Size() > maxBytes {
			t.Errorf("%s is %d bytes, over the %d limit", e.Name(), info.Size(), maxBytes)
		}
	}

	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	last := decodeLine(t, lines[len(lines)-1])
	if last["caller"] != "caller-39" {
		t.Errorf("newest file's last line caller = %v, want caller-39", last["caller"])
	}
}

// writeCalls opens a log over opts and records one call per caller name, then
// closes it so the lines reach the file.
func writeCalls(t *testing.T, opts CallLogOptions, callers ...string) {
	t.Helper()
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	for _, caller := range callers {
		l.Log(CallRecord{Class: "daemon", Caller: caller, Argv: []string{"show", "gt-itjuwu"}})
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestCallLogReopenAppends is acceptance box 1: a log opened over an existing
// directory appends after the old lines, and a first write that would cross
// MaxBytes rotates using the existing file's size.
func TestCallLogReopenAppends(t *testing.T) {
	t.Parallel()

	t.Run("appends after the existing lines", func(t *testing.T) {
		t.Parallel()
		opts := testOptions(t)
		opts.MaxBytes = 1 << 20
		opts.Buffer = 8
		live := filepath.Join(opts.Dir, DefaultCallLogName)
		writeCalls(t, opts, "before-0", "before-1")
		before, err := os.ReadFile(live)
		if err != nil {
			t.Fatalf("read %s: %v", live, err)
		}
		backups := make(map[string][]byte, DefaultCallLogFiles-1)
		for i := 1; i < DefaultCallLogFiles; i++ {
			path := backupPath(live, i)
			content := []byte(fmt.Sprintf("backup-%d\n", i))
			if err := os.WriteFile(path, content, 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			backups[path] = content
		}

		writeCalls(t, opts, "after-0")

		got, err := os.ReadFile(live)
		if err != nil {
			t.Fatalf("read %s: %v", live, err)
		}
		if !strings.HasPrefix(string(got), string(before)) {
			t.Errorf("reopened log does not start with the old bytes:\ngot  %q\nwant prefix %q", got, before)
		}
		lines := readLines(t, live)
		if len(lines) != 3 {
			t.Fatalf("live log has %d lines, want 3", len(lines))
		}
		if caller := decodeLine(t, lines[0])["caller"]; caller != "before-0" {
			t.Errorf("first line caller = %v, want before-0", caller)
		}
		if caller := decodeLine(t, lines[2])["caller"]; caller != "after-0" {
			t.Errorf("last line caller = %v, want after-0", caller)
		}
		for path, want := range backups {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if string(got) != string(want) {
				t.Errorf("%s = %q, want it untouched at %q", path, got, want)
			}
		}
	})

	t.Run("first write crossing MaxBytes rotates by the existing size", func(t *testing.T) {
		t.Parallel()
		opts := testOptions(t)
		opts.MaxBytes = 1 << 20
		opts.Buffer = 8
		live := filepath.Join(opts.Dir, DefaultCallLogName)
		writeCalls(t, opts, "before-0")
		before, err := os.ReadFile(live)
		if err != nil {
			t.Fatalf("read %s: %v", live, err)
		}
		// Room for one more byte only: the next line crosses because the
		// existing file already has content.
		opts.MaxBytes = int64(len(before)) + 1

		writeCalls(t, opts, "after-rotate")

		rotated, err := os.ReadFile(backupPath(live, 1))
		if err != nil {
			t.Fatalf("read rotated file: %v", err)
		}
		if string(rotated) != string(before) {
			t.Errorf("call.log.1 = %q, want the old live file %q", rotated, before)
		}
		lines := readLines(t, live)
		if len(lines) != 1 {
			t.Fatalf("live log has %d lines, want the one new line", len(lines))
		}
		if caller := decodeLine(t, lines[0])["caller"]; caller != "after-rotate" {
			t.Errorf("live line caller = %v, want after-rotate", caller)
		}
		if _, err := os.Stat(backupPath(live, 2)); !os.IsNotExist(err) {
			t.Errorf("call.log.2 exists after one rotation (err = %v)", err)
		}
	})
}

// TestCallLogReopenKeeps is acceptance box 2: a directory already holding
// MaxFiles files stays at MaxFiles through more rotations, and an existing log
// that cannot be opened or sized is an error rather than a silent fresh log.
func TestCallLogReopenKeeps(t *testing.T) {
	t.Parallel()

	t.Run("keeps exactly MaxFiles after more rotations", func(t *testing.T) {
		t.Parallel()
		opts := testOptions(t)
		// Smaller than any JSON line, so each write rotates once the live file
		// has content; the writer stores an oversized line whole, not split.
		opts.MaxBytes = 40
		opts.MaxFiles = DefaultCallLogFiles
		opts.Buffer = 8
		live := filepath.Join(opts.Dir, DefaultCallLogName)
		if err := os.WriteFile(live, []byte("pre-live\n"), 0o644); err != nil {
			t.Fatalf("write live: %v", err)
		}
		for i := 1; i < opts.MaxFiles; i++ {
			path := backupPath(live, i)
			if err := os.WriteFile(path, []byte(fmt.Sprintf("pre-%d\n", i)), 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}

		writeCalls(t, opts, "caller-0", "caller-1", "caller-2", "caller-3")

		entries, err := os.ReadDir(opts.Dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		if len(entries) != opts.MaxFiles {
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			t.Fatalf("kept %d files (%v), want %d", len(entries), names, opts.MaxFiles)
		}
		want := map[string]bool{DefaultCallLogName: true}
		for i := 1; i < opts.MaxFiles; i++ {
			want[fmt.Sprintf("%s.%d", DefaultCallLogName, i)] = true
		}
		for _, e := range entries {
			if !want[e.Name()] {
				t.Errorf("unexpected kept file %s", e.Name())
			}
		}
		lines := readLines(t, live)
		if caller := decodeLine(t, lines[len(lines)-1])["caller"]; caller != "caller-3" {
			t.Errorf("live log's last caller = %v, want caller-3", caller)
		}
		lines = readLines(t, backupPath(live, 1))
		if caller := decodeLine(t, lines[len(lines)-1])["caller"]; caller != "caller-2" {
			t.Errorf("call.log.1's last caller = %v, want caller-2", caller)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join(opts.Dir, e.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", e.Name(), err)
			}
			if string(data) == "pre-6\n" {
				t.Errorf("%s still holds the oldest pre-existing file", e.Name())
			}
		}
	})

	t.Run("existing log whose size cannot be read", func(t *testing.T) {
		t.Parallel()
		w := newLogWriter(filepath.Join(t.TempDir(), DefaultCallLogName), 100, DefaultCallLogFiles)
		f := &fakeFile{statErr: errors.New("stat boom")}
		w.openFile = func(string) (logFile, error) { return f, nil }
		if err := w.open(); err == nil {
			t.Fatal("open succeeded without the existing file's size, want an error")
		}
		if !f.closed {
			t.Error("the handle was not closed after its size could not be read")
		}
	})

	t.Run("existing log path that cannot be opened", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name    string
			arrange func(t *testing.T, live string)
			verify  func(t *testing.T, live string)
		}{
			{
				name: "directory in the log's place",
				arrange: func(t *testing.T, live string) {
					t.Helper()
					if err := os.Mkdir(live, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", live, err)
					}
					if err := os.WriteFile(filepath.Join(live, "keep.txt"), []byte("keep\n"), 0o644); err != nil {
						t.Fatalf("write keep.txt: %v", err)
					}
				},
				verify: func(t *testing.T, live string) {
					t.Helper()
					data, err := os.ReadFile(filepath.Join(live, "keep.txt"))
					if err != nil {
						t.Fatalf("read keep.txt: %v", err)
					}
					if string(data) != "keep\n" {
						t.Errorf("keep.txt = %q, want it untouched", data)
					}
				},
			},
			{
				name: "symlink loop",
				arrange: func(t *testing.T, live string) {
					t.Helper()
					if err := os.Symlink(live, live); err != nil {
						t.Fatalf("symlink %s: %v", live, err)
					}
				},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				opts := testOptions(t)
				live := filepath.Join(opts.Dir, DefaultCallLogName)
				tt.arrange(t, live)
				if l, err := NewCallLog(opts); err == nil {
					l.Close()
					t.Fatal("NewCallLog succeeded over an existing log path it cannot open, want an error")
				}
				if _, err := os.Lstat(live); err != nil {
					t.Errorf("the existing log path was removed: %v", err)
				}
				if tt.verify != nil {
					tt.verify(t, live)
				}
			})
		}
	})
}

// TestCallLogStats is acceptance box 3: calls, errors, dropped and per-verb
// counts come out of Stats.
func TestCallLogStats(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"show", "gt-itjuwu"}})
	l.Log(CallRecord{Class: "daemon", Caller: "b", Argv: []string{"list", "--json"}, ExitCode: 1})
	l.Log(CallRecord{Class: "read", Caller: "c", Argv: []string{"show", "gt-other"}})

	got := l.Stats()
	want := Stats{
		Calls:   3,
		Errors:  1,
		Dropped: 0,
		Verbs:   map[string]uint64{"show": 2, "list": 1},
		Actors:  map[string]ActorStats{"(none)": {Reads: 3}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Stats = %+v, want %+v", got, want)
	}
	// The snapshot is a copy: a caller cannot mutate the log's counters.
	got.Verbs["show"] = 99
	if next := l.Stats(); next.Verbs["show"] != 2 {
		t.Errorf("Stats shares its verb map: show = %d after mutation", next.Verbs["show"])
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestCallLogStatsCPUMS: Stats sums the CPU time the counted calls reported, a
// call with no reading adds nothing, a call LogUncounted records adds nothing,
// and the counters Stats served before keep their values.
func TestCallLogStatsCPUMS(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	ten, twenty := int64(10), int64(20)
	l.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"show", "gt-itjuwu"}, CPUMS: &ten})
	l.Log(CallRecord{Class: "daemon", Caller: "b", Argv: []string{"list", "--json"}, CPUMS: &twenty})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-other"}})
	l.LogUncounted(CallRecord{Class: "daemon", Caller: "d", Argv: []string{"list"}, CPUMS: &twenty})

	got := l.Stats()
	want := Stats{
		Calls:      3,
		Errors:     0,
		Dropped:    0,
		Verbs:      map[string]uint64{"show": 2, "list": 1},
		CPUMSTotal: 30,
		Actors:     map[string]ActorStats{"(none)": {Reads: 3}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Stats = %+v, want %+v", got, want)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestCallConflictLogLine: a line carries conflict true only for a call whose
// bd stderr held a Dolt commit conflict, and omits the key for every other call.
func TestCallConflictLogLine(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"update", "gt-itjuwu"}, Conflict: true})
	l.Log(CallRecord{Class: "daemon", Caller: "b", Argv: []string{"show", "gt-itjuwu"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if got := decodeLine(t, lines[0])["conflict"]; got != true {
		t.Errorf("conflicting call's line conflict = %v, want true", got)
	}
	if _, ok := decodeLine(t, lines[1])["conflict"]; ok {
		t.Errorf("call without a conflict carries the conflict key: %s", lines[1])
	}
}

// TestCallConflictLogStats: Stats counts conflicts in total and per verb, and a
// verb past the cap is counted under otherVerb. LogUncounted moves none of it.
func TestCallConflictLogStats(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"update", "gt-a"}, Conflict: true})
	l.Log(CallRecord{Class: "daemon", Caller: "b", Argv: []string{"show", "gt-a"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"update", "gt-b"}, ExitCode: 1, Conflict: true})
	l.LogUncounted(CallRecord{Class: "daemon", Caller: "d", Argv: []string{"update", "gt-c"}, Conflict: true})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats()
	want := Stats{
		Calls:         3,
		Errors:        1,
		Verbs:         map[string]uint64{"update": 2, "show": 1},
		Conflicts:     2,
		ConflictVerbs: map[string]uint64{"update": 2},
		Actors:        map[string]ActorStats{"(none)": {Reads: 3, Conflicts: 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Stats = %+v, want %+v", got, want)
	}

	const verbs = maxVerbKeys + 5
	capOpts := testOptions(t)
	capOpts.Buffer = verbs
	capped, err := newCallLog(capOpts, func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	for i := 0; i < verbs; i++ {
		capped.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{fmt.Sprintf("v%d", i)}, Conflict: true})
	}
	if err := capped.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cs := capped.Stats()
	if cs.Conflicts != verbs {
		t.Errorf("conflicts = %d, want %d", cs.Conflicts, verbs)
	}
	if len(cs.ConflictVerbs) != maxVerbKeys+1 {
		t.Errorf("kept %d conflict verb keys, want %d", len(cs.ConflictVerbs), maxVerbKeys+1)
	}
	if want := uint64(verbs - maxVerbKeys); cs.ConflictVerbs[otherVerb] != want {
		t.Errorf("conflict_verbs[%s] = %d, want %d", otherVerb, cs.ConflictVerbs[otherVerb], want)
	}
}

// TestCallConflictLogStatsJSON: the /v1/stats JSON carries conflict_verbs only
// when a conflict was counted. TestCallConflictLogStats compares the struct, so
// a wrong omitempty tag passes there; marshaling pins the key's absence and
// presence.
func TestCallConflictLogStatsJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		conflict bool
		want     bool
	}{
		{name: "no conflict omits the key", conflict: false, want: false},
		{name: "a conflict carries the key", conflict: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions(t)
			l, err := NewCallLog(opts)
			if err != nil {
				t.Fatalf("NewCallLog: %v", err)
			}
			l.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"update", "gt-a"}, Conflict: tt.conflict})
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			body, err := json.Marshal(l.Stats())
			if err != nil {
				t.Fatalf("Marshal Stats: %v", err)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode Stats JSON: %v", err)
			}
			_, present := got["conflict_verbs"]
			if present != tt.want {
				t.Errorf("conflict_verbs present = %v, want %v: %s", present, tt.want, body)
			}
		})
	}
}

// TestCallActorStatsCounts: Stats counts each counted call as a read or a write
// under its actor, adds a conflict to the actor that had one, and moves nothing
// for a call LogUncounted records.
func TestCallActorStatsCounts(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "a", Actor: "alice", Argv: []string{"update", "gt-a"}, Write: true})
	l.Log(CallRecord{Class: "daemon", Caller: "a", Actor: "alice", Argv: []string{"show", "gt-a"}})
	l.Log(CallRecord{Class: "daemon", Caller: "b", Actor: "bob", Argv: []string{"update", "gt-b"}, Write: true, Conflict: true})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"list"}})
	l.LogUncounted(CallRecord{Class: "daemon", Caller: "d", Actor: "carol", Argv: []string{"update", "gt-c"}, Write: true, Conflict: true})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats().Actors
	want := map[string]ActorStats{
		"alice":  {Reads: 1, Writes: 1},
		"bob":    {Writes: 1, Conflicts: 1},
		"(none)": {Reads: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Actors = %+v, want %+v", got, want)
	}
}

// TestCallActorStatsCap: the maxActorKeys+1st named actor counts under (other),
// an empty actor under (none), and a named actor already kept keeps its own key.
func TestCallActorStatsCap(t *testing.T) {
	t.Parallel()
	const named = maxActorKeys + 1
	l, err := newCallLog(testOptions(t), func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	for i := 0; i < named; i++ {
		l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: fmt.Sprintf("actor%02d", i), Argv: []string{"list"}})
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: "actor00", Argv: []string{"list"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"list"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats().Actors
	if len(got) != maxActorKeys+2 {
		t.Errorf("kept %d actor keys, want %d", len(got), maxActorKeys+2)
	}
	if want := (ActorStats{Reads: 1}); got["(other)"] != want {
		t.Errorf("actor (other) = %+v, want %+v", got["(other)"], want)
	}
	if want := (ActorStats{Reads: 1}); got["(none)"] != want {
		t.Errorf("actor (none) = %+v, want %+v", got["(none)"], want)
	}
	if _, ok := got[fmt.Sprintf("actor%02d", maxActorKeys)]; ok {
		t.Errorf("actor%02d kept its own key past the cap", maxActorKeys)
	}
	if want := (ActorStats{Reads: 2}); got["actor00"] != want {
		t.Errorf("actor00 = %+v, want %+v", got["actor00"], want)
	}
}

// TestCallLogTruncatedActorKey pins the actor key: a named actor is counted under
// the value its line carries, cut to maxFieldBytes, so two longer names that
// share that prefix share one counter. A pair that differs inside the bound
// keeps two.
func TestCallLogTruncatedActorKey(t *testing.T) {
	t.Parallel()
	bounded := strings.Repeat("a", maxFieldBytes)
	inside := strings.Repeat("a", maxFieldBytes-1)
	tests := []struct {
		name   string
		first  string
		second string
		want   map[string]ActorStats
	}{
		{
			name:   "over-length names with one prefix share a counter",
			first:  bounded + "-alpha",
			second: bounded + "-beta",
			want:   map[string]ActorStats{bounded: {Reads: 1, Writes: 1}},
		},
		{
			name:   "names that differ inside the bound keep their own counters",
			first:  inside + "x",
			second: inside + "y",
			want: map[string]ActorStats{
				inside + "x": {Reads: 1},
				inside + "y": {Writes: 1},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, err := NewCallLog(testOptions(t))
			if err != nil {
				t.Fatalf("NewCallLog: %v", err)
			}
			l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: tt.first, Argv: []string{"show", "gt-a"}})
			l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: tt.second, Argv: []string{"update", "gt-b"}, Write: true})
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			if got := l.Stats().Actors; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Actors = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestCallLogUnparsedCounted checks an argv the scanner refuses is counted, so
// a call the log cannot read is visible in Stats rather than silently absent.
func TestCallLogUnparsedCounted(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"--if-status", "open", "show", "gt-a"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := l.Stats().Verbs[unparsedVerb]; got != 1 {
		t.Errorf("verbs[%s] = %d, want 1", unparsedVerb, got)
	}
}

// TestCallLogAfterClose checks a line logged after Close is dropped and counted
// rather than blocking on or writing to the closed queue.
func TestCallLogAfterClose(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	done := make(chan struct{})
	go func() {
		l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-a"}})
		close(done)
	}()
	select {
	case <-done:
	case <-waitCtx(t).Done():
		t.Fatal("Log after Close blocked")
	}
	if got := l.Stats(); got.Calls != 1 || got.Dropped != 1 {
		t.Errorf("Stats = calls %d dropped %d, want 1 and 1", got.Calls, got.Dropped)
	}
}

// TestCallLogUncountedWritesTheLineAndMovesNoCounter: LogUncounted writes its
// line with the fields Log writes, and moves none of the counters GET /v1/stats
// serves, since a call the gateway refused is not one it served.
func TestCallLogUncountedWritesTheLineAndMovesNoCounter(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.LogUncounted(CallRecord{
		Class:    "daemon",
		Caller:   "daemon.spec-tick",
		Argv:     []string{"show", "gt-a"},
		ExitCode: ExitRefused,
		Duration: 3 * time.Millisecond,
		Error:    "the concurrency cap is full",
	})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	line := decodeLine(t, lines[0])
	if line["caller"] != "daemon.spec-tick" || line["verb"] != "show" || line["exit_code"] != float64(ExitRefused) {
		t.Errorf("line = %v, want the caller, the verb and ExitRefused", line)
	}
	if got := l.Stats(); got.Calls != 0 || got.Errors != 0 || got.Dropped != 0 || len(got.Verbs) != 0 {
		t.Errorf("Stats = %+v, want every counter at zero", got)
	}
}

// TestCallLogUncountedStillCountsADroppedLine: a line LogUncounted cannot store
// is counted as dropped, which is the log's health, while the call counters it
// leaves alone stay at zero.
func TestCallLogUncountedStillCountsADroppedLine(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	l.LogUncounted(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-a"}, ExitCode: ExitRefused})
	got := l.Stats()
	if got.Dropped != 1 || got.Calls != 0 || got.Errors != 0 {
		t.Errorf("Stats = calls %d errors %d dropped %d, want 0, 0 and 1", got.Calls, got.Errors, got.Dropped)
	}
}

// TestCallLogBoundedFields checks the class and caller, which the caller
// writes, are bounded and stripped of control characters before they reach a
// line.
func TestCallLogBoundedFields(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon\x1b", Caller: "ab\x00\x07cd\nef", Argv: []string{"show", "gt-a"}})
	long := strings.Repeat("a", 100)
	l.Log(CallRecord{Class: "daemon", Caller: long, Argv: []string{"show", "gt-a"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	first := decodeLine(t, lines[0])
	if first["caller"] != "abcdef" || first["class"] != "daemon" {
		t.Errorf("class, caller = %v, %v; want daemon, abcdef", first["class"], first["caller"])
	}
	if got := decodeLine(t, lines[1])["caller"]; got != long[:maxFieldBytes] {
		t.Errorf("long caller = %v (len %d), want %d bytes", got, len(fmt.Sprint(got)), maxFieldBytes)
	}
}

// TestCallLogBoundsErrorText: a refused call's error reaches the line for the
// operator up to maxErrorBytes, and a longer one is cut there so the line stays
// bounded.
func TestCallLogBoundsErrorText(t *testing.T) {
	t.Parallel()
	var lines [][]byte
	hook := func(line []byte) error {
		lines = append(lines, append([]byte(nil), line...))
		return nil
	}
	l, err := newCallLog(testOptions(t), hook)
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "read", Caller: "c", Argv: []string{"show"}, ExitCode: ExitRefused, Error: strings.Repeat("x", maxErrorBytes+100)})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(lines) != 1 {
		t.Fatalf("wrote %d lines, want 1", len(lines))
	}
	var e entry
	if err := json.Unmarshal(lines[0], &e); err != nil {
		t.Fatalf("line %q: %v", lines[0], err)
	}
	if got := len(e.Error); got != maxErrorBytes {
		t.Errorf("error is %d bytes, want it cut to %d", got, maxErrorBytes)
	}
}

// TestCallLogStderrErrorRule: SetStderrError fills a failed call's Error with
// bd's first stderr line, and leaves the record alone for a zero exit, an
// empty head or error text the gateway already set (gt-hbhi39).
func TestCallLogStderrErrorRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		head     string
		exit     int
		existing string
		want     string
	}{
		{name: "failed call names bd's first line", head: "Error resolving gt-x: no issue found\nmore", exit: 1, want: "Error resolving gt-x: no issue found"},
		{name: "a carriage return also ends the line", head: "first\rsecond", exit: 1, want: "first"},
		{name: "a zero exit records no error", head: "warning", exit: 0, want: ""},
		{name: "an empty head records no error", head: "", exit: 1, want: ""},
		{name: "the gateway's own text wins", head: "bd text", exit: 1, existing: "gateway text", want: "gateway text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := CallRecord{ExitCode: tc.exit, Error: tc.existing}
			rec.SetStderrError(tc.head)
			if rec.Error != tc.want {
				t.Errorf("Error = %q, want %q", rec.Error, tc.want)
			}
		})
	}
}

// TestCallLogWriteError checks a failed write is reported by Close, not read as
// a clean log.
func TestCallLogWriteError(t *testing.T) {
	t.Parallel()
	diskFull := errors.New("disk full")
	hook := func([]byte) error { return diskFull }
	opts := testOptions(t)
	l, err := newCallLog(opts, hook)
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-itjuwu"}})
	if err := l.Close(); !errors.Is(err, diskFull) {
		t.Fatalf("Close = %v, want %v", err, diskFull)
	}
	// Closing again reports the same failure rather than a clean second close.
	if err := l.Close(); !errors.Is(err, diskFull) {
		t.Fatalf("second Close = %v, want %v", err, diskFull)
	}
	// The line the writer could not store is counted, so a failing log never
	// reads as clean in Stats.
	if got := l.Stats(); got.Calls != 1 || got.Dropped != 1 {
		t.Errorf("Stats = calls %d dropped %d, want 1 and 1", got.Calls, got.Dropped)
	}
}

// TestCallLogVerbBounded checks argv cannot grow the per-verb map without
// bound: every verb past maxVerbKeys is counted under otherVerb.
func TestCallLogVerbBounded(t *testing.T) {
	t.Parallel()
	const calls = 1000
	opts := testOptions(t)
	opts.Buffer = calls
	l, err := newCallLog(opts, func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	for i := 0; i < calls; i++ {
		l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{fmt.Sprintf("v%d", i)}})
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats()
	if got.Calls != calls {
		t.Errorf("calls = %d, want %d", got.Calls, calls)
	}
	if len(got.Verbs) != maxVerbKeys+1 {
		t.Errorf("kept %d verb keys, want %d", len(got.Verbs), maxVerbKeys+1)
	}
	if want := uint64(calls - maxVerbKeys); got.Verbs[otherVerb] != want {
		t.Errorf("verbs[%s] = %d, want %d", otherVerb, got.Verbs[otherVerb], want)
	}
}

// TestCallLogVerbValidation checks an operand that is not a bd command word is
// neither written as the verb nor counted, so argv cannot key the stats map
// with arbitrary text.
func TestCallLogVerbValidation(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"GT-Itjuwu"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{strings.Repeat("a", maxVerbLen+1)}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for _, line := range readLines(t, filepath.Join(opts.Dir, DefaultCallLogName)) {
		if verb := decodeLine(t, line)["verb"]; verb != "" {
			t.Errorf("verb = %v, want empty", verb)
		}
	}
	got := l.Stats()
	if got.Calls != 2 {
		t.Errorf("calls = %d, want 2", got.Calls)
	}
	if len(got.Verbs) != 0 {
		t.Errorf("verbs = %v, want none", got.Verbs)
	}
}

// TestCallLogFilesystemRefused drives the two ways the live file cannot be
// opened: a directory path that is a file, and a name already taken by a
// directory.
func TestCallLogFilesystemRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notDir := filepath.Join(dir, "logs")
	if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if l, err := NewCallLog(CallLogOptions{Dir: notDir, Policy: callLogPolicy(t), BeadPrefixes: []string{"gt"}}); err == nil {
		l.Close()
		t.Fatal("NewCallLog over a file succeeded, want an error")
	}

	logDir := filepath.Join(dir, "calllog")
	if err := os.MkdirAll(filepath.Join(logDir, DefaultCallLogName), 0o755); err != nil {
		t.Fatalf("make directory: %v", err)
	}
	if l, err := NewCallLog(CallLogOptions{Dir: logDir, Policy: callLogPolicy(t), BeadPrefixes: []string{"gt"}}); err == nil {
		l.Close()
		t.Fatal("NewCallLog over a directory named call.log succeeded, want an error")
	}
}

// TestLogWriterKeepOneFile covers the one-file setting: rotation removes the
// live file rather than renaming it to a backup.
func TestLogWriterKeepOneFile(t *testing.T) {
	t.Parallel()
	w := newLogWriter("call.log", 10, 1)
	w.file = &fakeFile{size: 9}
	w.size = 9
	removed := ""
	w.remove = func(name string) error { removed = name; return nil }
	w.openFile = func(string) (logFile, error) { return &fakeFile{}, nil }
	if err := w.write([]byte("0123456789\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if removed != "call.log" {
		t.Errorf("removed %q, want the live file", removed)
	}
}

// fakeFile is a logFile whose calls fail when a test says so.
type fakeFile struct {
	size     int64
	writeErr error
	statErr  error
	closeErr error
	closed   bool
}

func (f *fakeFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.size += int64(len(p))
	return len(p), nil
}

func (f *fakeFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return fakeInfo{size: f.size}, nil
}

func (f *fakeFile) Close() error {
	f.closed = true
	return f.closeErr
}

type fakeInfo struct{ size int64 }

func (f fakeInfo) Name() string       { return "fake" }
func (f fakeInfo) Size() int64        { return f.size }
func (f fakeInfo) Mode() os.FileMode  { return 0 }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return false }
func (f fakeInfo) Sys() any           { return nil }

// TestLogWriterFailurePaths drives every write, rotate, rename, remove and
// close failure the writer can meet, so none is read as a clean log.
func TestLogWriterFailurePaths(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	line := []byte("{\"x\":1}\n")
	tests := []struct {
		name string
		run  func(t *testing.T) error
	}{
		{
			name: "open",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.openFile = func(string) (logFile, error) { return nil, boom }
				return w.write(line)
			},
		},
		{
			name: "stat",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.openFile = func(string) (logFile, error) { return &fakeFile{statErr: boom}, nil }
				return w.open()
			},
		},
		{
			name: "stat and close",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				closeBoom := errors.New("close boom")
				w.openFile = func(string) (logFile, error) {
					return &fakeFile{statErr: boom, closeErr: closeBoom}, nil
				}
				err := w.open()
				if !errors.Is(err, boom) || !errors.Is(err, closeBoom) {
					t.Errorf("open = %v, want both failures", err)
				}
				return err
			},
		},
		{
			name: "write",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{writeErr: boom}
				return w.write(line)
			},
		},
		{
			name: "rotate close",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{size: 95, closeErr: boom}
				w.size = 95
				return w.write(line)
			},
		},
		{
			name: "reopen after rotate",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{size: 95}
				w.size = 95
				w.openFile = func(string) (logFile, error) { return nil, boom }
				w.remove = func(string) error { return nil }
				w.rename = func(string, string) error { return nil }
				return w.write(line)
			},
		},
		{
			name: "rotate remove",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.remove = func(string) error { return boom }
				return w.rotate()
			},
		},
		{
			name: "rotate shift rename",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{}
				w.remove = func(string) error { return nil }
				w.rename = func(string, string) error { return boom }
				return w.rotate()
			},
		},
		{
			name: "rotate live rename",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{}
				w.remove = func(string) error { return nil }
				w.rename = func(from, _ string) error {
					if from == w.path {
						return boom
					}
					return nil
				}
				return w.rotate()
			},
		},
		{
			name: "close",
			run: func(t *testing.T) error {
				w := newLogWriter("call.log", 100, 3)
				w.file = &fakeFile{closeErr: boom}
				return w.close()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.run(t); !errors.Is(err, boom) {
				t.Fatalf("%s = %v, want %v", tt.name, err, boom)
			}
		})
	}
}

func TestCallLogOptionsRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts CallLogOptions
	}{
		{name: "no directory", opts: CallLogOptions{Policy: callLogPolicy(t), BeadPrefixes: []string{"gt"}}},
		{name: "no policy", opts: CallLogOptions{Dir: t.TempDir(), BeadPrefixes: []string{"gt"}}},
		{name: "no bead prefixes", opts: CallLogOptions{Dir: t.TempDir(), Policy: callLogPolicy(t)}},
		{name: "bad bead prefix", opts: CallLogOptions{Dir: t.TempDir(), Policy: callLogPolicy(t), BeadPrefixes: []string{"Gt-"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if l, err := NewCallLog(tt.opts); err == nil {
				l.Close()
				t.Fatal("NewCallLog succeeded, want an error")
			}
		})
	}
}

// TestCallLogArgvParse pins what argv contributes and what it must never
// contribute: flag values (inline or separate) and non-id operands.
func TestCallLogArgvParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		argv  []string
		verb  string
		flags []string
		beads []string
	}{
		{
			name:  "verb and id",
			argv:  []string{"show", "gt-itjuwu"},
			verb:  "show",
			flags: []string{},
			beads: []string{"gt-itjuwu"},
		},
		{
			name:  "inline flag value is dropped",
			argv:  []string{"update", "gt-itjuwu", "--status=open"},
			verb:  "update",
			flags: []string{"--status"},
			beads: []string{"gt-itjuwu"},
		},
		{
			name:  "separate flag value is dropped",
			argv:  []string{"update", "gt-itjuwu", "--reason", "a reason with gt-fake in it"},
			verb:  "update",
			flags: []string{"--reason"},
			beads: []string{"gt-itjuwu"},
		},
		{
			// bd's tree records no arity for a command flag, so the scanner
			// cannot tell --title's value from an operand: an id-shaped token
			// is logged and free text is not. An extra id-shaped value is a
			// harmless over-log; a dropped id is the bug (gt-37qy44).
			name:  "an id-shaped value of a command flag is logged",
			argv:  []string{"create", "--title", "gt-fake", "refactor-sling"},
			verb:  "create",
			flags: []string{"--title"},
			beads: []string{"gt-fake"},
		},
		{
			name:  "an id after an unknown command flag is logged",
			argv:  []string{"list", "--ready", "gt-abc"},
			verb:  "list",
			flags: []string{"--ready"},
			beads: []string{"gt-abc"},
		},
		{
			name:  "clustered short token logs its first name only",
			argv:  []string{"update", "gt-a", "-nfoo"},
			verb:  "update",
			flags: []string{"-n"},
			beads: []string{"gt-a"},
		},
		{
			name:  "argv the scanner cannot place is unparsed",
			argv:  []string{"--if-status", "open", "show", "gt-a"},
			verb:  unparsedVerb,
			flags: []string{},
			beads: []string{},
		},
		{
			name:  "flags read after the command word are named when the verb cannot be placed",
			argv:  []string{"show", "--json", "--include-comments", "--db"},
			verb:  unparsedVerb,
			flags: []string{"--json", "--include-comments"},
			beads: []string{},
		},
		{
			name:  "unknown prefix is not an id",
			argv:  []string{"show", "refactor-sling"},
			verb:  "show",
			flags: []string{},
			beads: []string{},
		},
		{
			name:  "dotted id and two ids",
			argv:  []string{"dep", "add", "gt-s3rec.7", "hq-cv-abc1"},
			verb:  "dep",
			flags: []string{},
			beads: []string{"gt-s3rec.7", "hq-cv-abc1"},
		},
		{
			name:  "global flag value skipped before the verb",
			argv:  []string{"--db", "hq", "list", "--json"},
			verb:  "list",
			flags: []string{"--db", "--json"},
			beads: []string{},
		},
		{
			name:  "flag-looking operand after separator is not a flag",
			argv:  []string{"show", "--", "gt-itjuwu"},
			verb:  "show",
			flags: []string{},
			beads: []string{"gt-itjuwu"},
		},
		{
			name:  "boolean root flag keeps the bead id after it",
			argv:  []string{"list", "--json", "gt-abc"},
			verb:  "list",
			flags: []string{"--json"},
			beads: []string{"gt-abc"},
		},
		{
			name:  "attached short root flag value is not logged",
			argv:  []string{"list", "-Cdir"},
			verb:  "list",
			flags: []string{"-C"},
			beads: []string{},
		},
		{
			name:  "attached long root flag value is not logged",
			argv:  []string{"list", "--db=beads"},
			verb:  "list",
			flags: []string{"--db"},
			beads: []string{},
		},
		{
			name:  "dash token that names no flag is not logged",
			argv:  []string{"list", "-5"},
			verb:  "list",
			flags: []string{},
			beads: []string{},
		},
		{
			name:  "operand that is not a command word names no verb",
			argv:  []string{"GT-Itjuwu", "gt-abc"},
			verb:  "",
			flags: []string{},
			beads: []string{"gt-abc"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions(t)
			l, err := NewCallLog(opts)
			if err != nil {
				t.Fatalf("NewCallLog: %v", err)
			}
			l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: tt.argv})
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			got := decodeLine(t, readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))[0])
			if got["verb"] != tt.verb || !reflect.DeepEqual(got["flags"], asAny(tt.flags)) ||
				!reflect.DeepEqual(got["beads"], asAny(tt.beads)) {
				t.Errorf("argv %q logged verb %v flags %v beads %v, want %q %v %v",
					tt.argv, got["verb"], got["flags"], got["beads"], tt.verb, tt.flags, tt.beads)
			}
		})
	}
}

// TestCallLogSubcommand is acceptance box 1: a verb with a subcommand table
// logs the second command word, and only a word the table lists. A second word
// the table does not hold, a flag in that position and a verb with no table row
// log no subcommand, so no argument value reaches the line through this field.
func TestCallLogSubcommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "dep remove", argv: []string{"dep", "remove", "gt-a"}, want: "remove"},
		{name: "comments add", argv: []string{"comments", "add", "gt-a", "--text", "a note"}, want: "add"},
		{name: "label list", argv: []string{"label", "list"}, want: "list"},
		{name: "an unknown second word", argv: []string{"dep", "frobnicate", "gt-a"}},
		{name: "a flag value is not a subcommand", argv: []string{"dep", "--format", "remove"}},
		{name: "a boolean root flag leaves no second word", argv: []string{"dep", "--json"}},
		{name: "a verb with no table row", argv: []string{"show", "gt-a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions(t)
			l, err := NewCallLog(opts)
			if err != nil {
				t.Fatalf("NewCallLog: %v", err)
			}
			l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: tt.argv})
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			got := decodeLine(t, readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))[0])
			sub, ok := got["subcommand"]
			if tt.want == "" {
				if ok {
					t.Errorf("argv %q logged subcommand %v, want none", tt.argv, sub)
				}
				return
			}
			if sub != tt.want {
				t.Errorf("argv %q logged subcommand %v, want %q", tt.argv, sub, tt.want)
			}
		})
	}
}

// TestCallLogSubcommandOldLine is acceptance box 2: a line written before the
// subcommand key existed still decodes, and its subcommand is empty.
func TestCallLogSubcommandOldLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A literal line, not one marshaled through the entry type: a fixture that
	// carried the key would not exercise the line this test is about.
	line := `{"ts":"2026-11-18T10:00:00Z","class":"write","caller":"pre-change","verb":"dep","flags":[],"beads":["gt-a"],"exit_code":0,"duration_ms":5}`
	if err := os.WriteFile(filepath.Join(dir, DefaultCallLogName), []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write call log: %v", err)
	}
	got, err := ReadCalls(dir, time.Time{}, 10)
	if err != nil {
		t.Fatalf("ReadCalls: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1", len(got))
	}
	if got[0].Subcommand != "" {
		t.Errorf("Subcommand = %q, want empty", got[0].Subcommand)
	}
}

// asAny is a string slice as encoding/json decodes it.
func asAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// waitCtx bounds one wait in a test: a wait that outlives it fails the test by
// name instead of hanging until the package timeout. The deadline is not a
// sleep; every wait it bounds returns as soon as its event happens.
func waitCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// TestCallLogBeadsAnyPosition: a bead id is logged wherever it sits in argv,
// before or after a flag. The scanner decides which tokens are operands, so an
// id-shaped value of an unknown command flag (--reason gt-b) is logged too: a
// dropped id is the bug, an extra id-shaped value a harmless over-log. The line
// is read back through Log, so the call site that builds it is tested.
func TestCallLogBeadsAnyPosition(t *testing.T) {
	t.Parallel()
	tooLong := "gt-" + strings.Repeat("a", 100)
	for _, tc := range []struct {
		name string
		argv []string
		want []string
	}{
		{"ids after a value flag are logged", []string{"close", "--reason", "fixed", "gt-abc1", "gt-abc2"}, []string{"gt-abc1", "gt-abc2"}},
		{"an id and a later id-shaped value are both logged", []string{"close", "gt-abc1", "--reason", "gt-abc2"}, []string{"gt-abc1", "gt-abc2"}},
		{"an id-shaped value before an id is logged too", []string{"close", "--reason", "gt-abc2", "gt-abc1"}, []string{"gt-abc2", "gt-abc1"}},
		{"an id after an unknown command flag is logged", []string{"close", "--force", "gt-abc1"}, []string{"gt-abc1"}},
		{"ids after -- are logged", []string{"close", "--", "gt-abc1", "gt-abc2"}, []string{"gt-abc1", "gt-abc2"}},
		{"a known root flag's value is not logged, the id after it is", []string{"--db", "gt-bbbb", "show", "gt-aaaa"}, []string{"gt-aaaa"}},
		{"a boolean root flag keeps the id after it", []string{"show", "--json", "gt-abc1"}, []string{"gt-abc1"}},
		{"an unknown prefix is not logged", []string{"close", "gt-abc1", "zz-abc2"}, []string{"gt-abc1"}},
		{"a suffix past the bound is not logged", []string{"close", "gt-abc1", tooLong}, []string{"gt-abc1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var line []byte
			l, err := newCallLog(testOptions(t), func(b []byte) error {
				line = b
				return nil
			})
			if err != nil {
				t.Fatalf("newCallLog: %v", err)
			}
			l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: tc.argv})
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			got := decodeLine(t, string(line))["beads"]
			if !reflect.DeepEqual(got, asAny(tc.want)) {
				t.Errorf("argv %q logged beads %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}

// TestCallLogBeadsCapAfterFlag: ids after a flag count against maxLoggedItems
// the way ids before one do.
func TestCallLogBeadsCapAfterFlag(t *testing.T) {
	t.Parallel()
	l, err := newCallLog(testOptions(t), func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	argv := []string{"close", "--reason", "fixed"}
	for i := 0; i < 3*maxLoggedItems; i++ {
		argv = append(argv, "gt-aaaa")
	}
	if got := len(l.parseArgv(argv).beads); got != maxLoggedItems {
		t.Errorf("beads logged = %d, want %d", got, maxLoggedItems)
	}
}

// TestCallLogLoggedCountsAreBounded: an argv with hundreds of flags or ids logs
// at most maxLoggedItems of each.
func TestCallLogLoggedCountsAreBounded(t *testing.T) {
	t.Parallel()
	l, err := newCallLog(testOptions(t), func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	argv := []string{"close"}
	for i := 0; i < 3*maxLoggedItems; i++ {
		argv = append(argv, "gt-aaaa")
	}
	if got := len(l.parseArgv(argv).beads); got != maxLoggedItems {
		t.Errorf("beads logged = %d, want %d", got, maxLoggedItems)
	}
}

// TestCallLogSentinelNamedKey: a caller-chosen actor that spells a sentinel
// bucket gets a key of its own, so a caller can never be counted as that
// sentinel (gt-1eqwnn).
func TestCallLogSentinelNamedKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		actor string
		key   string
		ok    bool
	}{
		{name: "none sentinel", actor: "(none)", key: namedNoneActor, ok: true},
		{name: "other sentinel", actor: "(other)", key: namedOtherActor, ok: true},
		{name: "empty", actor: "", key: "", ok: false},
		{name: "none without brackets", actor: "none", key: "", ok: false},
		{name: "named actor", actor: "actor01", key: "", ok: false},
		{name: "case differs", actor: "(Other)", key: "", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, ok := sentinelNamedKey(tt.actor)
			if key != tt.key || ok != tt.ok {
				t.Fatalf("sentinelNamedKey(%q) = (%q, %v), want (%q, %v)", tt.actor, key, ok, tt.key, tt.ok)
			}
		})
	}
	noneKey, _ := sentinelNamedKey(noneActor)
	otherKey, _ := sentinelNamedKey(otherActor)
	if noneKey == otherKey {
		t.Fatalf("sentinel keys collide: %q", noneKey)
	}
}

// TestCallLogSentinelNamedActor: an actor the caller names "(none)" or "(other)"
// counts under its own key, so the (none) bucket holds only the call that named
// no actor and the (other) bucket holds no call at all (gt-2amphc).
func TestCallLogSentinelNamedActor(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := newCallLog(opts, func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: "(none)", Argv: []string{"list"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: "(other)", Argv: []string{"list"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"list"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats().Actors
	want := map[string]ActorStats{
		noneActor:       {Reads: 1},
		namedNoneActor:  {Reads: 1},
		namedOtherActor: {Reads: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Actors = %+v, want %+v (overflow bucket %s must be absent)", got, want, otherActor)
	}
}

// TestCallLogSentinelNamedActorNoSlot: a named sentinel actor takes no slot of
// the maxActorKeys cap. With the map already at the cap, an actor the caller
// names "(none)" still counts under its own key, and a further distinct name
// counts under (other) (gt-2amphc).
func TestCallLogSentinelNamedActorNoSlot(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := newCallLog(opts, func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	for i := 0; i < maxActorKeys; i++ {
		l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: fmt.Sprintf("actor%02d", i), Argv: []string{"list"}})
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: noneActor, Argv: []string{"list"}})
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: fmt.Sprintf("actor%02d", maxActorKeys), Argv: []string{"list"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats().Actors
	if want := (ActorStats{Reads: 1}); got[namedNoneActor] != want {
		t.Errorf("actor %s = %+v, want %+v; the sentinel-named actor took a cap slot", namedNoneActor, got[namedNoneActor], want)
	}
	if want := (ActorStats{Reads: 1}); got[otherActor] != want {
		t.Errorf("actor %s = %+v, want %+v", otherActor, got[otherActor], want)
	}
	if len(got) != maxActorKeys+2 {
		t.Errorf("kept %d actor keys, want %d", len(got), maxActorKeys+2)
	}
}

// TestCallLogSentinelNamedActorCap pins the sentinel-named actor at the actor
// cap: with maxActorKeys named actors kept, a call whose actor the caller names
// "(none)" counts under its own key, and the (other) overflow bucket stays empty
// (gt-ydztac).
func TestCallLogSentinelNamedActorCap(t *testing.T) {
	t.Parallel()
	l, err := newCallLog(testOptions(t), func([]byte) error { return nil })
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	for i := 0; i < maxActorKeys; i++ {
		l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: fmt.Sprintf("actor%02d", i), Argv: []string{"list"}})
	}
	l.Log(CallRecord{Class: "daemon", Caller: "c", Actor: noneActor, Argv: []string{"list"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := l.Stats().Actors
	if want := (ActorStats{Reads: 1}); got[namedNoneActor] != want {
		t.Errorf("actor %s = %+v, want %+v; the sentinel-named actor lost its own key at the cap", namedNoneActor, got[namedNoneActor], want)
	}
	if s, ok := got[otherActor]; ok {
		t.Errorf("actor %s = %+v, want the bucket absent when only the sentinel-named actor follows the cap", otherActor, s)
	}
	if want := maxActorKeys + 1; len(got) != want {
		t.Errorf("kept %d actor keys, want %d", len(got), want)
	}
}

// TestCallLogRefusalCodes: each of the gateway's twelve refusal codes is logged
// and counted as written, and any other refusal value is logged as the fixed
// placeholder (unknown), which Stats counts under its own key, not (other).
func TestCallLogRefusalCodes(t *testing.T) {
	t.Parallel()
	rows := []struct {
		refusal string
		want    string
	}{
		{codeBadRequest, "bad_request"},
		{codeUnauthorized, "unauthorized"},
		{codeForbidden, "forbidden"},
		{codeSQLNotReadOnly, "sql-not-read-only"},
		{codeSQLNotCataloged, "sql-not-cataloged"},
		{codeTooManyCalls, "too_many_calls"},
		{codeUnavailable, "unavailable"},
		{codeRefusalsSuppressed, "refusals_suppressed"},
		{codeStdinTooLarge, "stdin_too_large"},
		{codeMethod, "method_not_allowed"},
		{codeNotFound, "not_found"},
		{codeInternal, "gateway_failed"},
		{"Forbidden", "(unknown)"},
		{"rm -rf /", "(unknown)"},
	}
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	wantCounts := map[string]uint64{}
	for _, row := range rows {
		l.Log(CallRecord{Class: "read", Caller: "c", Argv: []string{"show", "gt-abc"}, ExitCode: ExitRefused, Refusal: row.refusal})
		wantCounts[row.want]++
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	if len(lines) != len(rows) {
		t.Fatalf("wrote %d lines, want %d", len(lines), len(rows))
	}
	for i, row := range rows {
		if got := decodeLine(t, lines[i])["refusal"]; got != row.want {
			t.Errorf("refusal %q logged as %v, want %s", row.refusal, got, row.want)
		}
	}
	if got := l.Stats().Refusals; !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("Refusals = %v, want %v", got, wantCounts)
	}
}

// TestCallLogProvenKey: proven is written when the record names an identity and
// left out when it names none. The longest identity reaches the line whole, so
// its bound is the identity's size, not the plain field's.
func TestCallLogProvenKey(t *testing.T) {
	t.Parallel()
	longest := "operator." + strings.Repeat("c", maxCallerBytes)
	cases := []struct{ name, proven, want string }{
		{"token identity", "daemon.dipper", "daemon.dipper"},
		{"longest identity kept whole", longest, longest},
		{"no token names none", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			log.Log(CallRecord{Class: "daemon", Caller: "daemon.spec-tick", Proven: tc.proven, Argv: []string{"show", "gt-abc"}})
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			proven, ok := decodeLine(t, got[0])["proven"]
			if tc.want == "" && ok || tc.want != "" && proven != tc.want {
				t.Errorf("proven = %v (present %v), want %q (line %q)", proven, ok, tc.want, got[0])
			}
		})
	}
}

// TestCallLogOrigin: a line carries origin only when the value matches
// ^[a-z][a-z-]{0,23}$; any other value, and an absent header, writes no key.
func TestCallLogOrigin(t *testing.T) {
	t.Parallel()
	longest := "a" + strings.Repeat("b", 23)
	cases := []struct{ name, origin, want string }{
		{"named command kept", "sling", "sling"},
		{"hyphenated command kept", "mol-sling", "mol-sling"},
		{"longest command kept whole", longest, longest},
		{"absent header writes no key", "", ""},
		{"space refused", "gt sling", ""},
		{"digit refused", "sling2", ""},
		{"slash refused", "sling/x", ""},
		{"over 24 characters refused", longest + "c", ""},
		{"uppercase refused", "Sling", ""},
		{"newline refused", "sling\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			log.Log(CallRecord{Class: "daemon", Caller: "daemon.spec-tick", Origin: tc.origin, Argv: []string{"show", "gt-abc"}})
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			origin, ok := decodeLine(t, got[0])["origin"]
			if tc.want == "" && ok || tc.want != "" && origin != tc.want {
				t.Errorf("origin = %v (present %v), want %q (line %q)", origin, ok, tc.want, got[0])
			}
		})
	}
}

// TestCallLogOriginFromHeader: a served call's line names its X-Gt-Origin.
func TestCallLogOriginFromHeader(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	log := newTestCallLogWithDir(t, logDir)
	g := newTestGateway(t, mustStore(t), log, stdoutThenExit{})
	req := execRequest(t, testReadToken, Request{Argv: []string{"show"}}, "")
	req.Header.Set("X-Gt-Origin", "sling")
	g.ServeHTTP(httptest.NewRecorder(), req)
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	lines := readLines(t, filepath.Join(logDir, DefaultCallLogName))
	if len(lines) != 1 {
		t.Fatalf("call log lines = %d, want 1", len(lines))
	}
	if got := decodeLine(t, lines[0])["origin"]; got != "sling" {
		t.Errorf("origin = %v, want %q (line %q)", got, "sling", lines[0])
	}
}
