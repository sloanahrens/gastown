package gitfake

import (
	"testing"
	"time"
)

// TestCommitsSinceCutCountsFromTheCut: the fake counts what log --format=%H
// --since reaches back to the branch's cut less a day, and refuses unknown
// target, head or merge-base revisions.
func TestCommitsSinceCutCountsFromTheCut(t *testing.T) {
	t.Parallel()
	f := New()
	dir := t.TempDir()
	f.InitBare(t, dir)
	f.Commit(t, dir, "main", "old", map[string]string{"a.txt": "0\n"})
	f.mu.Lock()
	f.seq += int((48 * time.Hour) / time.Second)
	f.mu.Unlock()
	cut := f.Commit(t, dir, "main", "cut", map[string]string{"a.txt": "1\n"})
	f.SetRef(t, dir, "refs/heads/topic", cut)
	topic := f.Commit(t, dir, "topic", "branch work", map[string]string{"b.txt": "x\n"})
	f.Commit(t, dir, "main", "after one", map[string]string{"a.txt": "2\n"})
	f.Commit(t, dir, "main", "after two", map[string]string{"a.txt": "3\n"})

	h := f.Open(dir).(*handle)
	got, err := h.CommitsSinceCut("main", topic, cut)
	if err != nil || got != 3 {
		t.Fatalf("CommitsSinceCut = %d, %v; want 3", got, err)
	}
	for _, tt := range []struct{ name, target, head, base string }{
		{"unknown merge base", "main", topic, "no-such-merge-base"},
		{"unknown target", "no-such-target", topic, cut},
		{"unknown head", "main", "no-such-head", cut},
	} {
		if _, err := h.CommitsSinceCut(tt.target, tt.head, tt.base); err == nil {
			t.Errorf("%s: CommitsSinceCut succeeded, want an error", tt.name)
		}
	}
	bare := f.Open(t.TempDir()).(*handle)
	if _, err := bare.CommitsSinceCut("main", topic, cut); err == nil {
		t.Error("no repository: CommitsSinceCut succeeded, want an error")
	}
}
