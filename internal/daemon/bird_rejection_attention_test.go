package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/authorkind"
	"github.com/steveyegge/gastown/internal/land"
)

// TestBirdRejectionCollectorRaisesOneItemPerBird: three rejections raise one item; no log raises none.
func TestBirdRejectionCollectorRaisesOneItemPerBird(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	for _, id := range []string{"gt-a", "gt-b", "gt-c"} {
		if err := land.TownReviewsFile(f.d.config.TownRoot).Append(land.ReviewRecord{BeadID: id, Branch: "crew/owl/1", AuthorKind: authorkind.Crew, Verdict: land.VerdictRequestChanges, At: now.Add(-time.Hour)}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	items, err := collectorFor(t, f.src, attention.KindBirdRejections).collect(context.Background())
	if err != nil || len(items) != 1 || items[0].Key != "bird-rejections:owl" || items[0].Kind != attention.KindBirdRejections {
		t.Fatalf("collect = %+v, %v; want one bird-rejections:owl item", items, err)
	}
	if items, err := collectorFor(t, newAttentionFixture(t, now).src, attention.KindBirdRejections).collect(context.Background()); err != nil || len(items) != 0 {
		t.Errorf("no log = %+v, %v; want no item", items, err)
	}
}

// TestBirdRejectionCollectorUnreadableLog: an unreadable log raises the check item beside the kept bird item.
func TestBirdRejectionCollectorUnreadableLog(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	if err := os.MkdirAll(land.TownReviewsFile(f.d.config.TownRoot).Path, 0o700); err != nil {
		t.Fatal(err)
	}
	f.src.prev = attention.State{Items: []attention.Item{{Key: "bird-rejections:owl", Kind: attention.KindBirdRejections}}}
	items, err := collectorFor(t, f.src, attention.KindBirdRejections).collect(context.Background())
	if err != nil || len(items) != 2 || items[0].Key != "bird-rejections:owl" || items[1].Key != "bird-rejections-check" || items[1].Severity != attention.SeverityLow {
		t.Fatalf("collect = %+v, %v; want the kept owl item, then one low bird-rejections-check item", items, err)
	}
}

func TestBirdRejectionCollectorNilDaemonRaisesNothing(t *testing.T) {
	t.Parallel()
	s := &attentionSources{prev: attention.State{Items: []attention.Item{{Key: "bird-rejections:owl", Kind: attention.KindBirdRejections}}}}
	if items, err := collectorFor(t, s, attention.KindBirdRejections).collect(context.Background()); err != nil || len(items) != 0 {
		t.Errorf("nil daemon = %+v, %v; want no item", items, err)
	}
}
