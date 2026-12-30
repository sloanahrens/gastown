package trackerclient

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/client"
)

// Unit tier: pure mapping and a canned loopback server; milliseconds per case.
func TestMapErrMakesAMissingIssueErrNotFoundAndKeepsTheAPIError(t *testing.T) {
	t.Parallel()
	err := mapErr(api.NotFound("gt-x"))
	if !errors.Is(err, beads.ErrNotFound) || !errors.Is(err, api.ErrNotFound) {
		t.Errorf("mapErr(not found) = %v, want errors.Is both beads.ErrNotFound and api.ErrNotFound", err)
	}
	for name, e := range map[string]error{"guard": api.GuardFailed("held"), "conflict": api.Conflict("fence"), "invalid": api.Invalid("bad"), "unavailable": api.Unavailable("down")} {
		got := mapErr(e)
		if errors.Is(got, beads.ErrNotFound) {
			t.Errorf("%s refusal %v must not look like a missing issue", name, got)
		}
		if got != e {
			t.Errorf("%s: mapErr changed the error: %v", name, got)
		}
	}
	if mapErr(nil) != nil {
		t.Error("mapErr(nil) must be nil")
	}
}

func TestIssueConversionCarriesFieldsTimesAndDependencies(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 10, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	closed := created.Add(time.Hour)
	deferUntil := created.Add(2 * time.Hour)
	got := issue(api.Issue{
		ID: "gt-a", Title: "t", Status: "closed", Priority: 1, Type: "task", CreatedAt: created, UpdatedAt: created, ClosedAt: &closed,
		DeferUntil: &deferUntil, BlockedBy: []string{"gt-b", "gt-c"}, Payload: `{"n": 3, "a": 1}`,
		Dependencies: []api.IssueDep{
			{ID: "gt-b", Title: "b", Status: "open", DependencyType: "blocks"},
			{ID: "external:om:om-7", DependencyType: "tracks", CreatedBy: "town/crew/fixture"},
		},
		Dependents: []api.IssueDep{{ID: "gt-w", Title: "w", Status: "open", DependencyType: "tracks"}},
	})
	if got.CreatedAt != "2026-10-01T09:00:00Z" || got.ClosedAt != "2026-10-01T10:00:00Z" || got.DeferUntil != "2026-10-01T11:00:00Z" {
		t.Errorf("times = %q / %q / %q, want RFC3339 in UTC", got.CreatedAt, got.ClosedAt, got.DeferUntil)
	}
	if got.BlockedByCount != 2 || len(got.Dependencies) != 2 || got.Dependencies[0].DependencyType != "blocks" || got.Dependencies[0].Title != "b" {
		t.Errorf("BlockedByCount = %d, Dependencies = %+v", got.BlockedByCount, got.Dependencies)
	}
	external := got.Dependencies[1]
	if external.ID != "external:om:om-7" || external.DependencyType != "tracks" || external.CreatedBy != "town/crew/fixture" {
		t.Errorf("external dependency = %+v, want the id, the relation and the link's record", external)
	}
	if external.Title != "" || external.Status != "" || external.Type != "" || external.Priority != 0 {
		t.Errorf("external dependency = %+v, want the target's fields empty", external)
	}
	if len(got.Dependents) != 1 || got.Dependents[0].ID != "gt-w" || got.Dependents[0].DependencyType != "tracks" {
		t.Errorf("Dependents = %+v, want the issue that depends on this one, with its relation", got.Dependents)
	}
	if got.Payload != `{"a":1,"n":3}` {
		t.Errorf("Payload = %q, want it compact with sorted keys, as bd returns it", got.Payload)
	}
	if issue(api.Issue{ID: "gt-z"}).ClosedAt != "" {
		t.Error("an open issue must have an empty ClosedAt")
	}
	if issue(api.Issue{ID: "gt-z"}).DeferUntil != "" {
		t.Error("an issue with no deferral must have an empty DeferUntil")
	}
}

// TestIssueConversionCarriesTheOwnerTheTrackerSends: the owner the tracker
// sends is the bead's owner after the conversion, and an issue the tracker
// sends with no owner converts to an empty one.
func TestIssueConversionCarriesTheOwnerTheTrackerSends(t *testing.T) {
	t.Parallel()
	if got := issue(api.Issue{ID: "gt-a", Owner: "town/crew/owner-man"}).Owner; got != "town/crew/owner-man" {
		t.Errorf("Owner = %q, want the owner the tracker sent", got)
	}
	if got := issue(api.Issue{ID: "gt-z"}).Owner; got != "" {
		t.Errorf("Owner = %q for an issue with no owner, want empty", got)
	}
}

// TestIssueConversionCarriesTheRevisionTheTrackerSends: a shown issue carries the
// server's revision, and nil, not 0, when the server sends none.
func TestIssueConversionCarriesTheRevisionTheTrackerSends(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gt-rev","revision":7}`))
	})
	got, err := c.Show("gt-rev")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if got.Revision == nil || *got.Revision != 7 {
		t.Errorf("Revision = %v, want 7", got.Revision)
	}
	if issue(api.Issue{ID: "gt-none"}).Revision != nil {
		t.Error("an issue the server sent no revision for must have a nil Revision")
	}
}

// patchServer is a client whose requests all go to handler, in process.
func patchServer(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1, HTTP: &http.Client{Transport: roundTrip(handler)}})
	if err != nil {
		t.Fatal(err)
	}
	return New(tc, "gt")
}

func TestUpdateSendsSetAndUnsetMetadataAndTheGuard(t *testing.T) {
	t.Parallel()
	var got api.UpdateRequest
	var route string
	c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		route = r.Method + " " + r.URL.Path
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(204)
	})
	criteria, read := "- [x] one", api.AcceptanceDigest("- [ ] one")
	if err := c.Update("gt-m", beads.UpdateOptions{SetMetadata: []string{"retry=2", "note=a=b"}, UnsetMetadata: []string{"gone"}, Acceptance: &criteria, IfAcceptance: read}); err != nil {
		t.Fatal(err)
	}
	p := got.Patch
	if route != "PATCH /v1/issues/gt-m" || p.SetMetadata["retry"] != "2" || p.SetMetadata["note"] != "a=b" || len(p.SetMetadata) != 2 || len(p.UnsetMetadata) != 1 || p.UnsetMetadata[0] != "gone" {
		t.Errorf("%s set %v unset %v, want PATCH with retry=2 and note=a=b (split at the first =) and gone unset", route, p.SetMetadata, p.UnsetMetadata)
	}
	if got.Guard.IfAcceptance == nil || *got.Guard.IfAcceptance != read {
		t.Errorf("if_acceptance = %v, want the digest of the criteria read", got.Guard.IfAcceptance)
	}
}

// TestUpdateSendsNotesReplacement: Notes crosses the wire as the patch's notes,
// a pointer to "" included, so the tracker replaces or clears the notes.
func TestUpdateSendsNotesReplacement(t *testing.T) {
	t.Parallel()
	note, empty := "new notes", ""
	for _, tc := range []struct {
		name  string
		notes *string
		want  string
	}{
		{"replaces", &note, "new notes"},
		{"clears", &empty, ""},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got api.UpdateRequest
			c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &got)
				w.WriteHeader(204)
			})
			if err := c.Update("gt-n", beads.UpdateOptions{Notes: tc.notes}); err != nil {
				t.Fatal(err)
			}
			if got.Patch.Notes == nil || *got.Patch.Notes != tc.want {
				t.Errorf("notes = %v, want a pointer to %q", got.Patch.Notes, tc.want)
			}
		})
	}
}

func TestUpdateAStaleIfAcceptanceIsErrGuardNotHeld(t *testing.T) {
	t.Parallel()
	c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"kind":"guard_failed","message":"criteria changed"}`))
	})
	criteria := "- [x] one"
	err := c.Update("gt-m", beads.UpdateOptions{Acceptance: &criteria, IfAcceptance: api.AcceptanceDigest("- [ ] one")})
	if !errors.Is(err, beads.ErrGuardNotHeld) || !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a stale IfAcceptance = %v, want beads.ErrGuardNotHeld with the API guard error reachable", err)
	}
}

// TestUpdateIfStatusGuardsTheStatusWrite: the guard crosses the wire and a
// held guard lets the status write land; a stale guard is ErrGuardNotHeld with
// the issue unchanged; another failure stays itself.
func TestUpdateIfStatusGuardsTheStatusWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, current string
		fail          int
		body          string
		want          error
		held          bool
	}{
		{name: "guard held", current: "open"},
		{name: "stale guard", current: "hooked", want: beads.ErrGuardNotHeld, held: true},
		{name: "other failure", current: "open", fail: 503, body: `{"kind":"unavailable","message":"database does not answer"}`, want: api.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := tc.current
			var got api.UpdateRequest
			c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &got)
				if tc.fail != 0 {
					w.WriteHeader(tc.fail)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				if got.Guard.IfStatus == nil || *got.Guard.IfStatus != current {
					w.WriteHeader(409)
					_, _ = w.Write([]byte(`{"kind":"guard_failed","message":"status changed"}`))
					return
				}
				current = *got.Patch.Status
				w.WriteHeader(204)
			})
			hooked := "hooked"
			err := c.Update("gt-s", beads.UpdateOptions{Status: &hooked, IfStatus: "open"})
			if tc.want == nil {
				if err != nil || got.Guard.IfStatus == nil || *got.Guard.IfStatus != "open" || got.Patch.Status == nil || *got.Patch.Status != hooked || current != hooked {
					t.Errorf("held guard: err = %v, if_status = %v, patch status = %v, issue status = %q; want open guard and hooked write", err, got.Guard.IfStatus, got.Patch.Status, current)
				}
				return
			}
			if !errors.Is(err, tc.want) || errors.Is(err, beads.ErrGuardNotHeld) != tc.held || current != tc.current || (tc.held && !errors.Is(err, api.ErrGuardFailed)) {
				t.Errorf("%s: err = %v, issue status = %q; want %v (guards held %v)", tc.name, err, current, tc.want, tc.held)
			}
		})
	}
}

// TestUpdateIfAssigneeGuardsTheAssigneeWrite: the guard crosses the wire as a
// pointer, an empty one included; a held guard lets the claim land, and a stale
// one is ErrGuardNotHeld with the issue unchanged.
func TestUpdateIfAssigneeGuardsTheAssigneeWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, current, guard string
		held                 bool
	}{
		{name: "empty guard held", current: "", guard: "", held: true},
		{name: "empty guard stale", current: "alice", guard: ""},
		{name: "name guard held", current: "bob", guard: "bob", held: true},
		{name: "name guard stale", current: "bob", guard: "alice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := tc.current
			var got api.UpdateRequest
			c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &got)
				if got.Guard.IfAssignee == nil || *got.Guard.IfAssignee != current {
					w.WriteHeader(409)
					_, _ = w.Write([]byte(`{"kind":"guard_failed","message":"assignee changed"}`))
					return
				}
				current = *got.Patch.Assignee
				w.WriteHeader(204)
			})
			guard, claimant := tc.guard, "alice"
			err := c.Update("gt-a", beads.UpdateOptions{Assignee: &claimant, IfAssignee: &guard})
			if tc.held {
				if err != nil || got.Guard.IfAssignee == nil || *got.Guard.IfAssignee != tc.guard || got.Patch.Assignee == nil || current != "alice" {
					t.Errorf("held guard: err = %v, if_assignee = %v, issue assignee = %q; want the guard %q sent and alice claimed", err, got.Guard.IfAssignee, current, tc.guard)
				}
				return
			}
			if !errors.Is(err, beads.ErrGuardNotHeld) || !errors.Is(err, api.ErrGuardFailed) || current != tc.current {
				t.Errorf("stale guard: err = %v, issue assignee = %q; want beads.ErrGuardNotHeld with the API guard error reachable and assignee %q", err, current, tc.current)
			}
		})
	}
}

// TestUpdateSendsIfRevisionAsGivenAndOmitsNil: 0 and negative revisions cross the
// wire as given; a nil guard sends no if_revision, since a server that reports
// no revision refuses the field.
func TestUpdateSendsIfRevisionAsGivenAndOmitsNil(t *testing.T) {
	t.Parallel()
	zero, neg, title := int64(0), int64(-3), "t"
	for _, rev := range []*int64{&zero, &neg, nil} {
		var raw string
		c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			raw = string(b)
			w.WriteHeader(204)
		})
		if err := c.Update("gt-v", beads.UpdateOptions{Title: &title, IfRevision: rev}); err != nil {
			t.Fatal(err)
		}
		var got api.UpdateRequest
		_ = json.Unmarshal([]byte(raw), &got)
		switch {
		case rev == nil && strings.Contains(raw, "if_revision"):
			t.Errorf("no revision guard sent if_revision: %s", raw)
		case rev != nil && (got.Guard.IfRevision == nil || *got.Guard.IfRevision != *rev):
			t.Errorf("if_revision = %v, want %d", got.Guard.IfRevision, *rev)
		}
	}
}

// TestUpdateIfRevisionGuardRefusal: a stale revision guard is beads.ErrGuardNotHeld
// with the API guard error reachable; another failure stays itself.
func TestUpdateIfRevisionGuardRefusal(t *testing.T) {
	t.Parallel()
	rev, title := int64(4), "t"
	for _, tc := range []struct {
		name, body string
		fail       int
		want       error
		held       bool
	}{
		{name: "stale revision", fail: 409, body: `{"kind":"guard_failed","message":"revision changed"}`, want: beads.ErrGuardNotHeld, held: true},
		{name: "other failure", fail: 503, body: `{"kind":"unavailable","message":"database does not answer"}`, want: api.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.fail)
				_, _ = w.Write([]byte(tc.body))
			})
			err := c.Update("gt-v", beads.UpdateOptions{Title: &title, IfRevision: &rev})
			if !errors.Is(err, tc.want) || errors.Is(err, beads.ErrGuardNotHeld) != tc.held || (tc.held && !errors.Is(err, api.ErrGuardFailed)) {
				t.Errorf("err = %v; want %v, ErrGuardNotHeld %v, and the API guard error reachable when held", err, tc.want, tc.held)
			}
		})
	}
}

func TestUpdateRefusesABadPairOrAGuardWithNoCriteriaBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	c := patchServer(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1) })
	for name, opts := range map[string]beads.UpdateOptions{
		"a pair with no =":           {SetMetadata: []string{"retry=2", "bare"}},
		"a guard with no acceptance": {IfAcceptance: api.AcceptanceDigest("- [ ] one")},
	} {
		if err := c.Update("gt-m", opts); err == nil {
			t.Errorf("Update with %s = nil, want it refused", name)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests sent for refused updates, want none", n)
	}
}

func TestUpdateDropsAKeyNamedInBothSetAndUnsetFromTheSet(t *testing.T) {
	t.Parallel()
	var got api.UpdateRequest
	c := patchServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(204)
	})
	if err := c.Update("gt-m", beads.UpdateOptions{SetMetadata: []string{"both=1"}, UnsetMetadata: []string{"both"}}); err != nil {
		t.Fatal(err)
	}
	if _, set := got.Patch.SetMetadata["both"]; set || len(got.Patch.UnsetMetadata) != 1 {
		t.Errorf("set %v unset %v, want the key unset and not set, as the tracker refuses a key in both", got.Patch.SetMetadata, got.Patch.UnsetMetadata)
	}
}

func TestIssueConversionCarriesMetadataAsBdReturnsIt(t *testing.T) {
	t.Parallel()
	if got := issue(api.Issue{Metadata: json.RawMessage(`{"retry": "2", "a": "x"}`)}).Metadata; string(got) != `{"a":"x","retry":"2"}` {
		t.Errorf("Metadata = %s, want it compact with sorted keys, as bd returns it", got)
	}
}

func TestIssueConversionLeavesNoMetadataNil(t *testing.T) {
	t.Parallel()
	if got := issue(api.Issue{}).Metadata; got != nil {
		t.Errorf("Metadata = %q when the wire sends none, want nil", got)
	}
}

func TestCompactJSONLeavesNonJSONAlone(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "", "plain text": "plain text", `{"b": 2,"a":1}`: `{"a":1,"b":2}`, `[1, 2]`: `[1,2]`} {
		if got := compactJSON(in); got != want {
			t.Errorf("compactJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListFilterMapsStatusLabelsPriorityAndLeavesRigAlone(t *testing.T) {
	t.Parallel()
	f := listFilter(beads.ListOptions{Status: "open,closed", Label: "gt:a", Labels: []string{"b"}, Type: "bug", Priority: beads.PriorityP3, Rig: "testrig", Limit: 4, Ephemeral: true})
	if len(f.Statuses) != 2 || f.Statuses[0] != "open" || f.Statuses[1] != "closed" {
		t.Errorf("Statuses = %v, want open and closed", f.Statuses)
	}
	if len(f.Labels) != 2 || f.Labels[0] != "gt:a" || f.Labels[1] != "b" {
		t.Errorf("Labels = %v, want the single Label first (Type is ignored when Label is set)", f.Labels)
	}
	if f.Priority == nil || *f.Priority != 3 || f.Limit != 4 || !f.Ephemeral || f.Rig != "" {
		t.Errorf("filter = %+v, want priority 3, limit 4, ephemeral and no rig (ListOptions.Rig filters merge requests, not the database)", f)
	}
	if all := listFilter(beads.ListOptions{Status: "all"}); len(all.Statuses) != 1 || all.Statuses[0] != "all" {
		t.Errorf("Status all = %v, want [all]", all.Statuses)
	}
	if def := listFilter(beads.ListOptions{}); len(def.Statuses) != 0 || def.Priority != nil {
		t.Errorf("zero options = %+v, want no status and no priority filter", def)
	}
	if typed := listFilter(beads.ListOptions{Type: "bug"}); len(typed.Labels) != 1 || typed.Labels[0] != "gt:bug" {
		t.Errorf("deprecated Type = %v, want the gt:bug label", typed.Labels)
	}
}

// TestListRefusesAClientSideFilterWithALimit: a Limit would let the tracker cut
// the reply before the client-side filter ran, so List refuses the pair and
// sends no request.
func TestListRefusesAClientSideFilterWithALimit(t *testing.T) {
	t.Parallel()
	tc, err := client.New(client.Config{
		BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1,
		HTTP: &http.Client{Transport: roundTrip(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("List sent %s?%s for a filter it must refuse", r.URL.Path, r.URL.RawQuery)
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := New(tc, "gt")
	for name, opts := range map[string]beads.ListOptions{
		"NotesContains": {NotesContains: "MERGE REJECTION", Limit: 5},
		"UpdatedAfter":  {UpdatedAfter: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Limit: 5},
		"LabelsAny":     {LabelsAny: []string{"gt:needs-human", "gt:needs-operator"}, Limit: 5},
	} {
		if _, err := c.List(opts); !errors.Is(err, ErrListFilter) || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "Limit") {
			t.Errorf("List(%s) = %v, want an ErrListFilter naming the filter and Limit", name, err)
		}
	}
	if err := refusedWithLimit(beads.ListOptions{Status: "all", Limit: 5}); err != nil {
		t.Errorf("a Limit with no client-side filter was refused: %v", err)
	}
}

// TestListAppliesTheClientSideFilters: List asks the tracker without the
// client-side filter and keeps the matching reply issues in server order.
func TestListAppliesTheClientSideFilters(t *testing.T) {
	t.Parallel()
	c, asked := acrossServer(t,
		api.Issue{ID: "gt-a", Labels: []string{"gt:needs-human"}},
		api.Issue{ID: "gt-b", Labels: []string{"other"}},
		api.Issue{ID: "gt-c", Labels: []string{"gt:needs-overseer"}},
	)
	got, err := c.List(beads.ListOptions{LabelsAny: []string{"gt:needs-human", "gt:needs-overseer"}, Priority: -1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for _, is := range got {
		ids = append(ids, is.ID)
	}
	if strings.Join(ids, ",") != "gt-a,gt-c" {
		t.Errorf("List ids = %v, want gt-a then gt-c", ids)
	}
	calls := asked()
	if len(calls) != 1 {
		t.Fatalf("requests = %d, want 1", len(calls))
	}
	if len(calls[0].Labels) != 0 {
		t.Errorf("server filter labels = %v, want none", calls[0].Labels)
	}
}

// TestKeepsListed: the filters the tracker's list query cannot express keep or
// drop each listed issue by the fake store's and bd's rules.
func TestKeepsListed(t *testing.T) {
	t.Parallel()
	bound := time.Date(2026, 12, 20, 10, 0, 0, 900_000_000, time.UTC)
	for _, tc := range []struct {
		name string
		opts beads.ListOptions
		is   beads.Issue
		keep bool
	}{
		{"LabelsAny keeps an issue with a named label", beads.ListOptions{LabelsAny: []string{"a", "b"}}, beads.Issue{Labels: []string{"b"}}, true},
		{"LabelsAny drops an issue with another label", beads.ListOptions{LabelsAny: []string{"a", "b"}}, beads.Issue{Labels: []string{"c"}}, false},
		{"LabelsAny drops an issue with no labels", beads.ListOptions{LabelsAny: []string{"a", "b"}}, beads.Issue{}, false},
		{"LabelsAny of only an empty name keeps an issue with a label", beads.ListOptions{LabelsAny: []string{""}}, beads.Issue{Labels: []string{"c"}}, true},
		{"LabelsAny of only an empty name keeps an issue with no labels", beads.ListOptions{LabelsAny: []string{""}}, beads.Issue{}, true},
		{"LabelsAny skips an empty name and keeps the other name's issue", beads.ListOptions{LabelsAny: []string{"", "a"}}, beads.Issue{Labels: []string{"a"}}, true},
		{"LabelsAny skips an empty name and drops an issue with another label", beads.ListOptions{LabelsAny: []string{"", "a"}}, beads.Issue{Labels: []string{"c"}}, false},
		{"NotesContains keeps notes holding the text", beads.ListOptions{NotesContains: "merge rejection"}, beads.Issue{Notes: "MERGE REJECTION (build): red"}, true},
		{"NotesContains drops notes without the text", beads.ListOptions{NotesContains: "merge rejection"}, beads.Issue{Notes: "other"}, false},
		{"UpdatedAfter keeps an issue updated at the bound's second", beads.ListOptions{UpdatedAfter: bound}, beads.Issue{UpdatedAt: "2026-12-20T10:00:00Z"}, true},
		{"UpdatedAfter drops an issue updated before the bound's second", beads.ListOptions{UpdatedAfter: bound}, beads.Issue{UpdatedAt: "2026-12-20T09:59:59Z"}, false},
		{"UpdatedAfter drops an UpdatedAt that does not parse", beads.ListOptions{UpdatedAfter: bound}, beads.Issue{UpdatedAt: "garbage"}, false},
		{"UpdatedAfter drops an empty UpdatedAt", beads.ListOptions{UpdatedAfter: bound}, beads.Issue{UpdatedAt: ""}, false},
		{"no filter keeps an issue with empty fields", beads.ListOptions{}, beads.Issue{}, true},
		{"LabelsAny and NotesContains drop notes lacking the text", beads.ListOptions{LabelsAny: []string{"a"}, NotesContains: "x"}, beads.Issue{Labels: []string{"a"}, Notes: "y"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := keepsListed(tc.opts, &tc.is); got != tc.keep {
				t.Errorf("keepsListed(%s) = %v, want %v", tc.name, got, tc.keep)
			}
		})
	}
}

// roundTrip serves requests from handler in process: no listener, no network.
type roundTrip http.HandlerFunc

func (h roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	http.HandlerFunc(h).ServeHTTP(rec, r)
	return rec.Result(), nil
}

// closeServer answers POST /v1/issues:close from a table of id -> status.
func closeServer(t *testing.T, verdict map[string]int) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req api.CloseRequest
		_ = json.Unmarshal(b, &req)
		id := strings.Join(req.IDs, ",")
		mu.Lock()
		asked = append(asked, id+"/"+req.Reason)
		mu.Unlock()
		switch verdict[id] {
		case 404:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"kind":"not_found","message":"no such issue"}`))
		case 409:
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"kind":"conflict","message":"has open children"}`))
		case 503:
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"kind":"unavailable","message":"database does not answer"}`))
		default:
			w.WriteHeader(204)
		}
	})
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1, HTTP: &http.Client{Transport: roundTrip(handler)}})
	if err != nil {
		t.Fatal(err)
	}
	return New(tc, "gt"), func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

func TestCloseClosesOneAtATimeInOrderWithBdsDefaultReason(t *testing.T) {
	t.Parallel()
	c, asked := closeServer(t, nil)
	if err := c.Close("gt-a", "gt-b"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(asked(), " "); got != "gt-a/Closed gt-b/Closed" {
		t.Errorf("close calls = %q, want one per id in argument order, each with bd's default reason", got)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close() = %v, want nil", err)
	}
}

func TestCloseReportsPartialRefusalsMissingAndAllRefused(t *testing.T) {
	t.Parallel()
	c, _ := closeServer(t, map[string]int{"gt-refused": 409, "gt-missing": 404, "gt-down": 503})

	var pe *beads.PartialCloseError
	err := c.CloseWithReason("r", "gt-ok", "gt-refused", "gt-ok2")
	if !errors.As(err, &pe) || strings.Join(pe.Closed, ",") != "gt-ok,gt-ok2" || strings.Join(pe.NotClosed, ",") != "gt-refused" {
		t.Errorf("some refused = %v, want a PartialCloseError closing gt-ok and gt-ok2 and not gt-refused", err)
	}
	if err := c.Close("gt-refused"); err == nil || errors.As(err, &pe) || errors.Is(err, beads.ErrNotFound) {
		t.Errorf("every issue refused = %v, want the refusal itself, not a partial and not a not-found", err)
	}
	if err := c.Close("gt-ok", "gt-missing"); !errors.Is(err, beads.ErrNotFound) {
		t.Errorf("a missing id = %v, want beads.ErrNotFound", err)
	}
	if err := c.Close("gt-ok", "gt-down", "gt-ok2"); !errors.Is(err, api.ErrUnavailable) {
		t.Errorf("an unavailable service = %v, want api.ErrUnavailable straight away", err)
	}
}

// TestCloseAs checks the actor on each close request, that an empty actor
// names none, and that a refused id gives CloseWithReason's partial error.
func TestCloseAs(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls []map[string]any
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("close body is not JSON: %v", err)
		}
		mu.Lock()
		calls = append(calls, raw)
		mu.Unlock()
		if ids, _ := raw["ids"].([]any); len(ids) == 1 && ids[0] == "gt-refused" {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"kind":"conflict","message":"has open children"}`))
			return
		}
		w.WriteHeader(204)
	})
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1, HTTP: &http.Client{Transport: roundTrip(handler)}})
	if err != nil {
		t.Fatal(err)
	}
	c := New(tc, "gt")
	take := func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		out := calls
		calls = nil
		return out
	}
	if err := c.CloseAs("town/crew/overseer", "", "gt-a", "gt-b"); err != nil {
		t.Fatalf("CloseAs = %v, want nil", err)
	}
	if got := take(); len(got) != 2 {
		t.Fatalf("CloseAs sent %d requests, want one per id", len(got))
	} else {
		for i, raw := range got {
			if raw["actor"] != "town/crew/overseer" || raw["reason"] != defaultCloseReason {
				t.Errorf("request %d = %v, want actor town/crew/overseer and reason %q", i, raw, defaultCloseReason)
			}
		}
	}
	if err := c.CloseAs("", "done", "gt-a"); err != nil {
		t.Fatalf("CloseAs with empty actor = %v, want nil", err)
	}
	if got := take(); len(got) != 1 {
		t.Fatalf("CloseAs with empty actor sent %d requests, want 1", len(got))
	} else if _, ok := got[0]["actor"]; ok {
		t.Errorf("CloseAs with empty actor sent %v, want no actor", got[0])
	}
	err = c.CloseAs("town/crew/overseer", "done", "gt-a", "gt-refused")
	if err == nil {
		t.Fatal("CloseAs with one refused = nil, want a PartialCloseError")
	}
	var pe *beads.PartialCloseError
	if !errors.As(err, &pe) || strings.Join(pe.Closed, ",") != "gt-a" || strings.Join(pe.NotClosed, ",") != "gt-refused" {
		t.Errorf("CloseAs with one refused = %v, want PartialCloseError closing gt-a and not gt-refused", err)
	}
	want := c.CloseWithReason("done", "gt-a", "gt-refused")
	if want == nil || err.Error() != want.Error() {
		t.Errorf("CloseAs error %v differs from CloseWithReason's %v", err, want)
	}
}

func TestCreateRefusesAFlagLikeTitleBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	c, asked := closeServer(t, nil)
	if _, err := c.Create(beads.CreateOptions{Title: "--help"}); !errors.Is(err, beads.ErrFlagTitle) {
		t.Errorf("Create(--help) = %v, want beads.ErrFlagTitle", err)
	}
	if len(asked()) != 0 {
		t.Errorf("a flag-like title reached the service: %v", asked())
	}
}

func TestCreateRefusesAnActorOptionLoudlyInsteadOfIgnoringIt(t *testing.T) {
	t.Parallel()
	c, asked := closeServer(t, nil)
	if _, err := c.Create(beads.CreateOptions{Title: "t", Actor: "someone-else"}); !errors.Is(err, ErrActorOption) {
		t.Errorf("Create with Actor = %v, want ErrActorOption", err)
	}
	if len(asked()) != 0 {
		t.Errorf("a refused option still reached the service: %v", asked())
	}
}

// The version verbs have no tracker answer, so they refuse by name without
// asking: an empty report or a zero level would read as a real answer.
func TestVersionVerbsRefuseByNameWithoutARequest(t *testing.T) {
	t.Parallel()
	c, asked := closeServer(t, nil)
	if _, err := c.Version(); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "Version") {
		t.Errorf("Version = %v, want ErrUnsupported naming the verb", err)
	}
	if _, err := c.SchemaLevel(); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "SchemaLevel") {
		t.Errorf("SchemaLevel = %v, want ErrUnsupported naming the verb", err)
	}
	if len(asked()) != 0 {
		t.Errorf("a refused verb still reached the service: %v", asked())
	}
}

// serve returns a Client whose service answers every request with handler.
func serve(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1, HTTP: &http.Client{Transport: roundTrip(handler)}})
	if err != nil {
		t.Fatal(err)
	}
	return New(tc, "gt")
}

// Blocked follows the cursor to the last page and scopes every page to the
// client's rig.
func TestBlockedReadsEveryPageForTheClientsRig(t *testing.T) {
	t.Parallel()
	var asked []api.ReadyFilter
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var f api.ReadyFilter
		_ = json.NewDecoder(r.Body).Decode(&f)
		asked = append(asked, f)
		page := api.IssuePage{Issues: []api.Issue{{ID: "gt-a"}}, NextCursor: "page-2"}
		if f.Cursor == "page-2" {
			page = api.IssuePage{Issues: []api.Issue{{ID: "gt-b"}}}
		}
		_ = json.NewEncoder(w).Encode(page)
	})
	got, err := c.Blocked()
	if err != nil {
		t.Fatalf("Blocked: %v", err)
	}
	if len(got) != 2 || got[0].ID != "gt-a" || got[1].ID != "gt-b" {
		t.Errorf("Blocked returned %d issues, want gt-a from the first page and gt-b from the second", len(got))
	}
	if len(asked) != 2 || asked[0].Cursor != "" || asked[1].Cursor != "page-2" {
		t.Fatalf("requests = %+v, want the first page then the cursor it named", asked)
	}
	for _, f := range asked {
		if f.Rig != "gt" {
			t.Errorf("request rig = %q, want the client's rig gt", f.Rig)
		}
	}
}

// Blocked is all or nothing: an error on the second page is returned with no
// issues, not the first page's.
func TestBlockedReturnsNoIssuesWhenALaterPageFails(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var f api.ReadyFilter
		_ = json.NewDecoder(r.Body).Decode(&f)
		if f.Cursor == "" {
			_ = json.NewEncoder(w).Encode(api.IssuePage{Issues: []api.Issue{{ID: "gt-a"}}, NextCursor: "page-2"})
			return
		}
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"kind":"unavailable","message":"database does not answer"}`))
	})
	got, err := c.Blocked()
	if !errors.Is(err, api.ErrUnavailable) {
		t.Errorf("Blocked with the second page down = %v, want api.ErrUnavailable", err)
	}
	if got != nil {
		t.Errorf("Blocked returned %d issues with a page refused, want none", len(got))
	}
}

// Blocked refuses a client with no rig before any request: an unscoped read
// would answer for every rig.
func TestBlockedRefusesAClientWithNoRigBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1,
		HTTP: &http.Client{Transport: roundTrip(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("Blocked sent %s for a client with no rig", r.URL.Path)
		})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(tc, "").Blocked(); err == nil {
		t.Error("Blocked on a client with no rig = nil error, want a refusal")
	}
}

// ShowText renders the issue's id and title from one Show, as the shared
// contract requires of every store (gt-trackershow).
func TestShowTextRendersTheIssueLine(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gt-x","title":"showable","priority":1,"status":"open"}`))
	})
	text, err := c.ShowText("gt-x", []string{"gt-x"})
	if err != nil {
		t.Fatalf("ShowText: %v", err)
	}
	if !strings.Contains(text, "gt-x") || !strings.Contains(text, "showable") || !strings.Contains(text, "P1") {
		t.Errorf("ShowText = %q, want the id, title and priority", text)
	}
}

func TestEventsTailMapsOpsStatusAndPaging(t *testing.T) {
	t.Parallel()
	status := func(s string) json.RawMessage { return json.RawMessage(`{"status":"` + s + `"}`) }
	all := []api.Event{
		{Seq: 5, Op: "created", IssueID: "gt-a", Actor: "me", Payload: status("open")},
		{Seq: 6, Op: "closed", IssueID: "gt-a", Payload: status("closed")},
		{Seq: 7, Op: "reopened", IssueID: "gt-a", Payload: status("open")},
		{Seq: 8, Op: "label_added", IssueID: "gt-a", Payload: status("open")},
		{Seq: 9, Op: "deleted", IssueID: "gt-a"},
	}
	var asked []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode(api.EventsPage{Events: all, NextAfter: 9, FirstSeq: 5})
	})
	page, err := c.EventsTail(4, 0)
	if err != nil || page.More || page.NextSince != 9 {
		t.Fatalf("EventsTail(4, 0) = %+v, %v; want next 9 and no more", page, err)
	}
	var got []string
	for _, r := range page.Records {
		got = append(got, r.Op+":"+r.Status)
	}
	if want := "create:open close:closed update:open update:open delete:"; strings.Join(got, " ") != want {
		t.Errorf("records = %q, want %q (a reopen and a label are updates; a delete has no status)", strings.Join(got, " "), want)
	}
	two, err := c.EventsTail(4, 2)
	if err != nil || len(two.Records) != 2 || !two.More || two.NextSince != 6 {
		t.Errorf("EventsTail(4, 2) = %+v, %v; want two records, more, next 6", two, err)
	}
	if asked[1] != "after=4&limit=3" {
		t.Errorf("a limit of 2 asked %q, want one more than wanted (limit=3) so More is known", asked[1])
	}
	empty := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.EventsPage{NextAfter: 9, FirstSeq: 5})
	})
	if p, err := empty.EventsTail(9, 0); err != nil || len(p.Records) != 0 || p.NextSince != 9 || p.More {
		t.Errorf("nothing new = %+v, %v; want the same cursor back", p, err)
	}
}

func TestEventsTailLeavesCreateTimeRowsOut(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	createRows := []api.Event{
		{Seq: 5, Op: "created", IssueID: "gt-a", NewValue: str("title"), Payload: json.RawMessage(`{"status":"open"}`)},
		{Seq: 6, Op: "updated", IssueID: "gt-a", NewValue: str("a"), Comment: str("acceptance_criteria")},
		{Seq: 7, Op: "updated", IssueID: "gt-a", NewValue: str("bug"), Comment: str("issue_type")},
		{Seq: 8, Op: "updated", IssueID: "gt-a", NewValue: str("me"), Comment: str("assignee")},
		{Seq: 9, Op: "updated", IssueID: "gt-a", NewValue: str("1"), Comment: str("priority")},
		{Seq: 10, Op: "updated", IssueID: "gt-a", NewValue: str("d"), Comment: str("description")},
	}
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.EventsPage{Events: createRows, NextAfter: 10, FirstSeq: 5})
	})
	page, err := c.EventsTail(4, 0)
	if err != nil {
		t.Fatalf("EventsTail: %v", err)
	}
	if len(page.Records) != 1 || page.Records[0].Seq != 5 || page.Records[0].Op != "create" {
		t.Errorf("create-time events = %+v, want one create record at seq 5", page.Records)
	}
	if page.NextSince != 10 {
		t.Errorf("NextSince = %d, want 10: a skipped row still advances the cursor past the last row", page.NextSince)
	}
	changeRows := []api.Event{
		{Seq: 11, Op: "updated", IssueID: "gt-a", OldValue: str(""), NewValue: str("2"), Comment: str("priority")},
		{Seq: 12, Op: "updated", IssueID: "gt-a", NewValue: str("note"), Comment: str("notes")},
	}
	c = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.EventsPage{Events: changeRows, NextAfter: 12, FirstSeq: 5})
	})
	changed, err := c.EventsTail(10, 0)
	if err != nil {
		t.Fatalf("EventsTail update: %v", err)
	}
	if len(changed.Records) != 2 || changed.Records[0].Seq != 11 || changed.Records[0].Op != "update" || changed.Records[1].Seq != 12 || changed.Records[1].Op != "update" {
		t.Errorf("real-change records = %+v, want updates at seq 11 and 12: an empty old value is a real change and notes with no old value is kept", changed.Records)
	}
}

func TestEventsTailReportsAPrunedPast(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.EventsPage{NextAfter: 90, FirstSeq: 50})
	})
	var te *beads.EventsTruncatedError
	if _, err := c.EventsTail(10, 0); !errors.As(err, &te) || te.Since != 10 || te.Floor != 50 {
		t.Errorf("EventsTail below the oldest retained = %v, want *EventsTruncatedError{Since:10, Floor:50}", err)
	}
	if _, err := c.EventsTail(49, 0); err != nil {
		t.Errorf("EventsTail(49) with the oldest record 50 = %v, want none: nothing is missing", err)
	}
}

func TestConfigIsNamespacedByRigAndIssuePrefixIsTheRig(t *testing.T) {
	t.Parallel()
	var keys []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{"value":"v","set":true}`))
	})
	if v, err := c.ConfigGet("issue_prefix"); err != nil || v != "gt" {
		t.Errorf("ConfigGet(issue_prefix) = %q, %v; want the rig", v, err)
	}
	if v, err := c.ConfigGet("types.custom"); err != nil || v != "v" {
		t.Errorf("ConfigGet = %q, %v", v, err)
	}
	_ = c.ConfigSet("types.custom", "x")
	if len(keys) != 2 || keys[0] != "GET /v1/config/rig.gt.types.custom" || keys[1] != "PUT /v1/config/rig.gt.types.custom" {
		t.Errorf("requests = %v, want the key under rig.gt. and issue_prefix answered without a request", keys)
	}
}

func TestStatsJSONAndCount(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("rig") != "gt" {
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(api.Stats{Total: 6, ByStatus: map[string]int{"open": 3, "in_progress": 1, "closed": 2}})
	})
	raw, err := c.StatsJSON()
	var st struct {
		Summary map[string]int `json:"summary"`
	}
	if err != nil || json.Unmarshal(raw, &st) != nil || st.Summary["total_issues"] != 6 || st.Summary["open_issues"] != 3 || st.Summary["closed_issues"] != 2 || st.Summary["in_progress_issues"] != 1 {
		t.Errorf("StatsJSON = %s, %v; want the summary counts", raw, err)
	}
	if n, err := c.CountIssues(); err != nil || n != 6 {
		t.Errorf("CountIssues = %d, %v; want 6", n, err)
	}
}

// TestReadyFilteredCarriesTheFilterAndSignalsACutPage pins the adapter's side
// of the Client contract (gt-p85pw.7): the caller's filters cross the wire, and
// a positive limit whose page has a next cursor comes back with
// beads.ErrReadyTruncated — the tracker's way of saying more rows remain.
func TestReadyFilteredCarriesTheFilterAndSignalsACutPage(t *testing.T) {
	t.Parallel()
	var filters []api.ReadyFilter
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var f api.ReadyFilter
		_ = json.NewDecoder(r.Body).Decode(&f)
		filters = append(filters, f)
		_ = json.NewEncoder(w).Encode(api.IssuePage{
			Issues:     []api.Issue{{ID: "gt-a"}, {ID: "gt-b"}},
			NextCursor: "next",
		})
	})
	got, err := c.ReadyFiltered(beads.ReadyOptions{
		Unassigned:    true,
		ExcludeLabels: []string{"gt:skipped"},
		ExcludeTypes:  []string{"epic"},
		Limit:         2,
	})
	var capped *beads.ErrReadyTruncated
	if !errors.As(err, &capped) {
		t.Fatalf("ReadyFiltered(limit 2) err = %v, want beads.ErrReadyTruncated for a page with a next cursor", err)
	}
	if len(got) != 2 || capped.Cap != 2 || capped.TrueCount <= capped.Found {
		t.Errorf("ReadyFiltered = %d issues, sentinel %+v; want the two-row page and more behind it", len(got), *capped)
	}
	if len(filters) != 1 {
		t.Fatalf("requests = %d, want one ready page", len(filters))
	}
	f := filters[0]
	if !f.Unassigned || f.Limit != 2 || strings.Join(f.ExcludeLabels, ",") != "gt:skipped" || strings.Join(f.ExcludeTypes, ",") != "epic" {
		t.Errorf("filter = %+v, want the caller's filters carried across", f)
	}
}

// The kv store is the tracker's, reached over the service: a key set reads back
// with its value, a stored "" is a value rather than an unset key, and a key
// the tracker does not hold is ErrNotFound. The handler stands in for the
// tracker in process, so this case starts no server.
func TestKVReadsAndWritesThroughTheService(t *testing.T) {
	t.Parallel()
	stored := map[string]string{}
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/v1/kv/")
		switch {
		case r.Method == http.MethodPut:
			var req api.KVSetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stored[key] = req.Value
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/kv":
			_ = json.NewEncoder(w).Encode(api.KVListResponse{Items: stored})
		default:
			v, ok := stored[key]
			_ = json.NewEncoder(w).Encode(api.KVValue{Value: v, Set: ok})
		}
	})
	if err := c.KVSet("gt.note", "hello"); err != nil {
		t.Fatalf("KVSet: %v", err)
	}
	if err := c.KVSet("gt.blank", ""); err != nil {
		t.Fatalf("KVSet(blank): %v", err)
	}
	if got, err := c.KVGet("gt.note"); err != nil || got != "hello" {
		t.Errorf("KVGet(set) = %q, %v; want hello", got, err)
	}
	if got, err := c.KVGet("gt.blank"); err != nil || got != "" {
		t.Errorf("KVGet(blank) = %q, %v; want the stored empty value and no error", got, err)
	}
	if _, err := c.KVGet("gt.unset"); !errors.Is(err, beads.ErrNotFound) {
		t.Errorf("KVGet(unset) = %v, want beads.ErrNotFound", err)
	}
	all, err := c.KVList()
	if err != nil {
		t.Fatalf("KVList: %v", err)
	}
	if got, ok := all["gt.note"]; !ok || got != "hello" {
		t.Errorf("KVList[gt.note] = %q, present %v; want hello", got, ok)
	}
	if got, ok := all["gt.blank"]; !ok || got != "" {
		t.Errorf("KVList[gt.blank] = %q, present %v; want the stored empty value", got, ok)
	}
}

// A tracker that cannot answer is a refusal the caller must act on: every kv
// verb returns the service's error, and none of them reads it as an unset key.
func TestKVErrorsKeepTheServiceErrorAndAreNotNotFound(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"kind":"unavailable","message":"database does not answer"}`))
	})
	if _, err := c.KVGet("gt.note"); !errors.Is(err, api.ErrUnavailable) || errors.Is(err, beads.ErrNotFound) {
		t.Errorf("KVGet on an unavailable service = %v, want api.ErrUnavailable and not ErrNotFound", err)
	}
	if err := c.KVSet("gt.note", "v"); !errors.Is(err, api.ErrUnavailable) {
		t.Errorf("KVSet on an unavailable service = %v, want api.ErrUnavailable", err)
	}
	if got, err := c.KVList(); !errors.Is(err, api.ErrUnavailable) || got != nil {
		t.Errorf("KVList on an unavailable service = %v, %v; want nil and api.ErrUnavailable", got, err)
	}
}

// A missing issue is an error from ShowText, not an empty render (gt-trackershow).
func TestShowTextMissingIssueIsAnError(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such issue"}}`))
	})
	text, err := c.ShowText("gt-missing", []string{"gt-missing"})
	if err == nil || text != "" {
		t.Errorf("ShowText of a missing issue = %q, %v; want \"\" and an error", text, err)
	}
}

// A bd flag passed to ShowText is refused before any request (gt-rtxfy).
func TestShowTextRefusesAFlagWithoutARequest(t *testing.T) {
	t.Parallel()
	var asked int
	c := serve(t, func(http.ResponseWriter, *http.Request) { asked++ })
	if _, err := c.ShowText("gt-x", []string{"gt-x", "--json"}); err == nil {
		t.Error("ShowText with --json returned no error")
	}
	if asked != 0 {
		t.Errorf("ShowText with a flag sent %d requests, want none", asked)
	}
}

// DepList keeps the tracker's whole answer: a target outside this database
// (external:<rig>:<id>) is listed id-only, so DepList answers the whole
// dependency set rather than bd's local edges.
func TestDepListCarriesAnExternalTargetIDOnly(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dependencies":[` +
			`{"id":"external:om:om-7","dependency_type":"tracks","created_by":"town/crew/fixture"},` +
			`{"id":"gt-b","title":"b","status":"open","priority":2,"issue_type":"task","dependency_type":"blocks"}]}`))
	})
	got, err := c.DepList("gt-x", "")
	if err != nil {
		t.Fatalf("DepList: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("DepList = %+v, want the local link and the external one", got)
	}
	external := got[0]
	if external.ID != "external:om:om-7" || external.DependencyType != "tracks" || external.CreatedBy != "town/crew/fixture" {
		t.Errorf("external dependency = %+v, want the id, the relation and the link's record", external)
	}
	if external.Title != "" || external.Status != "" || external.Type != "" || external.Priority != 0 {
		t.Errorf("external dependency = %+v, want the target's fields empty", external)
	}
	if local := got[1]; local.ID != "gt-b" || local.DependencyType != "blocks" {
		t.Errorf("local dependency = %+v, want gt-b blocks", local)
	}
}

// DepListUp answers from one Show of the issue: the dependents the tracker
// carries, narrowed to one relation when depType names one.
func TestDepListUpReadsTheDependentsOfOneShowFilteredByRelation(t *testing.T) {
	t.Parallel()
	// The handler runs on the goroutine that sends the request, so the count is
	// atomic: a plain int would be a data race the moment a request moves.
	var asked atomic.Int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gt-x","title":"target","status":"open","priority":2,"dependents":[` +
			`{"id":"gt-b","title":"blocked","status":"open","priority":2,"issue_type":"task","dependency_type":"blocks"},` +
			`{"id":"gt-k","title":"kid","status":"open","priority":2,"issue_type":"task","dependency_type":"parent-child"}]}`))
	})
	any, err := c.DepListUp("gt-x", "")
	if err != nil || len(any) != 2 || any[0].ID != "gt-b" || any[0].DependencyType != "blocks" || any[1].ID != "gt-k" || any[1].DependencyType != "parent-child" {
		t.Errorf("DepListUp(any) = %+v, %v; want gt-b blocks and gt-k parent-child", any, err)
	}
	blocks, err := c.DepListUp("gt-x", "blocks")
	if err != nil || len(blocks) != 1 || blocks[0].ID != "gt-b" {
		t.Errorf("DepListUp(blocks) = %+v, %v; want only gt-b", blocks, err)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("DepListUp sent %d requests for two reads, want one Show each", n)
	}
}

// A wisp is an issue on the wire, so a wisp that depends on an issue is one of
// its dependents and must come through the Show mapping with its relation, for
// Show and for DepListUp alike.
func TestWispDependentsSurviveTheShowMapping(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gt-x","title":"target","status":"open","priority":2,"dependents":[` +
			`{"id":"gt-wisp-w1","title":"wisp","status":"open","priority":2,"issue_type":"task","dependency_type":"blocks"}]}`))
	})
	is, err := c.Show("gt-x")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if len(is.Dependents) != 1 || is.Dependents[0].ID != "gt-wisp-w1" || is.Dependents[0].DependencyType != "blocks" {
		t.Errorf("Show(gt-x).Dependents = %+v, want the wisp gt-wisp-w1 with relation blocks", is.Dependents)
	}
	wisps, err := c.DepListUp("gt-x", "blocks")
	if err != nil || len(wisps) != 1 || wisps[0].ID != "gt-wisp-w1" {
		t.Errorf("DepListUp(blocks) = %+v, %v; want the wisp gt-wisp-w1", wisps, err)
	}
}

// A missing issue is ErrNotFound, and a failed read is an error: neither may
// come back as an empty list, which a caller reads as "no dependents".
func TestDepListUpRefusesAMissingIssueAndAFailedRead(t *testing.T) {
	t.Parallel()
	missing := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"not_found","message":"no such issue"}`))
	})
	if deps, err := missing.DepListUp("gt-missing", ""); !errors.Is(err, beads.ErrNotFound) || deps != nil {
		t.Errorf("DepListUp of a missing issue = %+v, %v; want nil and ErrNotFound", deps, err)
	}
	down := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"kind":"unavailable","message":"database does not answer"}`))
	})
	if deps, err := down.DepListUp("gt-x", ""); err == nil || deps != nil {
		t.Errorf("DepListUp on a failed read = %+v, %v; want nil and an error", deps, err)
	}
}

// A named read sends dependents as an array, so a Dependents field that is
// absent or null means the store never filled it. DepListUp must refuse that
// with an error, not read it as "no dependents", and must not ask again.
func TestDepListUpRefusesADependentsFieldTheStoreDidNotSend(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"absent": `{"id":"gt-x","title":"target","status":"open","priority":2}`,
		"null":   `{"id":"gt-x","title":"target","status":"open","priority":2,"dependents":null}`,
	} {
		var asked atomic.Int32
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		if deps, err := c.DepListUp("gt-x", ""); err == nil || deps != nil {
			t.Errorf("DepListUp with dependents %s = %+v, %v; want nil and an error naming the gap", name, deps, err)
		}
		if n := asked.Load(); n != 1 {
			t.Errorf("DepListUp with dependents %s sent %d requests, want one Show and no second read", name, n)
		}
	}
}

// An empty array is the store's answer that nothing depends on the issue, so
// DepListUp returns an empty list and no error.
func TestDepListUpReadsAnEmptyDependentsArrayAsNoDependents(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gt-x","title":"target","status":"open","priority":2,"dependents":[]}`))
	})
	deps, err := c.DepListUp("gt-x", "")
	if err != nil || deps == nil || len(deps) != 0 {
		t.Errorf("DepListUp with dependents [] = %+v, %v; want an empty list and no error", deps, err)
	}
}

// rigRead is one read the client's rig scopes, run on the client it is given.
type rigRead struct {
	name string
	read func(c *Client) error
}

// rigReads holds one row per read that answers for the client's rig. The Ready
// row is first: with the rig unsent, its request is the first to fail.
var rigReads = []rigRead{
	{"Ready", func(c *Client) error { _, err := c.Ready(); return err }},
	{"ReadyAll", func(c *Client) error { _, err := c.ReadyAll(); return err }},
	{"ReadyFiltered", func(c *Client) error { _, err := c.ReadyFiltered(beads.ReadyOptions{}); return err }},
	{"List", func(c *Client) error { _, err := c.List(beads.ListOptions{Status: "all"}); return err }},
	{"ListByAssignee", func(c *Client) error { _, err := c.ListByAssignee("gt-polecat"); return err }},
	{"GetAssignedIssue", func(c *Client) error { _, err := c.GetAssignedIssue("gt-polecat"); return err }},
	{"ListIssueStatuses", func(c *Client) error { _, err := c.ListIssueStatuses(beads.StatusOpen); return err }},
	{"ListAssignedIssueStatuses", func(c *Client) error {
		_, err := c.ListAssignedIssueStatuses("gt-polecat", beads.StatusOpen)
		return err
	}},
}

// rigClient returns a Client for rig whose service answers every read with an
// empty page, and appends the rig each request sent to rigs.
func rigClient(t *testing.T, rig string, rigs *[]string) *Client {
	t.Helper()
	tc, err := client.New(client.Config{BaseURL: "http://127.0.0.1:1", Token: "t", SchemaLevel: api.SchemaLevel, MaxRetries: -1,
		HTTP: &http.Client{Transport: roundTrip(func(w http.ResponseWriter, r *http.Request) {
			var f struct {
				Rig string `json:"rig"`
			}
			_ = json.NewDecoder(r.Body).Decode(&f)
			*rigs = append(*rigs, f.Rig)
			_ = json.NewEncoder(w).Encode(api.IssuePage{})
		})}})
	if err != nil {
		t.Fatal(err)
	}
	return New(tc, rig)
}

// Each read that answers for the client's rig sends that rig in its request.
func TestRigScopedReadsSendTheClientsRig(t *testing.T) {
	t.Parallel()
	for _, r := range rigReads {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			var rigs []string
			if err := r.read(rigClient(t, "gt", &rigs)); err != nil {
				t.Fatalf("%s: %v", r.name, err)
			}
			if len(rigs) == 0 {
				t.Fatalf("%s sent no request", r.name)
			}
			for _, got := range rigs {
				if got != "gt" {
					t.Errorf("%s sent rig %q, want the client's rig gt", r.name, got)
				}
			}
		})
	}
}

// A client with no rig sends no rig: its reads stay unscoped as they were.
func TestRigScopedReadsSendNoRigForAClientWithNoRig(t *testing.T) {
	t.Parallel()
	for _, r := range rigReads {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			var rigs []string
			if err := r.read(rigClient(t, "", &rigs)); err != nil {
				t.Fatalf("%s: %v", r.name, err)
			}
			if len(rigs) == 0 {
				t.Fatalf("%s sent no request", r.name)
			}
			for _, got := range rigs {
				if got != "" {
					t.Errorf("%s sent rig %q for a client with no rig, want none", r.name, got)
				}
			}
		})
	}
}

// ListAcross names its rigs itself, so it sends no rig even from a client that
// has one.
func TestRigScopedReadsLeaveListAcrossSendingNoRig(t *testing.T) {
	t.Parallel()
	c, asked := acrossServer(t, api.Issue{ID: "gt-a", Title: "a"})
	if _, err := c.ListAcross([]string{"gt", "hq"}, beads.ListOptions{}); err != nil {
		t.Fatalf("ListAcross: %v", err)
	}
	f := asked()[0]
	if f.Rig != "" {
		t.Errorf("ListAcross sent rig %q, want none: it names its rigs in Rigs", f.Rig)
	}
	if got := strings.Join(f.Rigs, ","); got != "gt,hq" {
		t.Errorf("ListAcross named rigs %q, want gt,hq", got)
	}
}
