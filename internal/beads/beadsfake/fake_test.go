package beadsfake

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestFakeClientContract(t *testing.T) {
	t.Parallel()
	RunClientContract(t, func(t *testing.T) Roles { return OneRole(New()) })
	RunShowTextContract(t, func(t *testing.T) beads.Client { return New() })
	RunDepListUpContract(t, func(t *testing.T) beads.Client { return New() })
	RunCreatorOptionContract(t, func(t *testing.T) beads.Client { return New() })
	RunNotesFilterContract(t, func(t *testing.T) beads.Client { return New() })
}

// TestApplyMetadataRefusesWhatItCannotRead: a blob that is not a JSON object,
// and a set pair with no =, are refused; unsetting the last key leaves no
// metadata.
func TestApplyMetadataRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw json.RawMessage
		set []string
	}{
		"a blob that is not an object": {raw: json.RawMessage(`[1]`), set: []string{"k=v"}},
		"a set pair with no =":         {set: []string{"bare"}},
	} {
		if _, err := applyMetadata(tc.raw, tc.set, nil); err == nil {
			t.Errorf("applyMetadata with %s = nil error, want a refusal", name)
		}
	}
	if got, err := applyMetadata(json.RawMessage(`{"k":"v"}`), nil, []string{"k"}); err != nil || got != nil {
		t.Errorf("unsetting the last key = %s, %v; want no metadata", got, err)
	}
}

// TestFakeUpdateKeepsANumberMetadataValue: a number another writer stored, as
// the spec dispatcher's contention state holds, reads back unchanged through an
// update that sets and unsets other keys.
func TestFakeUpdateKeepsANumberMetadataValue(t *testing.T) {
	t.Parallel()
	f := New()
	f.Seed(beads.Issue{ID: "gt-n", Title: "n", Metadata: json.RawMessage(`{"attempts":3,"gone":"x","k":"v"}`)})
	if err := f.Update("gt-n", beads.UpdateOptions{SetMetadata: []string{"k=w"}, UnsetMetadata: []string{"gone"}}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	is, err := f.Show("gt-n")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if want := `{"attempts":3,"k":"w"}`; string(is.Metadata) != want {
		t.Errorf("metadata = %s, want %s: the number reads back unchanged, the set key is written, the unset key is gone", is.Metadata, want)
	}
}

// TestFakeUpdateReplacesTheNotes: Notes replaces the notes whole and an empty
// pointer clears them.
func TestFakeUpdateReplacesTheNotes(t *testing.T) {
	t.Parallel()
	f := New()
	f.Seed(beads.Issue{ID: "gt-nt", Title: "n", Notes: "old notes"})
	replaced := "new notes"
	if err := f.Update("gt-nt", beads.UpdateOptions{Notes: &replaced}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	is, err := f.Show("gt-nt")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if is.Notes != replaced {
		t.Errorf("notes = %q, want %q: Notes replaces the whole field", is.Notes, replaced)
	}
	empty := ""
	if err := f.Update("gt-nt", beads.UpdateOptions{Notes: &empty}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	is, err = f.Show("gt-nt")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if is.Notes != "" {
		t.Errorf("notes = %q after clearing, want empty", is.Notes)
	}
}

// TestUpdateIfStatusFakeGuard: a guarded status write lands while the issue
// still has the status the caller read; a stale guard wraps ErrGuardNotHeld
// and leaves title and status unchanged.
func TestUpdateIfStatusFakeGuard(t *testing.T) {
	t.Parallel()
	f := New()
	f.Seed(beads.Issue{ID: "gt-s", Title: "before", Status: "open"})
	hooked := "hooked"
	if err := f.Update("gt-s", beads.UpdateOptions{Status: &hooked, IfStatus: "open"}); err != nil {
		t.Fatalf("guarded update with the status held = %v, want nil", err)
	}
	after, open := "after", "open"
	err := f.Update("gt-s", beads.UpdateOptions{Title: &after, Status: &open, IfStatus: "open"})
	got, showErr := f.Show("gt-s")
	if showErr != nil {
		t.Fatalf("Show: %v", showErr)
	}
	if !errors.Is(err, beads.ErrGuardNotHeld) || got.Title != "before" || got.Status != "hooked" {
		t.Errorf("stale IfStatus = %v, want ErrGuardNotHeld with the issue unchanged (title %q, status %q)", err, got.Title, got.Status)
	}
}

// TestFakeClientDepListUpExternal runs the external-target DepListUp case on
// its own: go test ./internal/beads/beadsfake -run DepListUpExternal.
func TestFakeClientDepListUpExternal(t *testing.T) {
	t.Parallel()
	RunDepListUpExternalContract(t, func(t *testing.T) beads.Client { return New() })
}

// TestFakeClientContractSharedDatabase runs the contract the way the
// integration tier does, every case on one database, so a case that
// leaks into another's assertions fails here in milliseconds.
func TestFakeClientContractSharedDatabase(t *testing.T) {
	t.Parallel()
	shared := New()
	RunClientContract(t, func(t *testing.T) Roles { return OneRole(shared) })
	RunShowTextContract(t, func(t *testing.T) beads.Client { return shared })
	RunDepListUpContract(t, func(t *testing.T) beads.Client { return shared })
	RunCreatorOptionContract(t, func(t *testing.T) beads.Client { return shared })
	RunNotesFilterContract(t, func(t *testing.T) beads.Client { return shared })
}

// TestRevisionGuardCaseReadsTheShownRevision: the revision guard case takes its
// revision from a read, so a store whose Create reports no revision still runs
// the guarded write. The case must make at least one Update that carries
// IfRevision. The subtest runs in parallel, so the count is checked in a
// cleanup, which runs once the subtest has finished.
func TestRevisionGuardCaseReadsTheShownRevision(t *testing.T) {
	t.Parallel()
	c := &guardCounter{Fake: New()}
	t.Cleanup(func() {
		if c.guarded == 0 {
			t.Error("the revision guard case made no guarded Update: it skipped instead of reading the revision from Show")
		}
	})
	t.Run("case", func(t *testing.T) {
		t.Parallel()
		contractUpdateRevisionGuard(t, newRoleScope(t, OneRole(c)))
	})
}

// guardCounter is a store whose Create reports no revision, and which counts
// the Updates guarded on one.
type guardCounter struct {
	*Fake
	guarded int
}

func (g *guardCounter) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	is, err := g.Fake.Create(opts)
	if is != nil {
		is.Revision = nil
	}
	return is, err
}

func (g *guardCounter) Update(id string, opts beads.UpdateOptions) error {
	if opts.IfRevision != nil {
		g.guarded++
	}
	return g.Fake.Update(id, opts)
}

// TestReadyFiltered runs the ReadyFiltered contract case on its own, so the
// case is runnable alone: go test ./internal/beads/beadsfake -run ReadyFiltered.
func TestReadyFiltered(t *testing.T) {
	t.Parallel()
	contractReadyFiltered(t, newScope(t, New()))
}

// TestShowText runs the ShowText contract case on its own, so the case is
// runnable alone: go test ./internal/beads/beadsfake -run ShowText.
func TestShowText(t *testing.T) {
	t.Parallel()
	contractShowText(t, newScope(t, New()))
}

// TestFormulaContract runs the formula seam contract on the fake, so the case
// is runnable alone: go test ./internal/beads/beadsfake -run Formula.
func TestFormulaContract(t *testing.T) {
	t.Parallel()
	RunFormulaContract(t, func(t *testing.T) beads.FormulaVerbs {
		f := New()
		SeedSampleFormula(f)
		return f
	})
}

// TestFormulaListSeeded pins what the fake adds beyond the contract: a
// registered formula appears in both list forms and in both show forms.
func TestFormulaListSeeded(t *testing.T) {
	t.Parallel()
	f := New()
	f.SeedFormula("mol-widget", "workflow", "widgets, made")

	if out, err := f.FormulaList(); err != nil || !strings.Contains(string(out), `"mol-widget"`) {
		t.Errorf("FormulaList = %q, %v; want the seeded name", out, err)
	}
	if out, err := f.FormulaListText(); err != nil || !strings.Contains(string(out), "mol-widget") {
		t.Errorf("FormulaListText = %q, %v; want the seeded name", out, err)
	}
	if out, err := f.FormulaShow("mol-widget"); err != nil || !strings.Contains(string(out), "mol-widget") {
		t.Errorf("FormulaShow = %q, %v; want the seeded name", out, err)
	}
	if out, err := f.FormulaShowText("mol-widget"); err != nil || !strings.Contains(string(out), "mol-widget") {
		t.Errorf("FormulaShowText = %q, %v; want the seeded name", out, err)
	}
}

// TestGateCheck runs the GateCheck contract case on its own, so the case is
// runnable alone: go test ./internal/beads/beadsfake -run GateCheck.
func TestGateCheck(t *testing.T) {
	t.Parallel()
	contractGateCheck(t, newScope(t, New()))
}

func TestFakeActorContract(t *testing.T) {
	t.Parallel()
	RunActorContract(t, func(t *testing.T, actor string) beads.Client { return New(WithActor(actor)) })
}

func TestFakeAdminContract(t *testing.T) {
	t.Parallel()
	RunAdminContract(t, func(t *testing.T) AdminClient { return New() })
}

// bdReservedKV is the fake with bd's key rule: a write under the "kv." prefix
// is refused, as bd refuses it. The admin contract also runs against a real bd
// in the integration tier, so it must pass on this store too.
type bdReservedKV struct{ *Fake }

func (b bdReservedKV) KVSet(key, value string) error {
	if strings.HasPrefix(key, "kv.") {
		return errors.New("invalid key: key cannot start with 'kv.' (would create nested prefix)")
	}
	return b.Fake.KVSet(key, value)
}

// TestFakeAdminContractHoldsUnderBDsKeyRule runs the admin contract on a store
// that refuses bd's reserved "kv." namespace. A contract that writes such a key
// fails the bd run only in the container tier, so this case catches it in the
// unit tier.
func TestFakeAdminContractHoldsUnderBDsKeyRule(t *testing.T) {
	t.Parallel()
	RunAdminContract(t, func(t *testing.T) AdminClient { return bdReservedKV{New()} })
}

// TestFakeAdminVersionContract runs the version suite against the fake, so it
// is runnable alone: go test ./internal/beads/beadsfake -run Admin.
func TestFakeAdminVersionContract(t *testing.T) {
	t.Parallel()
	RunVersionContract(t, func(t *testing.T) AdminClient { return New() })
}

// TestVersionReadsReportScriptedFailures: both version reads honor FailWith, so
// a handshake test can script a store that did not answer.
func TestVersionReadsReportScriptedFailures(t *testing.T) {
	t.Parallel()
	f := New()
	boom := errors.New("boom")
	f.FailWith("version", boom)
	if _, err := f.Version(); !errors.Is(err, boom) {
		t.Errorf("Version with FailWith(version) = %v, want boom", err)
	}
	f.FailWith("schema level", boom)
	if _, err := f.SchemaLevel(); !errors.Is(err, boom) {
		t.Errorf("SchemaLevel with FailWith(schema level) = %v, want boom", err)
	}
}

// TestKVSetReportsAScriptedFailure: a write a test scripted to fail is the
// caller's error, and nothing is stored.
func TestKVSetReportsAScriptedFailure(t *testing.T) {
	t.Parallel()
	f := New()
	boom := errors.New("boom")
	f.FailWith("kv set gt.note", boom)
	if err := f.KVSet("gt.note", "v"); !errors.Is(err, boom) {
		t.Errorf("KVSet with FailWith(kv set) = %v, want boom", err)
	}
	if _, err := f.KVGet("gt.note"); !errors.Is(err, beads.ErrNotFound) {
		t.Errorf("KVGet after the failed write = %v, want beads.ErrNotFound", err)
	}
}

func TestSeedStoresTheGivenID(t *testing.T) {
	t.Parallel()
	f := New()
	f.Seed(beads.Issue{ID: "tr-rig-testrig", Title: "testrig", Labels: []string{"gt:rig"}})
	got, err := f.Show("tr-rig-testrig")
	if err != nil || got.Title != "testrig" || got.Status != "open" || len(got.Labels) != 1 {
		t.Fatalf("Show(seeded) = %+v, %v", got, err)
	}
}

// TestWispGCCandidatesCascadeAndHooks covers what the contract cannot build
// through Client: a hook_bead reference, and a child wisp younger than the
// threshold that bd's cascade still collects.
func TestWispGCCandidatesCascadeAndHooks(t *testing.T) {
	t.Parallel()
	f := New()
	old, _ := f.Create(beads.CreateOptions{Title: "old", Priority: -1, Ephemeral: true})
	hooked, _ := f.Create(beads.CreateOptions{Title: "hooked", Priority: -1, Ephemeral: true})
	f.Seed(beads.Issue{ID: "gt-agent", Title: "agent", HookBead: hooked.ID})
	young, _ := f.Create(beads.CreateOptions{Title: "young step", Parent: old.ID, Priority: -1, Ephemeral: true})
	// The clock moves one second a write: old is 2s idle, young 0s.
	all, err := f.WispGCCandidates(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, id := range all {
		has[id] = true
	}
	if !has[old.ID] || has[hooked.ID] {
		t.Errorf("candidates = %v, want %s and never the hooked %s", all, old.ID, hooked.ID)
	}
	if !has[young.ID] {
		t.Errorf("candidates = %v, want the dependent %s by cascade", all, young.ID)
	}
}

// ListOptions.LabelsAny keeps an issue carrying at least one of the labels,
// combines with Labels as an AND, and an empty entry names nothing.
func TestFakeListLabelsAny(t *testing.T) {
	t.Parallel()
	f := New()
	a, _ := f.Create(beads.CreateOptions{Title: "a", Priority: -1, Labels: []string{"gt:needs-human"}})
	b, _ := f.Create(beads.CreateOptions{Title: "b", Priority: -1, Labels: []string{"gt:needs-operator", "rig:x"}})
	c, _ := f.Create(beads.CreateOptions{Title: "c", Priority: -1, Labels: []string{"other"}})
	ids := func(opts beads.ListOptions) string {
		got, err := f.List(opts)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		var out []string
		for _, is := range got {
			out = append(out, is.Title)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	if got := ids(beads.ListOptions{LabelsAny: []string{"gt:needs-human", "gt:needs-operator"}, Priority: -1}); got != "a,b" {
		t.Errorf("any of two labels = %q, want a,b (c carries neither)", got)
	}
	if got := ids(beads.ListOptions{LabelsAny: []string{"gt:needs-human", "gt:needs-operator"}, Labels: []string{"rig:x"}, Priority: -1}); got != "b" {
		t.Errorf("any of two AND rig:x = %q, want b", got)
	}
	if got := ids(beads.ListOptions{LabelsAny: []string{""}, Priority: -1}); got != "a,b,c" {
		t.Errorf("an empty label named nothing = %q, want every issue", got)
	}
	_, _, _ = a, b, c
}

// The fake refuses LabelsAny with Ephemeral exactly as the real Beads.List
// does, so a caller that asks for the pair fails in a test, not in town.
func TestFakeListLabelsAnyRefusesEphemeral(t *testing.T) {
	t.Parallel()
	f := New()
	if _, err := f.List(beads.ListOptions{Ephemeral: true, LabelsAny: []string{"gt:needs-human"}, Priority: -1}); err == nil {
		t.Fatal("LabelsAny with Ephemeral: want an error, got none")
	}
	if _, err := f.List(beads.ListOptions{Ephemeral: true, Priority: -1}); err != nil {
		t.Fatalf("Ephemeral alone: %v", err)
	}
}
