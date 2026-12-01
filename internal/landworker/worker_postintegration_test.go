package landworker

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// workerPostIntegrationTestRunner is a status-mode runner over its own store,
// whose status read reports no CI verdict, so its entries stay pending.
func workerPostIntegrationTestRunner() (*PostLandRunner, *MemoryMainState, *fakeStatusReads) {
	reads, store := &fakeStatusReads{}, &MemoryMainState{}
	return &PostLandRunner{Rig: "gastown", StatusContext: func() string { return statusContext }, Status: reads.read, State: store}, store, reads
}

func workerPostIntegrationTestPending(t *testing.T, name string, store *MemoryMainState, commit string) {
	t.Helper()
	if got := pendingOf(t, store); len(got) != 1 || got[0].Land.Commit != commit {
		t.Fatalf("%s pending verdicts %+v; want one at %s", name, got, commit)
	}
}

func TestWorkerPostIntegrationLandingRecordsAndPollsBoth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	plRunner, plStore, plReads := workerPostIntegrationTestRunner()
	igRunner, igStore, igReads := workerPostIntegrationTestRunner()
	h.w.PostLand, h.w.PostLandIntegration = plRunner, igRunner
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{LandedCommit: "landed1"}, nil }
	h.w.Pass(context.Background())
	workerPostIntegrationTestPending(t, "post-land", plStore, "landed1")
	workerPostIntegrationTestPending(t, "integration", igStore, "landed1")
	if plReads.count() == 0 || igReads.count() == 0 {
		t.Fatalf("status reads post-land %d, integration %d; want both polled", plReads.count(), igReads.count())
	}
}

func TestWorkerPostIntegrationDirectPushRecordsBoth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	plRunner, plStore, _ := workerPostIntegrationTestRunner()
	igRunner, igStore, _ := workerPostIntegrationTestRunner()
	h.w.PostLand, h.w.PostLandIntegration = plRunner, igRunner
	h.w.WatchTarget = "main"
	h.remote.tips["main"] = "tip0"
	h.w.Pass(context.Background())
	h.remote.tips["main"] = "direct1"
	h.w.Pass(context.Background())
	workerPostIntegrationTestPending(t, "post-land", plStore, "direct1")
	workerPostIntegrationTestPending(t, "integration", igStore, "direct1")
}

func TestWorkerPostIntegrationLandingWithNilPostLand(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	igRunner, igStore, igReads := workerPostIntegrationTestRunner()
	h.w.PostLandIntegration = igRunner
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{LandedCommit: "landed1"}, nil }
	h.w.Pass(context.Background())
	workerPostIntegrationTestPending(t, "integration", igStore, "landed1")
	if igReads.count() == 0 {
		t.Fatalf("integration status reads 0 with PostLand nil; want it polled")
	}
}

func TestWorkerPostIntegrationDirectPushWithNilPostLand(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	igRunner, igStore, igReads := workerPostIntegrationTestRunner()
	h.w.PostLandIntegration = igRunner
	h.w.WatchTarget = "main"
	h.remote.tips["main"] = "tip0"
	h.w.Pass(context.Background())
	h.remote.tips["main"] = "direct1"
	h.w.Pass(context.Background())
	workerPostIntegrationTestPending(t, "integration", igStore, "direct1")
	if igReads.count() == 0 {
		t.Fatalf("integration status reads 0 with PostLand nil; want it polled")
	}
}

func TestWorkerPostIntegrationNilFieldChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand = trig
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) { return land.Result{LandedCommit: "landed1"}, nil }
	h.w.Pass(context.Background())
	if len(trig.got) != 1 || trig.got[0].Commit != "landed1" {
		t.Fatalf("triggers %+v; want the landing's one verdict on PostLand", trig.got)
	}
}
