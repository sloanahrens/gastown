package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// outboxApplyOn is a daemon on the town root that logs to nowhere (gt-a6yrpt).
func outboxApplyOn(root string) *Daemon {
	return &Daemon{config: &Config{TownRoot: root}, logger: log.New(io.Discard, "", 0)}
}

// outboxApplyItems runs the registered collector for the kind (gt-eduqxx).
func outboxApplyItems(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	items, err := collectorFor(t, s, attention.KindOutboxApplyFailed).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// TestAttentionOutboxApplyNotedFailureRaisesHighItem: a noted seat raises one
// high item keyed by the seat, carrying the apply error text (gt-eduqxx).
func TestAttentionOutboxApplyNotedFailureRaisesHighItem(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "apply boom")
	items := outboxApplyItems(t, &attentionSources{outboxApplyFailed: d.outboxApplyFailures})
	if len(items) != 1 || items[0].Key != attention.RuleOutboxApplyFailed+":sbx-able" ||
		items[0].Severity != attention.SeverityHigh || !strings.Contains(items[0].Summary, "apply boom") {
		t.Fatalf("the tick raised %+v, want one high item for sbx-able carrying the apply error", items)
	}
}

// TestAttentionOutboxApplyRepeatNoteKeepsOneItemWithNewestCause: a second note for
// the seat keeps one item at the higher count, with the newest cause (gt-eduqxx).
func TestAttentionOutboxApplyRepeatNoteKeepsOneItemWithNewestCause(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "first boom")
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "second boom")
	items := outboxApplyItems(t, &attentionSources{outboxApplyFailed: d.outboxApplyFailures})
	if len(items) != 1 || !strings.Contains(items[0].Summary, "(2 failed passes): second boom") {
		t.Fatalf("the tick raised %+v, want one item at two failed passes with the newest cause", items)
	}
}

// TestAttentionOutboxApplyClearedSeatRemovesItem: clearing the seat removes its
// item on the next tick (gt-eduqxx).
func TestAttentionOutboxApplyClearedSeatRemovesItem(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	s := &attentionSources{outboxApplyFailed: d.outboxApplyFailures}
	if n := len(outboxApplyItems(t, s)); n != 1 {
		t.Fatalf("the tick raised %d items before the clear, want one", n)
	}
	d.clearOutboxApplyFailed("sbx-able")
	if items := outboxApplyItems(t, s); len(items) != 0 {
		t.Errorf("the tick after the clear raised %+v, want none", items)
	}
}

// TestAttentionOutboxApplyNilSourceRaisesNothing: a nil source raises nothing
// and returns no error (gt-eduqxx).
func TestAttentionOutboxApplyNilSourceRaisesNothing(t *testing.T) {
	t.Parallel()
	if items := outboxApplyItems(t, &attentionSources{}); len(items) != 0 {
		t.Errorf("a nil source raised %+v, want none", items)
	}
}

// TestAttentionOutboxApplyFailureSurvivesRestart: a failure noted on one daemon is
// returned by a second daemon on the same town root, as after a roll (gt-a6yrpt).
func TestAttentionOutboxApplyFailureSurvivesRestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outboxApplyOn(root).noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "apply boom")
	got := outboxApplyOn(root).outboxApplyFailures()
	if len(got) != 1 || got[0].Seat != "sbx-able" || got[0].Cause != "apply boom" || got[0].Count != 1 {
		t.Fatalf("a restarted daemon read %+v, want the sbx-able failure at one pass", got)
	}
}

// TestAttentionOutboxApplyClearSurvivesRestart: a clear on a restarted daemon is
// kept by the next one, so the seat stays gone (gt-a6yrpt).
func TestAttentionOutboxApplyClearSurvivesRestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outboxApplyOn(root).noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	second := outboxApplyOn(root)
	if n := len(second.outboxApplyFailures()); n != 1 {
		t.Fatalf("a restarted daemon read %d failures before the clear, want one", n)
	}
	second.clearOutboxApplyFailed("sbx-able")
	if got := outboxApplyOn(root).outboxApplyFailures(); len(got) != 0 {
		t.Fatalf("a third daemon read %+v after the clear, want none", got)
	}
}

// corruptStoreRoot is a town root whose store file holds corrupt JSON (gt-mz2duj).
func corruptStoreRoot(t *testing.T) (root, path string) {
	t.Helper()
	root = t.TempDir()
	path = filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("making the daemon dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0644); err != nil {
		t.Fatalf("writing the corrupt file: %v", err)
	}
	return root, path
}

// TestAttentionOutboxApplyStoreCorruptFileRaisesItem: a corrupt store file raises one
// store item naming the file, not its content; the next note replaces the file and the
// item clears, for this daemon and one started after it (gt-mz2duj, gt-c03uzu).
func TestAttentionOutboxApplyStoreCorruptFileRaisesItem(t *testing.T) {
	t.Parallel()
	root, path := corruptStoreRoot(t)
	d := outboxApplyOn(root)
	got := d.outboxApplyFailures()
	if len(got) != 1 || got[0].Seat != "outbox-apply-failed-store" || got[0].Bead != "outbox_apply_failed.json" ||
		got[0].Count != 1 || !strings.Contains(got[0].Cause, "outbox_apply_failed.json") || strings.Contains(got[0].Cause, "not json") {
		t.Fatalf("a corrupt file read %+v, want one store item naming the file and not its content", got)
	}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the store file: %v", err)
	}
	var seats map[string]attention.OutboxApplyFailed
	if err := json.Unmarshal(data, &seats); err != nil || seats["sbx-able"].Count != 1 {
		t.Fatalf("the next note left %q, want valid JSON with sbx-able at one pass", data)
	}
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "sbx-able" {
		t.Fatalf("after the note the snapshot is %+v, want only sbx-able", got)
	}
	if got := outboxApplyOn(root).outboxApplyFailures(); len(got) != 1 || got[0].Seat != "sbx-able" {
		t.Fatalf("a daemon started after the note read %+v, want only sbx-able", got)
	}
}

// TestAttentionOutboxApplyStoreFailedWriteKeepsCorruptItem: a write that fails keeps the
// corrupt-file item standing, and the next write that lands clears it (gt-c03uzu).
func TestAttentionOutboxApplyStoreFailedWriteKeepsCorruptItem(t *testing.T) {
	t.Parallel()
	root, path := corruptStoreRoot(t)
	d := outboxApplyOn(root)
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "outbox-apply-failed-store" {
		t.Fatalf("a corrupt file read %+v, want the store item", got)
	}
	// A directory at the path makes the write's rename fail, as root too.
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the corrupt file: %v", err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatalf("making a directory at the store path: %v", err)
	}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	if got := d.outboxApplyFailures(); len(got) != 2 || got[0].Seat != "outbox-apply-failed-store" || got[1].Seat != "sbx-able" {
		t.Fatalf("after the failed write the snapshot is %+v, want the store item and sbx-able", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the empty directory: %v", err)
	}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "sbx-able" {
		t.Fatalf("after the write that landed the snapshot is %+v, want only sbx-able", got)
	}
}

// TestAttentionOutboxApplyStoreUnreadableFileHoldsWrites: an unreadable store raises the
// store item, holds writes and retries the read; the notes made meanwhile are kept (gt-mz2duj).
func TestAttentionOutboxApplyStoreUnreadableFileHoldsWrites(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("making a directory at the store path: %v", err)
	}
	d := outboxApplyOn(root)
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "outbox-apply-failed-store" || !strings.Contains(got[0].Cause, "cannot be read") {
		t.Fatalf("an unreadable store read %+v, want one store item saying it cannot be read", got)
	}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Fatalf("a held write changed the store path (stat %v, error %v), want it still a directory", fi, err)
	}
	if got := d.outboxApplyFailures(); len(got) != 2 || got[0].Seat != "outbox-apply-failed-store" || got[1].Seat != "sbx-able" {
		t.Fatalf("the second snapshot is %+v, want the store item and the held sbx-able note", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the empty directory: %v", err)
	}
	file := `{"other-seat":{"Seat":"other-seat","Rig":"gastown","Bead":"gt-other","Cause":"old","Count":1},"sbx-able":{"Seat":"sbx-able","Rig":"gastown","Bead":"gt-able","Cause":"old","Count":2}}`
	if err := os.WriteFile(path, []byte(file), 0644); err != nil {
		t.Fatalf("writing the store file: %v", err)
	}
	got := d.outboxApplyFailures()
	if len(got) != 2 || got[0].Seat != "other-seat" || got[1].Seat != "sbx-able" || got[1].Count != 3 || got[1].Cause != "boom" {
		t.Fatalf("after the read succeeded the snapshot is %+v, want the file's seats with the held note added and no store item", got)
	}
}

// TestAttentionOutboxApplyStoreClearWhileUnreadableStaysCleared: a seat cleared while the
// store cannot be read does not return once it reads again; the file's other seat stays (gt-cqi7li).
func TestAttentionOutboxApplyStoreClearWhileUnreadableStaysCleared(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("making a directory at the store path: %v", err)
	}
	var buf bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: root}, logger: log.New(&buf, "", 0)}
	d.clearOutboxApplyFailed("sbx-able")
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the directory: %v", err)
	}
	file := `{"other-seat":{"Seat":"other-seat","Rig":"gastown","Bead":"gt-other","Cause":"old","Count":1},"sbx-able":{"Seat":"sbx-able","Rig":"gastown","Bead":"gt-able","Cause":"old","Count":2}}`
	if err := os.WriteFile(path, []byte(file), 0644); err != nil {
		t.Fatalf("writing the store file: %v", err)
	}
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "other-seat" {
		t.Fatalf("after the file reads again the snapshot is %+v, want only other-seat", got)
	}
}

// TestAttentionOutboxApplyStoreNoteAfterClearWhileUnreadableStands: a seat cleared and then
// noted again while the store cannot be read keeps the new note's cause and its own count
// once it reads again, not the file's old count added on top (gt-cqi7li).
func TestAttentionOutboxApplyStoreNoteAfterClearWhileUnreadableStands(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("making a directory at the store path: %v", err)
	}
	var buf bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: root}, logger: log.New(&buf, "", 0)}
	d.clearOutboxApplyFailed("sbx-able")
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the directory: %v", err)
	}
	file := `{"sbx-able":{"Seat":"sbx-able","Rig":"gastown","Bead":"gt-able","Cause":"old","Count":2}}`
	if err := os.WriteFile(path, []byte(file), 0644); err != nil {
		t.Fatalf("writing the store file: %v", err)
	}
	if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Seat != "sbx-able" || got[0].Cause != "boom" || got[0].Count != 1 {
		t.Fatalf("after the file reads again the snapshot is %+v, want sbx-able with the new cause at one pass", got)
	}
}

// TestAttentionOutboxApplyStoreUnreadableLogsOnceAndRecovers: failed reads log the
// unreadable line once, and the first read that works again logs the readable-again line once (gt-cqi7li).
func TestAttentionOutboxApplyStoreUnreadableLogsOnceAndRecovers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("making a directory at the store path: %v", err)
	}
	var buf bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: root}, logger: log.New(&buf, "", 0)}
	for i := 0; i < 3; i++ {
		d.outboxApplyFailures()
	}
	if n := strings.Count(buf.String(), "cannot read outbox_apply_failed.json, holding writes"); n != 1 {
		t.Fatalf("three failed reads logged the unreadable line %d times, want once", n)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0644); err != nil {
		t.Fatalf("writing the store file: %v", err)
	}
	d.outboxApplyFailures()
	d.outboxApplyFailures()
	if n := strings.Count(buf.String(), "outbox-apply-failed store: outbox_apply_failed.json is readable again"); n != 1 {
		t.Fatalf("the recovery logged the readable-again line %d times, want once", n)
	}
}

// TestAttentionOutboxApplyEmptyTownRootStaysInMemory: a daemon with no town root
// notes and snapshots in memory and writes no state file (gt-a6yrpt).
func TestAttentionOutboxApplyEmptyTownRootStaysInMemory(t *testing.T) {
	t.Parallel()
	fresh := t.TempDir()
	for _, cfg := range []*Config{nil, {}} {
		d := &Daemon{config: cfg, logger: log.New(io.Discard, "", 0)}
		d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
		if got := d.outboxApplyFailures(); len(got) != 1 || got[0].Count != 1 {
			t.Fatalf("a daemon with no town root read %+v, want the failure in memory", got)
		}
		for _, p := range []string{filepath.Join(fresh, "daemon", "outbox_apply_failed.json"), filepath.Join("daemon", "outbox_apply_failed.json")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("a daemon with no town root left a state file at %s (stat error %v)", p, err)
			}
		}
	}
}
