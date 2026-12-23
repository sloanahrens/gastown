package daemon

import (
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

// TestAttentionOutboxApplyCorruptFileReadsEmptyThenIsReplaced: a corrupt store file
// reads as empty, and the next note writes valid JSON over it (gt-a6yrpt).
func TestAttentionOutboxApplyCorruptFileReadsEmptyThenIsReplaced(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "daemon", "outbox_apply_failed.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("making the daemon dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0644); err != nil {
		t.Fatalf("writing the corrupt file: %v", err)
	}
	d := outboxApplyOn(root)
	if got := d.outboxApplyFailures(); len(got) != 0 {
		t.Fatalf("a corrupt file read %+v, want empty", got)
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
