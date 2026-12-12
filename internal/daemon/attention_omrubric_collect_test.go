package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

func writeOMConfig(t *testing.T, town, rig, content string) {
	if err := os.MkdirAll(filepath.Join(town, rig, "mayor", "rig"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, rig, "mayor", "rig", ".om.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOMRubricCollectRaisesClearsAndRoutesReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	writeOMConfig(t, f.d.config.TownRoot, "one", `{"rubric":[{"name":"fail-open-branch"}]}`)
	writeOMConfig(t, f.d.config.TownRoot, "two", `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`)
	if err := os.MkdirAll(filepath.Join(f.d.config.TownRoot, "bare", "mayor", "rig"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.src.landingRigs = func() []string { return []string{"one", "two", "bare", "gone", "../escape"} }
	f.src.omConfig = f.d.rigOMConfig
	st := f.tick(t, now)
	for rig, sub := range map[string]string{"one": "omits alarming-branch", "two": "", "bare": "", "gone": "could not be read", "../escape": "could not be read"} {
		it, ok := attention.Find(st, attention.RuleOMRubric+":"+rig)
		if ok != (sub != "") || !strings.Contains(it.Summary, sub) {
			t.Fatalf("items = %+v, want rig %s to raise %q", st.Items, rig, sub)
		}
	}
	writeOMConfig(t, f.d.config.TownRoot, "one", `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`)
	st = f.tick(t, now.Add(time.Minute))
	if _, ok := attention.Find(st, attention.RuleOMRubric+":one"); ok {
		t.Fatalf("items = %+v, want the item cleared", st.Items)
	}
	if items, err := collectorFor(t, &attentionSources{}, attention.KindOMRubric).collect(t.Context()); err != nil || len(items) != 0 {
		t.Fatalf("items = %+v err = %v, want none for a nil read", items, err)
	}
}
