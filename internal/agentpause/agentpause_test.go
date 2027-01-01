package agentpause

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

func TestPauseIsPausedRoundTrip(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	role, name := "polecat", "flint"

	if got, st, err := IsPaused(town, "gastown", role, name); err != nil || got || st != nil {
		t.Fatalf("pre-pause: got (%v, %v, %v), want (false, nil, nil)", got, st, err)
	}

	before := time.Now().UTC().Truncate(time.Second)
	if err := Pause(town, "gastown", role, name, "misbehaving", "supervisor", "working"); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	after := time.Now().UTC()

	got, st, err := IsPaused(town, "gastown", role, name)
	if err != nil {
		t.Fatalf("IsPaused: %v", err)
	}
	if !got {
		t.Fatal("want paused=true after Pause")
	}
	if st.Reason != "misbehaving" {
		t.Errorf("reason = %q, want %q", st.Reason, "misbehaving")
	}
	if st.PausedBy != "supervisor" {
		t.Errorf("pausedBy = %q, want %q", st.PausedBy, "supervisor")
	}
	if st.PriorAgentState != "working" {
		t.Errorf("priorAgentState = %q, want %q", st.PriorAgentState, "working")
	}
	if st.PausedAt.Before(before) || st.PausedAt.After(after) {
		t.Errorf("pausedAt = %v, want the time of the Pause call (%v..%v)", st.PausedAt, before, after)
	}
	if st.Address != "gastown/flint" {
		t.Errorf("address = %q, want %q", st.Address, "gastown/flint")
	}
}

// TestParkedStale pins the release window both the pool's seat count and the
// daemon's release line read: strictly more than ParkedSeatRelease,
// and only for a pause with a park time.
func TestParkedStale(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		st   *State
		want bool
	}{
		{"nil state", nil, false},
		{"parked 31 minutes", &State{Paused: true, PausedAt: now.Add(-31 * time.Minute)}, true},
		{"parked exactly the window", &State{Paused: true, PausedAt: now.Add(-ParkedSeatRelease)}, false},
		{"parked 29 minutes", &State{Paused: true, PausedAt: now.Add(-29 * time.Minute)}, false},
		{"no park time", &State{Paused: true}, false},
		{"not paused", &State{Paused: false, PausedAt: now.Add(-time.Hour)}, false},
	}
	for _, c := range cases {
		if got := ParkedStale(c.st, now); got != c.want {
			t.Errorf("%s: ParkedStale = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestParkedStaleSparesSupervisorFreeze pins the freeze exemption through
// IsPaused, the read the daemon and the pool both use: a supervisor freeze
// 31 minutes old keeps its seat, while an operator park of the same age is
// released.
func TestParkedStaleSparesSupervisorFreeze(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	at := time.Now().UTC().Add(-31 * time.Minute)
	freeze := intent.Seat{Rig: "gastown", Role: "polecat", Name: "flint"}
	if _, err := intent.Update(town, freeze, func(r *intent.Record) error {
		r.Frozen = true
		r.Reason = "restart budget exhausted"
		r.PausedBy = "supervisor"
		r.PausedAt = at
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	park := intent.Seat{Rig: "gastown", Role: "polecat", Name: "jade"}
	if _, err := intent.Update(town, park, func(r *intent.Record) error {
		r.Desired = intent.DesiredPark
		r.Reason = "operator"
		r.PausedBy = "human"
		r.PausedAt = at
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	paused, st, err := IsPaused(town, "gastown", "polecat", "flint")
	if err != nil || !paused {
		t.Fatalf("frozen seat: paused=%v err=%v; want paused", paused, err)
	}
	if ParkedStale(st, now) {
		t.Errorf("frozen seat released as stale after 31 minutes; a supervisor freeze must keep its seat")
	}
	paused, st, err = IsPaused(town, "gastown", "polecat", "jade")
	if err != nil || !paused {
		t.Fatalf("parked seat: paused=%v err=%v; want paused", paused, err)
	}
	if !ParkedStale(st, now) {
		t.Errorf("operator park 31 minutes old not released as stale")
	}
}

func TestResumeClearsMarker(t *testing.T) {
	t.Parallel()
	town := t.TempDir()

	if err := Pause(town, "gastown", "polecat", "jade", "test", "human", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := Resume(town, "gastown", "polecat", "jade"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got, _, err := IsPaused(town, "gastown", "polecat", "jade"); err != nil || got {
		t.Fatalf("post-resume: got (%v, %v), want (false, nil)", got, err)
	}
	// Resume on a non-paused agent is a no-op, not an error.
	if err := Resume(town, "gastown", "polecat", "jade"); err != nil {
		t.Fatalf("Resume on non-paused: %v", err)
	}
}

// TestRetireEndsTheHoldAndStopsTheSeat: Retire is the release a seat's own
// stop makes — the pause comes off and the record goes to stop in the one
// write, so a sessionless seat is never left reading as a running one.
func TestRetireEndsTheHoldAndStopsTheSeat(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "flint"}
	if err := Pause(town, "gastown", "polecat", "flint", "overrun (20 minute rule)", "overrun_guard", ""); err != nil {
		t.Fatal(err)
	}
	slungAt := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		r.IncarnationID = "inc-7"
		r.WorkBead = "gt-abc"
		r.Progress = &intent.Progress{SampledAt: time.Now().UTC(), DeadSamples: 2}
		r.SlungBead, r.SlungAt = "gt-abc", slungAt
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	before := time.Now().UTC()
	if err := Retire(town, "gastown", "polecat", "flint", "overrun_guard"); err != nil {
		t.Fatalf("Retire: %v", err)
	}

	if paused, _, err := IsPaused(town, "gastown", "polecat", "flint"); err != nil || paused {
		t.Errorf("after Retire: paused=%v err=%v, want the pause gate free", paused, err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Desired != intent.DesiredStop || rec.Progress != nil || rec.WorkBead != "" {
		t.Errorf("record after Retire = %+v, want desired=stop with no work and no stall evidence", rec)
	}
	if rec.Paused || rec.IncarnationID != "inc-7" || rec.Actor != "overrun_guard" {
		t.Errorf("record after Retire = %+v, want the incarnation kept and the actor recorded", rec)
	}
	if rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(slungAt) || rec.TurnEndedAt.IsZero() || rec.TurnEndedAt.Before(before) {
		t.Errorf("sling after Retire = %+v, want bead and time kept and turn ended at or after %v", rec, before)
	}

	// An agent with no record is a no-op, as in Resume: the release must not
	// manufacture a record for a seat that never had one.
	if err := Retire(town, "gastown", "polecat", "jasper", "overrun_guard"); err != nil {
		t.Errorf("Retire of an agent with no record: %v", err)
	}
	if _, err := os.Stat(FilePath(town, "gastown", "polecat", "jasper")); err == nil {
		t.Error("Retire wrote a record for an agent that had none")
	}
}

func TestFilePathSingleton(t *testing.T) {
	t.Parallel()
	if got := FilePath("/t", "gastown", "witness", ""); got != filepath.Join("/t", ".runtime", "agents", "gastown", "witness.json") {
		t.Errorf("FilePath singleton = %q", got)
	}
	if got := FilePath("/t", "gastown", "polecat", "flint"); got != filepath.Join("/t", ".runtime", "agents", "gastown", "polecat.flint.json") {
		t.Errorf("FilePath named = %q", got)
	}
}

// TestPauseGateIsFileLayerOnly pins the simplified design: the
// marker file is the ONLY source of truth. PauseGate has no bead to consult,
// no reader argument, nothing to disagree with.
func TestPauseGateIsFileLayerOnly(t *testing.T) {
	t.Parallel()
	town := t.TempDir()

	// No marker → not paused.
	got, st, err := PauseGate(town, "gastown", "polecat", "flint")
	if err != nil || got || st != nil {
		t.Fatalf("no marker: got (%v, %v, %v)", got, st, err)
	}

	if err := Pause(town, "gastown", "polecat", "flint", "frozen", "human", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	got, st, err = PauseGate(town, "gastown", "polecat", "flint")
	if err != nil || !got {
		t.Fatalf("file-layer pause: got (%v, %v, %v), want (true, state, nil)", got, st, err)
	}
	if st.Reason != "frozen" {
		t.Errorf("reason = %q, want %q", st.Reason, "frozen")
	}
}

// TestPauseGateFailsClosedOnBrokenMarker covers the file layer: a marker that
// exists but cannot be parsed is an intentional-freeze signal as far as the
// gate is concerned, error or not.
func TestPauseGateFailsClosedOnBrokenMarker(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := FilePath(town, "gastown", "polecat", "flint")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"paused": tr`), 0o644); err != nil {
		t.Fatal(err)
	}

	paused, st, err := PauseGate(town, "gastown", "polecat", "flint")
	if err == nil {
		t.Error("PauseGate hid the malformed-marker error")
	}
	if !paused {
		t.Fatal("malformed marker read as NOT paused — the gate fails open")
	}
	if st == nil || st.Reason == "" || st.Address != "gastown/flint" {
		t.Errorf("state = %+v, want a reason naming the problem and the derived address", st)
	}
}

// TestAddressForMatchesMarkerPath pins the invariant that lets `gt agent
// pause`/`resume` and the gt status banner name one agent one way: the
// address built from the marker coordinates is exactly the address derived
// from the marker path, so pause output and the status banner agree.
func TestAddressForMatchesMarkerPath(t *testing.T) {
	t.Parallel()
	town := "/town"
	cases := []struct {
		rig, role, name, want string
	}{
		{"gastown", "polecat", "flint", "gastown/flint"},
		{"gastown", "witness", "", "gastown/witness"},
		{"gastown", "refinery", "", "gastown/refinery"},
		{"gastown", "crew", "opal", "gastown/crew/opal"},
		{"beads", "polecat", "jade", "beads/jade"},
		{"", "deacon", "", "deacon"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			got := AddressFor(tc.rig, tc.role, tc.name)
			if got != tc.want {
				t.Errorf("AddressFor(%q, %q, %q) = %q, want %q", tc.rig, tc.role, tc.name, got, tc.want)
			}
			path := FilePath(town, tc.rig, tc.role, tc.name)
			if fromPath := AddressFromMarkerPath(path); fromPath != got {
				t.Errorf("AddressFromMarkerPath(%s) = %q, but AddressFor said %q — the two must agree", path, fromPath, got)
			}
		})
	}
}

// TestPauseWriteIsAtomic hammers Pause while readers read the marker, and
// fails if any read observes a partial file. An in-place rewrite truncates
// first, so a reader (or a crash) can see an empty or half-written marker —
// which reads as paused and strands the agent with a bogus reason.
func TestPauseWriteIsAtomic(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := FilePath(town, "gastown", "polecat", "flint")
	if err := Pause(town, "gastown", "polecat", "flint", "first", "human", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}

	done := make(chan struct{})
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		partial []string
	)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				var st State
				if err := json.Unmarshal(data, &st); err != nil {
					mu.Lock()
					partial = append(partial, fmt.Sprintf("%d bytes: %v", len(data), err))
					mu.Unlock()
					return
				}
				if !st.Paused {
					mu.Lock()
					partial = append(partial, fmt.Sprintf("%d bytes: parsed but paused=false", len(data)))
					mu.Unlock()
					return
				}
			}
		}()
	}
	// Enough writes to interleave with the readers, few enough that the
	// per-write fsync does not dominate the suite (this test is ~1.5s).
	for i := 0; i < 50; i++ {
		if err := Pause(town, "gastown", "polecat", "flint", fmt.Sprintf("reason %d", i), "human", ""); err != nil {
			t.Fatalf("Pause: %v", err)
		}
	}
	close(done)
	wg.Wait()

	if len(partial) > 0 {
		t.Errorf("readers observed %d partial marker writes (first: %s) — write is not atomic", len(partial), partial[0])
	}
}

// TestPauseLeavesNoTempFiles guards the temp-file half of the atomic write.
func TestPauseLeavesNoTempFiles(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := Pause(town, "gastown", "polecat", "flint", "x", "human", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(FilePath(town, "gastown", "polecat", "flint")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "polecat.flint.json" {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("marker dir = %v, want exactly [polecat.flint.json]", names)
	}
}

// TestPauseRepairsBrokenMarker: `gt agent pause` on an agent whose marker is
// unreadable must rewrite it (with the operator's reason), not report
// "already paused". IsPaused fails closed, so the CLI relies on the error to
// tell the two apart.
func TestPauseRepairsBrokenMarker(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := FilePath(town, "gastown", "polecat", "flint")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("paused\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := IsPaused(town, "gastown", "polecat", "flint"); err == nil {
		t.Error("IsPaused returned no error for an unparseable marker; the CLI cannot detect the repair case")
	}

	if err := Pause(town, "gastown", "polecat", "flint", "the real reason", "supervisor", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	paused, st, err := IsPaused(town, "gastown", "polecat", "flint")
	if err != nil || !paused || st.Reason != "the real reason" {
		t.Fatalf("after repair: (%v, %+v, %v), want the operator's reason", paused, st, err)
	}
}

// TestBrokenMarkerSurfacesEverywhere: a marker that cannot be read must not
// vanish from the surfaces that tell the operator what is going on, or a
// parked agent shows up as untouched in gt status while the gate refuses to
// restart it.
func TestBrokenMarkerSurfacesEverywhere(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := FilePath(town, "gastown", "polecat", "flint")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"paused": tr`), 0o644); err != nil {
		t.Fatal(err)
	}

	if st := PausedByState(town, "gastown", "polecat", "flint"); st == nil {
		t.Error("PausedByState hid a broken marker from gt status")
	} else if !strings.Contains(st.Reason, "malformed") || st.Address != "gastown/flint" {
		t.Errorf("PausedByState = %+v, want a reason naming the problem and the agent address", st)
	}

	found := false
	for _, st := range ListPaused(town) {
		if st.Address == "gastown/flint" {
			found = true
		}
	}
	if !found {
		t.Error("ListPaused skipped a broken marker — the PAUSED banner would omit the agent")
	}
}

// TestUnpausedMarkerValueIsHonored: a marker that parses and says
// paused=false is an explicit "not paused", not a broken read. Fail-closed
// applies to unreadable state, not to readable state we dislike.
func TestUnpausedMarkerValueIsHonored(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := FilePath(town, "gastown", "polecat", "flint")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"paused":false}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	paused, _, err := IsPaused(town, "gastown", "polecat", "flint")
	if err != nil || paused {
		t.Fatalf("IsPaused = (%v, %v), want (false, nil)", paused, err)
	}
	if st := PausedByState(town, "gastown", "polecat", "flint"); st != nil {
		t.Errorf("PausedByState = %+v, want nil", st)
	}
}

// TestAddressFromMarkerPath covers the address derivation gt status uses to
// name a paused agent in the PAUSED banner. A banner that says
// "PAUSED" without naming which agent is not actionable.
func TestAddressFromMarkerPath(t *testing.T) {
	t.Parallel()
	town := "/town"
	cases := []struct {
		name string
		path string
		want string
	}{
		{"polecat", FilePath(town, "gastown", "polecat", "flint"), "gastown/flint"},
		{"witness", FilePath(town, "gastown", "witness", ""), "gastown/witness"},
		{"refinery", FilePath(town, "gastown", "refinery", ""), "gastown/refinery"},
		{"crew", FilePath(town, "gastown", "crew", "opal"), "gastown/crew/opal"},
		{"second rig", FilePath(town, "beads", "polecat", "jade"), "beads/jade"},
		{"town-level singleton", filepath.Join(town, ".runtime", "agents", "deacon.json"), "deacon"},
		{"not a marker path", "/tmp/random.json", ""},
		{"no json suffix", filepath.Join(town, ".runtime", "agents", "gastown", "polecat.flint"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AddressFromMarkerPath(tc.path); got != tc.want {
				t.Errorf("AddressFromMarkerPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestReason(t *testing.T) {
	t.Parallel()
	if got := Reason(nil); got != "(no reason given)" {
		t.Errorf("Reason(nil) = %q", got)
	}
	if got := Reason(&State{}); got != "(no reason given)" {
		t.Errorf("Reason(empty) = %q", got)
	}
	if got := Reason(&State{Reason: "  "}); got != "(no reason given)" {
		t.Errorf("Reason(whitespace) = %q", got)
	}
	if got := Reason(&State{Reason: "looping"}); got != "looping" {
		t.Errorf("Reason = %q", got)
	}
}

func TestListPaused(t *testing.T) {
	t.Parallel()
	town := t.TempDir()

	if got := ListPaused(town); len(got) != 0 {
		t.Fatalf("empty town: got %d paused, want 0", len(got))
	}

	if err := Pause(town, "gastown", "polecat", "flint", "looping", "supervisor", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := Pause(town, "gastown", "witness", "", "parked", "human", ""); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	// A non-paused marker is ignored by ListPaused.
	path := FilePath(town, "gastown", "polecat", "jade")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"paused":false}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := ListPaused(town)
	if len(got) != 2 {
		t.Fatalf("ListPaused = %d entries, want 2", len(got))
	}
	// Each entry must name its agent so gt status can print which agent
	// is paused, not just that something is.
	byAddress := map[string]string{}
	for _, st := range got {
		byAddress[st.Address] = st.Reason
	}
	want := map[string]string{"gastown/flint": "looping", "gastown/witness": "parked"}
	for addr, reason := range want {
		if byAddress[addr] != reason {
			t.Errorf("ListPaused[%q] reason = %q, want %q (got: %v)",
				addr, byAddress[addr], reason, byAddress)
		}
	}
}

// TestPauseAndResumeKeepTheSeatIntent: the pause marker is the seat's intent
// record. Pausing and resuming change the hold only; the restart
// budget and incarnation the supervisor keeps in the same file survive both.
func TestPauseAndResumeKeepTheSeatIntent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "flint"}
	stamp := time.Now().UTC().Truncate(time.Second)
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		r.IncarnationID = "inc-7"
		r.Restarts = []time.Time{stamp}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := Pause(town, "gastown", "polecat", "flint", "inspect", "human", "working"); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil || !rec.Held() || rec.IncarnationID != "inc-7" || len(rec.Restarts) != 1 {
		t.Fatalf("after Pause: %+v %v; want held with incarnation and budget kept", rec, err)
	}

	if err := Resume(town, "gastown", "polecat", "flint"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	rec, err = intent.Read(town, seat)
	if err != nil || rec.Held() || rec.IncarnationID != "inc-7" || len(rec.Restarts) != 1 {
		t.Fatalf("after Resume: %+v %v; want free with incarnation and budget kept", rec, err)
	}
}

// TestResumeClearsASupervisorFreeze: a seat the supervisor froze on an
// exhausted restart budget reads as paused, and `gt agent resume` frees it.
func TestResumeClearsASupervisorFreeze(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "flint"}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error {
		r.Frozen = true
		r.Restarts = []time.Time{time.Now(), time.Now(), time.Now()}
		r.Reason = "restart budget exhausted"
		r.PausedBy = "supervisor"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if paused, st, err := IsPaused(town, "gastown", "polecat", "flint"); err != nil || !paused || st.PausedBy != "supervisor" {
		t.Fatalf("frozen seat: paused=%v st=%+v err=%v; want paused by supervisor", paused, st, err)
	}
	if err := Resume(town, "gastown", "polecat", "flint"); err != nil {
		t.Fatal(err)
	}
	if paused, _, err := IsPaused(town, "gastown", "polecat", "flint"); err != nil || paused {
		t.Fatalf("after resume: paused=%v err=%v", paused, err)
	}
	// Resuming a frozen seat also empties its budget; otherwise the next
	// restart would freeze it again at once.
	if rec, _ := intent.Read(town, seat); len(rec.Restarts) != 0 {
		t.Fatalf("restarts after resuming a frozen seat = %d, want 0", len(rec.Restarts))
	}
}
