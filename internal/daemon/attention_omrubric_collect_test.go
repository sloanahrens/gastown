package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

const omBoth, omOmitsAlarming = `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`, `{"rubric":[{"name":"fail-open-branch"}]}`

func writeOMConfig(t *testing.T, town, rig, content string) {
	p := filepath.Join(town, rig, "mayor", "rig", ".om.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOMRubricCollectRaisesClearsAndRoutesReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	writeOMConfig(t, f.d.config.TownRoot, "one", omOmitsAlarming)
	writeOMConfig(t, f.d.config.TownRoot, "two", omBoth)
	f.src.landingRigs = func() []string { return []string{"one", "two", "absent"} }
	f.src.omConfig = f.d.rigOMConfig
	st := f.tick(t, now)
	if it, ok := attention.Find(st, attention.RuleOMRubric+":one"); !ok || it.Kind != attention.KindOMRubric {
		t.Fatalf("items = %+v, want one item for rig one", st.Items)
	}
	for _, rig := range []string{"two", "absent"} {
		if _, ok := attention.Find(st, attention.RuleOMRubric+":"+rig); ok {
			t.Fatalf("items = %+v, want no item for %s", st.Items, rig)
		}
	}
	writeOMConfig(t, f.d.config.TownRoot, "one", omBoth)
	st = f.tick(t, now.Add(time.Minute))
	if _, ok := attention.Find(st, attention.RuleOMRubric+":one"); ok {
		t.Fatalf("items = %+v, want the item cleared", st.Items)
	}
	bad := &attentionSources{landingRigs: func() []string { return []string{"one"} }, omConfig: func(string) ([]byte, error) { return nil, errors.New("permission denied") }}
	if items, err := collectorFor(t, bad, attention.KindOMRubric).collect(t.Context()); err != nil || len(items) != 1 {
		t.Fatalf("items = %+v err = %v, want one unreadable item", items, err)
	}
	none := &attentionSources{landingRigs: func() []string { return []string{"one"} }}
	if items, err := collectorFor(t, none, attention.KindOMRubric).collect(t.Context()); err != nil || len(items) != 0 {
		t.Fatalf("items = %+v err = %v, want none for a nil read", items, err)
	}
}
