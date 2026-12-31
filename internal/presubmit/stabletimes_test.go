package presubmit

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	stableRootID = "8000000000000000000000000000000000000000"
	stableAID    = "0000000a00000000000000000000000000000000"
	stableBID    = "17d7840000000000000000000000000000000000"
	stableDirID  = "ffffffff00000000000000000000000000000000"
)

// stableGit answers the two commands StableTimes reads and fails on any other, so the unit test runs
// no process.
type stableGit struct {
	tree, listing    string
	treeErr, listErr error
}

func (g stableGit) run(args []string) ([]byte, error) {
	switch strings.Join(args, " ") {
	case "rev-parse HEAD^{tree}":
		return []byte(g.tree), g.treeErr
	case "ls-tree -r -t -z HEAD":
		return []byte(g.listing), g.listErr
	}
	return nil, errors.New("unexpected git command " + strings.Join(args, " "))
}

// stableWant recomputes the stated time formula from an object id.
func stableWant(t *testing.T, id string) time.Time {
	t.Helper()
	n, err := strconv.ParseUint(id[:8], 16, 32)
	if err != nil {
		t.Fatalf("parse object id %q: %v", id, err)
	}
	return time.Unix(946684800+int64(n%400000000), 0) //nolint:gosec // G115: a 32-bit value modulo 400000000 fits in int64
}

func TestStableTimesSetsTimesFromObjectIds(t *testing.T) {
	t.Parallel()
	g := stableGit{tree: stableRootID + "\n", listing: "100644 blob " + stableAID + "\ta.go\x00" +
		"100755 blob " + stableBID + "\tbin/tool\x00" + "040000 tree " + stableDirID + "\tinternal\x00"}
	want := map[string]time.Time{".": stableWant(t, stableRootID), "a.go": stableWant(t, stableAID),
		"bin/tool": stableWant(t, stableBID), "internal": stableWant(t, stableDirID)}
	runs := []map[string]time.Time{{}, {}}
	for i, got := range runs {
		if err := StableTimes(g.run, func(path string, at time.Time) error { got[path] = at; return nil }); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	for path, at := range want {
		if !runs[0][path].Equal(at) || !runs[1][path].Equal(at) {
			t.Errorf("time of %q = %v then %v, want %v", path, runs[0][path], runs[1][path], at)
		}
	}
	if len(runs[0]) != len(want) {
		t.Fatalf("set %d paths, want %d: %v", len(runs[0]), len(want), runs[0])
	}
	if runs[0]["a.go"].Equal(runs[0]["bin/tool"]) {
		t.Fatalf("files with different object ids got the same time %v", runs[0]["a.go"])
	}
}

func TestStableTimesSkipsSymlinksAndSubmodules(t *testing.T) {
	t.Parallel()
	g := stableGit{tree: stableRootID + "\n", listing: "100644 blob " + stableAID + "\ta.go\x00" +
		"120000 blob " + stableBID + "\tlink\x00" + "160000 commit " + stableDirID + "\tsub\x00"}
	got := map[string]bool{}
	if err := StableTimes(g.run, func(path string, at time.Time) error { got[path] = true; return nil }); err != nil {
		t.Fatalf("StableTimes: %v", err)
	}
	if got["link"] || got["sub"] {
		t.Fatalf("set a time on a skipped entry: %v", got)
	}
	if !got["a.go"] || !got["."] {
		t.Fatalf("did not set the regular file and root: %v", got)
	}
}

func TestStableTimesSetFailureKeepsTheRest(t *testing.T) {
	t.Parallel()
	g := stableGit{tree: stableRootID + "\n", listing: "100644 blob " + stableAID + "\ta.go\x00" +
		"100644 blob " + stableBID + "\tb.go\x00" + "040000 tree " + stableDirID + "\tinternal\x00"}
	bad := map[string]bool{"b.go": true, "internal": true}
	var set []string
	err := StableTimes(g.run, func(path string, at time.Time) error {
		if bad[path] {
			return errors.New("permission denied")
		}
		set = append(set, path)
		return nil
	})
	if err == nil {
		t.Fatal("StableTimes succeeded although two paths could not be set")
	}
	if !strings.Contains(err.Error(), "2 path") || !strings.Contains(err.Error(), "b.go") {
		t.Fatalf("error %q does not name the count 2 and the first failing path b.go", err)
	}
	if !slices.Contains(set, ".") || !slices.Contains(set, "a.go") || slices.Contains(set, "internal") {
		t.Fatalf("paths set = %v, want the root and a.go and not internal", set)
	}
}

func TestStableTimesRefusesBadInput(t *testing.T) {
	t.Parallel()
	boom := errors.New("git failed")
	const good = "100644 blob " + stableAID + "\ta.go\x00"
	tests := []struct {
		name    string
		git     stableGit
		want    string
		wantErr error
	}{
		{"rev-parse fails", stableGit{treeErr: boom, listing: good}, "rev-parse", boom},
		{"ls-tree fails", stableGit{tree: stableRootID + "\n", listErr: boom}, "ls-tree", boom},
		{"tree id is too short", stableGit{tree: "abc\n", listing: good}, "HEAD^{tree}", nil},
		{"an entry has no tab", stableGit{tree: stableRootID + "\n", listing: "100644 blob " + stableAID + " a.go\x00"}, "no tab", nil},
		{"an entry has too few fields", stableGit{tree: stableRootID + "\n", listing: "100644 blob\t\x00"}, "fields", nil},
		{"an unknown mode", stableGit{tree: stableRootID + "\n", listing: "100664 blob " + stableAID + "\ta.go\x00"}, "100664", nil},
		{"an object id that is not hex", stableGit{tree: stableRootID + "\n", listing: "100644 blob zzzzzzzz\ta.go\x00"}, "object id", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := 0
			err := StableTimes(tc.git.run, func(string, time.Time) error { set++; return nil })
			if err == nil {
				t.Fatalf("StableTimes succeeded, want an error naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name %q", err, tc.want)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error %v does not wrap %v", err, tc.wantErr)
			}
			if set != 0 {
				t.Fatalf("a refused run set times on %d paths, want 0", set)
			}
		})
	}
}
