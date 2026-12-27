package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

func assertNoRawReviewMetadata(t *testing.T, desc string) {
	t.Helper()
	if strings.Contains(desc, "no_merge: true") || strings.Contains(desc, "review_only: true") {
		t.Fatalf("stale raw review metadata remains in description:\n%s", desc)
	}
	fields := beads.ParseAttachmentFields(&beads.Issue{Description: desc})
	if fields != nil && (fields.NoMerge || fields.ReviewOnly) {
		t.Fatalf("parsed stale raw review metadata from description: %+v", fields)
	}
}

func assertHasRawReviewMetadata(t *testing.T, desc string) {
	t.Helper()
	fields := beads.ParseAttachmentFields(&beads.Issue{Description: desc})
	if fields == nil || !fields.NoMerge || !fields.ReviewOnly {
		t.Fatalf("raw review metadata missing from description:\n%s", desc)
	}
	if fields.AttachedAt == "" {
		t.Fatalf("raw review metadata missing attached_at:\n%s", desc)
	}
	if _, err := time.Parse(time.RFC3339Nano, fields.AttachedAt); err != nil {
		t.Fatalf("attached_at %q is not RFC3339Nano: %v", fields.AttachedAt, err)
	}
}

func containsVarArg(line, key, value string) bool {
	plain := "--var " + key + "=" + value
	if strings.Contains(line, plain) {
		return true
	}
	quoted := "--var \"" + key + "=" + value + "\""
	return strings.Contains(line, quoted)
}

func TestParseWispIDFromJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		json    string
		wantID  string
		wantErr bool
	}{
		{
			name:   "new_epic_id",
			json:   `{"new_epic_id":"gt-wisp-abc","created":7,"phase":"vapor"}`,
			wantID: "gt-wisp-abc",
		},
		{
			name:   "root_id legacy",
			json:   `{"root_id":"gt-wisp-legacy"}`,
			wantID: "gt-wisp-legacy",
		},
		{
			name:   "result_id forward compat",
			json:   `{"result_id":"gt-wisp-result"}`,
			wantID: "gt-wisp-result",
		},
		{
			name:   "precedence prefers new_epic_id",
			json:   `{"root_id":"gt-wisp-legacy","new_epic_id":"gt-wisp-new"}`,
			wantID: "gt-wisp-new",
		},
		{
			name:    "missing id keys",
			json:    `{"created":7,"phase":"vapor"}`,
			wantErr: true,
		},
		{
			name:    "invalid JSON",
			json:    `{"new_epic_id":`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, err := parseWispIDFromJSON([]byte(tt.json))
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseWispIDFromJSON() error = %v, wantErr %v", err, tt.wantErr)
			}
			if gotID != tt.wantID {
				t.Fatalf("parseWispIDFromJSON() id = %q, want %q", gotID, tt.wantID)
			}
		})
	}
}

func TestExtractIssueID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"unwraps external format", "external:gt-mol:gt-mol-abc123", "gt-mol-abc123"},
		{"unwraps beads external", "external:beads-task:beads-task-xyz", "beads-task-xyz"},
		{"passes through hq IDs", "hq-abc123", "hq-abc123"},
		{"passes through plain IDs", "gt-abc123", "gt-abc123"},
		{"handles malformed external (only 2 parts)", "external:gt-mol", "external:gt-mol"},
		{"handles empty string", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := beads.ExtractIssueID(tt.id)
			if got != tt.want {
				t.Errorf("ExtractIssueID(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}

// rigTown is a temp town whose routes send gt- to the gastown rig, with
// the town and rig .beads directories on disk.
func rigTown(t *testing.T) (townRoot, rigBeadsDir string) {
	t.Helper()
	townRoot = t.TempDir()
	rigBeadsDir = filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
	for _, dir := range []string{filepath.Join(townRoot, ".beads"), filepath.Join(townRoot, "mayor", "rig"), rigBeadsDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	writeTestRoutes(t, townRoot, []beads.Route{{Prefix: "gt-", Path: "gastown/mayor/rig"}, {Prefix: "hq-", Path: "."}})
	return townRoot, rigBeadsDir
}

// rigOnlyStores answers the pinned store of the gastown rig's .beads from
// rig, every other pinned store from an empty database, and routed reads
// from routed. opened records each pinned beads directory.
func rigOnlyStores(rig, routed *beadsfake.Fake, opened *[]string) slingStores {
	return slingStores{
		pinned: func(beadsDir string) slingStore {
			*opened = append(*opened, beadsDir)
			if strings.HasSuffix(filepath.ToSlash(beadsDir), "gastown/mayor/rig/.beads") {
				return slingFake{rig}
			}
			return slingFake{beadsfake.New()}
		},
		routed: func(string) slingStore { return slingFake{routed} },
	}
}

// TestBeadInfoReadsRoutedBeadFromRigDatabase: a rig-prefixed bead is read
// from the rig's database its route names, not the town's, and the issue
// fields survive the read.
func TestBeadInfoReadsRoutedBeadFromRigDatabase(t *testing.T) {
	t.Parallel()
	townRoot, _ := rigTown(t)
	rig := beadsfake.New()
	rig.Seed(
		beads.Issue{ID: "gt-new123", Title: "Routed bead", Description: "body", Type: "bug", Labels: []string{"x"}},
		beads.Issue{ID: "gt-wisp-old"},
	)
	if err := rig.AddDependency("gt-new123", "gt-wisp-old"); err != nil {
		t.Fatal(err)
	}
	var opened []string

	info, err := rigOnlyStores(rig, beadsfake.New(), &opened).beadInfo(townRoot, "gt-new123")
	if err != nil {
		t.Fatalf("beadInfo: %v (pinned %q)", err, opened)
	}
	if info.Title != "Routed bead" || info.IssueType != "bug" || len(info.Labels) != 1 || len(info.Dependencies) != 1 {
		t.Fatalf("info = %+v, want routed issue fields preserved", info)
	}
	if len(opened) != 1 {
		t.Fatalf("pinned stores opened = %q, want only the rig's", opened)
	}
}

// TestSlingRejectsBeadMissingFromTargetRigBeforeSpawn: a bead that resolves
// from HQ but is absent from the target rig's own database is refused before
// a polecat is spawned for it.
func TestSlingRejectsBeadMissingFromTargetRigBeforeSpawn(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.addBead("gt-r2405", beadInfo{Title: "HQ-owned issue"})
	h.run.resolveTarget = h.run.resolveSlingTarget
	h.run.verifyInTargetRig = func(id, rig, _ string) error {
		return fmt.Errorf("bead %s is not present in target rig %q", id, rig)
	}

	wantSlingErr(t, h.sling("gt-r2405", "gastown"), "not present in target rig")
	h.wantNo("spawn")
	h.wantNo("hook")
}

// TestTargetRigDatabaseAllowsRouteResolvedGtBead: a gt- bead whose id also
// reads like an hq one is checked in the target rig's own database and found
// there; a bead only the town holds is refused.
func TestTargetRigDatabaseAllowsRouteResolvedGtBead(t *testing.T) {
	t.Parallel()
	townRoot, _ := rigTown(t)
	rig := beadsfake.New()
	rig.Seed(beads.Issue{ID: "gt-hq-oy83-cleanup", Title: "Route issue"})
	town := beadsfake.New(beadsfake.WithPrefix("hq"))
	town.Seed(beads.Issue{ID: "hq-r2405", Title: "HQ-owned issue"})
	var opened []string
	stores := rigOnlyStores(rig, town, &opened)

	if err := stores.verifyInTargetRig("gt-hq-oy83-cleanup", "gastown", townRoot); err != nil {
		t.Fatalf("verifyBeadExistsInTargetRigDatabase: %v (pinned %q)", err, opened)
	}
	if err := stores.verifyInTargetRig("hq-r2405", "gastown", townRoot); err == nil || !strings.Contains(err.Error(), "not present in target rig") {
		t.Fatalf("verify of a town-only bead = %v, want not present in target rig", err)
	}
}

// TestScheduleBeadRejectsMissingTargetRigDatabaseBeforeContext: scheduling
// a bead absent from the target rig's database is refused before any sling
// context, cook, convoy or feed write.
func TestScheduleBeadRejectsMissingTargetRigDatabaseBeforeContext(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.addBead("gt-r2405", beadInfo{Title: "HQ-owned issue"})
	h.run.verifyInTargetRig = func(id, rig, _ string) error {
		return fmt.Errorf("bead %s is not present in target rig %q", id, rig)
	}

	err := h.run.scheduleSlingBead("gt-r2405", "gastown", ScheduleOptions{Formula: "mol-polecat-work"})
	wantSlingErr(t, err, "not present in target rig")
	for _, sideEffect := range []string{"find context", "create context", "update context", "cook", "feed"} {
		h.wantNo(sideEffect)
	}
}

// TestBatchSlingRejectsMissingTargetRigDatabaseBeforeSpawn: a bead the
// target rig's database does not hold stops the whole batch before any
// formula is cooked or any polecat is spawned.
func TestBatchSlingRejectsMissingTargetRigDatabaseBeforeSpawn(t *testing.T) {
	t.Parallel()
	f := newBatchSlingFake(t)
	f.b.resolveFormula = func(string, bool, string, string) string { return "mol-polecat-work" }
	f.b.verifyInTargetRig = func(beadID, targetRig, townRoot string) error {
		if beadID == "gt-r2405" {
			return errors.New("bead " + beadID + " is not present in target rig " + targetRig + " beads database")
		}
		return nil
	}

	err := f.b.run([]string{"gt-ok", "gt-r2405"}, "gastown", filepath.Join(t.TempDir(), ".beads"))
	if err == nil {
		t.Fatal("expected target-rig database validation error")
	}
	if !strings.Contains(err.Error(), "not present in target rig") {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(f.executed) != 0 || f.cooked != 0 {
		t.Fatalf("slung %v and cooked %d times before target-rig validation rejected the batch", f.executed, f.cooked)
	}
}

func TestSchedulerRejectsReviewOnlyForEpicConvoy(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("review-only", false, "")
	if err := cmd.Flags().Set("review-only", "true"); err != nil {
		t.Fatalf("set review-only flag: %v", err)
	}

	for _, mode := range []string{"epic", "convoy"} {
		err := validateNoTaskOnlySchedulerFlags(cmd, mode)
		if err == nil {
			t.Fatalf("validateNoTaskOnlySchedulerFlags(%s) accepted --review-only", mode)
		}
		if !strings.Contains(err.Error(), "--review-only") {
			t.Fatalf("validateNoTaskOnlySchedulerFlags(%s) error = %v, want --review-only", mode, err)
		}
	}
}

// TestResolveTargetRejectsLivePolecatMissingTargetRigDatabase: a live
// polecat target, in every address form, is refused when the bead is absent
// from that polecat's rig database.
func TestResolveTargetRejectsLivePolecatMissingTargetRigDatabase(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"gastown/polecats/toast", "gastown/toast", "gt-gastown-polecat-toast"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.run.resolveAgent = func(string) (string, string, string, error) {
				return "gastown/polecats/toast", "%1", slingTestTown + "/gastown/polecats/toast", nil
			}
			h.run.verifyInTargetRig = func(id, rig, _ string) error {
				h.record("verify %s in %s", id, rig)
				return fmt.Errorf("bead %s is not present in target rig %q", id, rig)
			}

			_, err := h.run.resolveSlingTarget(target, ResolveTargetOptions{BeadID: "gt-r2405", TownRoot: slingTestTown})
			wantSlingErr(t, err, "not present in target rig")
			h.wantCalls("verify", "verify gt-r2405 in gastown")
		})
	}
}

// TestResolveTargetCreateSpawnsPolecatShorthandWhenPaneMissing: under
// --create, a <rig>/<name> shorthand with no session and no crew member of
// that name spawns the named polecat, keeping --create.
func TestResolveTargetCreateSpawnsPolecatShorthandWhenPaneMissing(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	var gotRig string
	var got SlingSpawnOptions
	h.run.spawnPolecat = func(rig string, opts SlingSpawnOptions) (*SpawnedPolecatInfo, error) {
		gotRig, got = rig, opts
		return &SpawnedPolecatInfo{RigName: rig, PolecatName: opts.Name}, nil
	}

	res, err := h.run.resolveSlingTarget("gastown/toast", ResolveTargetOptions{Create: true, NoBoot: true})
	if err != nil {
		t.Fatalf("resolveTarget: %v", err)
	}
	if gotRig != "gastown" || got.Name != "toast" || !got.Create {
		t.Fatalf("spawn(%q, Name=%q Create=%v), want (gastown, toast, true)", gotRig, got.Name, got.Create)
	}
	if res.Agent != "gastown/polecats/toast" {
		t.Fatalf("Agent = %q, want gastown/polecats/toast", res.Agent)
	}
}

// TestResolveTargetCreateDoesNotSpawnCrewShorthandWhenPaneMissing: a
// <rig>/<name> shorthand that names a crew member with no session stays a
// resolve error even under --create; it never becomes a polecat.
func TestResolveTargetCreateDoesNotSpawnCrewShorthandWhenPaneMissing(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.crew["gastown/toast"] = true

	_, err := h.run.resolveSlingTarget("gastown/toast", ResolveTargetOptions{Create: true, NoBoot: true})
	wantSlingErr(t, err, "resolving target")
	h.wantNo("spawn")
}

func TestTargetRigDatabaseLookupFailsClosedWithoutTownRoot(t *testing.T) {
	t.Parallel()
	err := verifyBeadExistsInTargetRigDatabase(slingStores{}, "gt-r2405", "gastown", "")
	if err == nil {
		t.Fatal("expected fail-closed error without town root")
	}
	if !strings.Contains(err.Error(), "town root is unavailable") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestTargetRigVerificationRefusesAnAbsentWorkspace: verification opens the
// target rig's database, so a rig this town's routes name but whose workspace
// it does not hold is refused before any store is pinned to that address. A
// seat's skeleton leaves its sibling rigs out, and pinning bd to an absent
// workspace would send it at whatever it fell back to (gt-dmtmv).
func TestTargetRigVerificationRefusesAnAbsentWorkspace(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTestRoutes(t, townRoot, []beads.Route{
		{Prefix: "bb-", Path: "b/mayor/rig"},
		{Prefix: "hq-", Path: "."},
	})
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The registry places rig b on a database, so the refusal can only be the
	// absent workspace.
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "town.json"), []byte(`{
  "type": "town",
  "version": 2,
  "name": "seat",
  "registry": {"version": 1, "rigs": {
    "b": {"beads": {"prefix": "bb"}, "dolt_database": "bbdb"}
  }}
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var opened []string
	stores := slingStores{
		pinned: func(beadsDir string) slingStore {
			opened = append(opened, beadsDir)
			return slingFake{beadsfake.New()}
		},
		routed: func(string) slingStore { return slingFake{beadsfake.New()} },
	}

	err := stores.verifyInTargetRig("bb-1", "b", townRoot)
	if err == nil || !strings.Contains(err.Error(), "cannot resolve target rig") {
		t.Fatalf("verifyInTargetRig = %v, want the unresolvable-target refusal", err)
	}
	if len(opened) != 0 {
		t.Fatalf("verification pinned a store to %q; the workspace is absent", opened)
	}
}

// TestRestoreRollbackRawWorkflowFieldsRestoresOriginalValues: a rollback puts
// the raw workflow fields back to their pre-sling values and keeps the
// current metadata and body.
func TestRestoreRollbackRawWorkflowFieldsRestoresOriginalValues(t *testing.T) {
	t.Parallel()
	current := strings.Join([]string{
		"no_merge: true",
		"review_only: true",
		"dispatched_by: " + slingTestSeat,
		"",
		"Keep this body.",
	}, "\n")
	work := beadsfake.New()
	work.Seed(beads.Issue{ID: "gt-rawrollback", Status: "hooked", Description: current})
	townRoot := t.TempDir()
	original := &beadInfo{Description: strings.Join([]string{
		"no_merge: true",
		"",
		"Original body.",
	}, "\n")}

	restored, err := fakeSlingStores(work).restoreRawWorkflowFields("gt-rawrollback", townRoot, filepath.Join(townRoot, "gastown", "polecats", "toast"), &beadInfo{Description: current}, original)
	if err != nil || !restored {
		t.Fatalf("restoreRollbackRawWorkflowFields = %v, %v; want restored", restored, err)
	}

	shown, _ := work.Show("gt-rawrollback")
	desc := shown.Description
	fields := beads.ParseAttachmentFields(&beads.Issue{Description: desc})
	if fields == nil || !fields.NoMerge || fields.ReviewOnly {
		t.Fatalf("rollback did not restore original workflow values: %+v\n%s", fields, desc)
	}
	if !strings.Contains(desc, "dispatched_by: "+slingTestSeat) || !strings.Contains(desc, "Keep this body.") {
		t.Fatalf("rollback did not preserve current metadata/body:\n%s", desc)
	}
}

// updateRecordingStore is a slingFake that keeps each UpdateOptions it is given.
type updateRecordingStore struct {
	slingFake
	updates *[]beads.UpdateOptions
}

func (s updateRecordingStore) Update(id string, opts beads.UpdateOptions) error {
	*s.updates = append(*s.updates, opts)
	return s.slingFake.Update(id, opts)
}

// TestSlingRawWorkflowRestoreGuardsOnTheHolder: the rollback names the holder it
// read as --if-assignee, or "" for an unassigned bead (gt-l0jqwx).
func TestSlingRawWorkflowRestoreGuardsOnTheHolder(t *testing.T) {
	t.Parallel()
	current := strings.Join([]string{"no_merge: true", "review_only: true", "", "Keep this body."}, "\n")
	original := &beadInfo{Description: "no_merge: true\n\nOriginal body."}
	for _, row := range []struct{ status, holder string }{{"hooked", "gastown/polecats/dementus"}, {"open", ""}} {
		work := beadsfake.New()
		work.Seed(beads.Issue{ID: "gt-rawguard", Status: row.status, Assignee: row.holder, Description: current})
		var updates []beads.UpdateOptions
		store := updateRecordingStore{slingFake{work}, &updates}
		stores := slingStores{pinned: func(string) slingStore { return store }, routed: func(string) slingStore { return store }}
		townRoot := t.TempDir()
		restored, err := stores.restoreRawWorkflowFields("gt-rawguard", townRoot, filepath.Join(townRoot, "gastown", "polecats", "toast"), &beadInfo{Description: current, Assignee: row.holder}, original)
		if err != nil || !restored {
			t.Fatalf("restoreRawWorkflowFields(holder %q) = %v, %v; want restored", row.holder, restored, err)
		}
		if len(updates) != 1 || updates[0].IfAssignee == nil || *updates[0].IfAssignee != row.holder {
			t.Fatalf("holder %q: recorded %d updates, want one guarded on that holder", row.holder, len(updates))
		}
	}
}

// TestSlingStoreFieldsGuardsOnTheHolder: the description write names the holder
// it read as --if-assignee, or "" for an unassigned bead (gt-l0jqwx).
func TestSlingStoreFieldsGuardsOnTheHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ status, holder string }{{"hooked", "gastown/polecats/dementus"}, {"open", ""}} {
		work := beadsfake.New()
		work.Seed(beads.Issue{ID: "gt-storeguard", Status: row.status, Assignee: row.holder, Description: "Body."})
		var updates []beads.UpdateOptions
		store := updateRecordingStore{slingFake{work}, &updates}
		stores := slingStores{pinned: func(string) slingStore { return store }, routed: func(string) slingStore { return store }}
		if err := storeFieldsInBeadFromTownRoot(stores, t.TempDir(), "gt-storeguard", beadFieldUpdates{AttachedFormula: "mol-dog-reaper"}); err != nil {
			t.Fatalf("storeFieldsInBeadFromTownRoot(holder %q): %v", row.holder, err)
		}
		if len(updates) != 1 || updates[0].IfAssignee == nil || *updates[0].IfAssignee != row.holder {
			t.Fatalf("holder %q: recorded %d updates, want one guarded on that holder", row.holder, len(updates))
		}
	}
}

// storeFieldTest drives storeFieldsInBeadFromTownRoot with store pinned and an empty routed store, so a failed read never opens bd.
func storeFieldTest(t *testing.T, store slingStore, id string) error {
	stores := slingStores{
		pinned: func(string) slingStore { return store },
		routed: func(string) slingStore { return slingFake{beadsfake.New()} },
	}
	return storeFieldsInBeadFromTownRoot(stores, t.TempDir(), id, beadFieldUpdates{AttachedFormula: "mol-dog-reaper"})
}

func storeFieldBead(id string) *beadsfake.Fake {
	work := beadsfake.New()
	work.Seed(beads.Issue{ID: id, Status: "open", Description: "Body."})
	return work
}

// nilRevisionStore reports no revision, as a tracker rig's store does, and counts its shows.
type nilRevisionStore struct {
	slingStore
	shows int
}

func (s *nilRevisionStore) Show(id string) (*beads.Issue, error) {
	s.shows++
	issue, err := s.slingStore.Show(id)
	if err == nil {
		issue.Revision = nil
	}
	return issue, err
}

// TestSlingStoreFieldsKeepsEditBetweenReadAndWrite: an edit between read and write survives beside the fields (gt-7dlzj4).
func TestSlingStoreFieldsKeepsEditBetweenReadAndWrite(t *testing.T) {
	t.Parallel()
	work := storeFieldBead("gt-storeedit")
	edited := "Body.\n\nEdited by the holder."
	store := &hookEditStore{slingFake: slingFake{work}, mutate: func(id string) error {
		return work.Update(id, beads.UpdateOptions{Description: &edited})
	}}
	err := storeFieldTest(t, store, "gt-storeedit")
	got, _ := work.Show("gt-storeedit")
	if fields := beads.ParseAttachmentFields(got); err != nil || !strings.Contains(got.Description, edited) || fields == nil || fields.AttachedFormula != "mol-dog-reaper" {
		t.Fatalf("err %v, description %q fields %+v, want the edit and the attachment fields", err, got.Description, fields)
	}
}

// TestSlingStoreFieldsAssigneeChangeRefuses: a changed assignee returns the guard error and writes nothing.
func TestSlingStoreFieldsAssigneeChangeRefuses(t *testing.T) {
	t.Parallel()
	work := storeFieldBead("gt-storeholder")
	moved := "gastown/polecats/toast"
	store := &hookEditStore{slingFake: slingFake{work}, mutate: func(id string) error {
		return work.Update(id, beads.UpdateOptions{Assignee: &moved})
	}}
	err := storeFieldTest(t, store, "gt-storeholder")
	got, _ := work.Show("gt-storeholder")
	if !errors.Is(err, beads.ErrGuardNotHeld) || got.Description != "Body." || got.Assignee != moved {
		t.Fatalf("err %v, bead %+v, want ErrGuardNotHeld and no field write", err, got)
	}
}

// TestSlingStoreFieldsGuardRefusalsExhaust: a store refusing every write returns the guard error after 3 writes.
func TestSlingStoreFieldsGuardRefusalsExhaust(t *testing.T) {
	t.Parallel()
	calls := 0
	err := storeFieldTest(t, updateFailsStore{slingFake{storeFieldBead("gt-storerefuse")}, fmt.Errorf("bd update gt-storerefuse: refused: %w", beads.ErrGuardNotHeld), &calls}, "gt-storerefuse")
	if !errors.Is(err, beads.ErrGuardNotHeld) || calls != 3 {
		t.Fatalf("err %v after %d writes, want ErrGuardNotHeld after 3 writes", err, calls)
	}
}

// TestSlingStoreFieldsReReadFailureReturnsError: a failed re-read after a guard refusal is returned.
func TestSlingStoreFieldsReReadFailureReturnsError(t *testing.T) {
	t.Parallel()
	work := storeFieldBead("gt-storeread")
	edited := "Edited."
	store := &hookEditStore{slingFake: slingFake{work}, failShow: 2, mutate: func(id string) error {
		return work.Update(id, beads.UpdateOptions{Description: &edited})
	}}
	err := storeFieldTest(t, store, "gt-storeread")
	if err == nil || !strings.Contains(err.Error(), "fetching bead") || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("err %v, want the failed re-read", err)
	}
}

// TestSlingStoreFieldsNonGuardErrorReturnsImmediately: a non-guard write error is not retried.
func TestSlingStoreFieldsNonGuardErrorReturnsImmediately(t *testing.T) {
	t.Parallel()
	calls := 0
	err := storeFieldTest(t, updateFailsStore{slingFake{storeFieldBead("gt-storefail")}, errors.New("disk full"), &calls}, "gt-storefail")
	if err == nil || !strings.Contains(err.Error(), "disk full") || calls != 1 {
		t.Fatalf("err %v after %d writes, want the non-guard error after 1 write", err, calls)
	}
}

// TestSlingStoreFieldsNilRevisionWritesOnHolder: a nil-revision store writes with IfAssignee only.
func TestSlingStoreFieldsNilRevisionWritesOnHolder(t *testing.T) {
	t.Parallel()
	var opts []beads.UpdateOptions
	store := &nilRevisionStore{slingStore: updateRecordingStore{slingFake{storeFieldBead("gt-storenil")}, &opts}}
	err := storeFieldTest(t, store, "gt-storenil")
	if err != nil || store.shows != 1 || len(opts) != 1 || opts[0].IfRevision != nil || opts[0].IfAssignee == nil {
		t.Fatalf("err %v, %d shows, updates %+v, want one write on IfAssignee alone", err, store.shows, opts)
	}
}

// TestSlingStoreFieldsNilRevisionRefusalReturnsAtOnce: a nil-revision guard refusal writes once and re-reads nothing.
func TestSlingStoreFieldsNilRevisionRefusalReturnsAtOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	guard := fmt.Errorf("bd update gt-storenilrefused: refused: %w", beads.ErrGuardNotHeld)
	store := &nilRevisionStore{slingStore: updateFailsStore{slingFake{storeFieldBead("gt-storenilrefused")}, guard, &calls}}
	err := storeFieldTest(t, store, "gt-storenilrefused")
	if !errors.Is(err, beads.ErrGuardNotHeld) || calls != 1 || store.shows != 1 {
		t.Fatalf("err %v after %d shows and %d writes, want ErrGuardNotHeld after 1 show and 1 write", err, store.shows, calls)
	}
}

// TestSlingFormulaRollsBackSpawnedPolecatOnWispFailure: a formula slung to a
// rig spawns its polecat before the wisp exists, so a failed wisp create
// rolls the polecat back, naming no bead and using the polecat's clone as the
// working directory.
func TestSlingFormulaRollsBackSpawnedPolecatOnWispFailure(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.run.createWisp = func(string, string, string, []string) ([]byte, error) {
		return nil, errors.New("missing required vars")
	}
	h.run.rollbackArtifacts = func(s *SpawnedPolecatInfo, _, id, dir string) {
		h.record("rollback %s bead=%q dir=%s", s.PolecatName, id, dir)
	}

	err := h.run.runFormula(context.Background(), []string{"mol-anything", "gastown"})
	wantSlingErr(t, err, "creating wisp")
	h.wantCalls("rollback", `rollback Toast bead="" dir=`+slingTestTown+"/gastown/polecats/Toast")
}

// TestRunSlingFormulaPersistsVarContext: a standalone formula sling passes
// its --var values to the wisp and stores the formula, the vars and ralph
// mode on the wisp it hooks, so they survive the session.
func TestRunSlingFormulaPersistsVarContext(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.run.resolveSelf = func() (string, string, string, error) { return slingTestSeat, "", slingTestTown, nil }
	h.run.opts.vars = []string{"version=1.2.3", "channel=stable"}
	h.run.opts.ralph = true

	if err := h.run.runFormula(context.Background(), []string{"mol-anything"}); err != nil {
		t.Fatalf("runFormula: %v", err)
	}
	h.wantCalls("create wisp", "create wisp mol-anything vars=version=1.2.3,channel=stable")
	h.wantCalls("hook", "hook gt-wisp-new "+slingTestSeat)

	stored := h.stored["gt-wisp-new"]
	if len(stored) != 1 {
		t.Fatalf("stored field updates = %+v, want one", stored)
	}
	u := stored[0]
	if u.AttachedFormula != "mol-anything" {
		t.Errorf("AttachedFormula = %q, want mol-anything", u.AttachedFormula)
	}
	if u.FormulaVars != "version=1.2.3\nchannel=stable" || strings.Join(u.Vars, ",") != "version=1.2.3,channel=stable" {
		t.Errorf("vars = %q / %q, want both --var values", u.FormulaVars, u.Vars)
	}
	if u.Mode == nil || *u.Mode != "ralph" {
		t.Errorf("Mode = %v, want ralph", u.Mode)
	}
}

// TestRunSlingFormulaNoOpWhenSameFormulaAlreadyHooked: slinging a formula
// already hooked to the target, in the same mode, writes nothing: no cook, no
// new wisp, no hook and no field update.
func TestRunSlingFormulaNoOpWhenSameFormulaAlreadyHooked(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.run.resolveSelf = func() (string, string, string, error) { return slingTestSeat, "", slingTestTown, nil }
	h.hookedFormulas[slingTestSeat] = &beads.Issue{ID: "gt-wisp-existing"}

	if err := h.run.runFormula(context.Background(), []string{"mol-anything"}); err != nil {
		t.Fatalf("runFormula: %v", err)
	}
	for _, write := range []string{"cook", "create wisp", "hook", "store fields"} {
		h.wantNo(write)
	}
}

// TestRunSlingFormulaUpdatesModeWhenSameFormulaAlreadyHooked: re-slinging
// the hooked formula without --ralph clears the stale ralph mode on the
// existing wisp and the agent, and still creates no new wisp.
func TestRunSlingFormulaUpdatesModeWhenSameFormulaAlreadyHooked(t *testing.T) {
	t.Parallel()
	h := newSlingHarness(t)
	h.run.resolveSelf = func() (string, string, string, error) { return slingTestSeat, "", slingTestTown, nil }
	h.hookedFormulas[slingTestSeat] = &beads.Issue{ID: "gt-wisp-existing", Description: "attached_formula: mol-anything\nmode: ralph"}

	if err := h.run.runFormula(context.Background(), []string{"mol-anything"}); err != nil {
		t.Fatalf("runFormula: %v", err)
	}
	stored := h.stored["gt-wisp-existing"]
	if len(stored) != 1 || stored[0].Mode == nil || *stored[0].Mode != "" {
		t.Fatalf("stored field updates = %+v, want one clearing the mode", stored)
	}
	h.wantNo("create wisp")
}

// TestFormulaVarsForBeadPassesFeatureAndIssueVars verifies that gt sling
// <formula> --on <bead> bonds with --var feature=<title> and --var
// issue=<beadID> first, then the caller's vars, for a formula declaring none.
func TestFormulaVarsForBeadPassesFeatureAndIssueVars(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	fake := &fakeCook{out: cookTree(`{"formula": "mol-review", "vars": [], "steps": []}`)}
	vars, err := formulaBDVia(fake.open).varsForBead("mol-review", "gt-abc123", "My Test Feature", town, town, []string{"k=v"})
	if err != nil {
		t.Fatalf("varsForBead: %v", err)
	}
	want := []string{"feature=My Test Feature", "issue=gt-abc123", "k=v"}
	if strings.Join(vars, "|") != strings.Join(want, "|") {
		t.Fatalf("vars = %q, want %q", vars, want)
	}
}

// TestLooksLikeBeadID tests the bead ID pattern recognition function.
// This ensures gt sling accepts bead IDs even when routing-based verification fails.
// Fixes: gt sling bd-ka761 failing with 'not a valid bead or formula'
//
// Note: looksLikeBeadID is a fallback check in sling. The actual sling flow is:
// 1. Try verifyBeadExists (routing-based lookup)
// 2. Try verifyFormulaExists (formula check)
// 3. Fall back to looksLikeBeadID pattern match
// So "mol-release" matches the pattern but won't be treated as bead in practice
// because it would be caught by formula verification first.
func TestLooksLikeBeadID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  bool
	}{
		// Valid bead IDs - should return true
		{"gt-abc123", true},
		{"bd-ka761", true},
		{"hq-cv-abc", true},
		{"ap-qtsup.16", true},
		{"beads-xyz", true},
		{"jv-v599", true},
		{"gt-9e8s5", true},
		{"hq-00gyg", true},

		// Short prefixes that match pattern (but may be formulas in practice)
		{"mol-release", true}, // 3-char prefix matches pattern (formula check runs first in sling)
		{"mol-abc123", true},  // 3-char prefix matches pattern

		// Non-bead strings - should return false
		{"formula-name", false}, // "formula" is 7 chars (> 5)
		{"witness", false},      // no hyphen
		{"gastown", false},      // no hyphen
		{"deacon/dogs", false},  // contains slash
		{"", false},             // empty
		{"-abc", false},         // starts with hyphen
		{"GT-abc", false},       // uppercase prefix
		{"123-abc", false},      // numeric prefix
		{"a-", false},           // nothing after hyphen
		{"aaaaaa-b", false},     // prefix too long (6 chars)

		// Injection / invalid suffix characters - should return false
		{"gt-abc;rm -rf /", false}, // shell injection in suffix
		{"gt-abc$(cmd)", false},    // command substitution in suffix
		{"gt-abc&bg", false},       // ampersand in suffix
		{"gt-abc|pipe", false},     // pipe in suffix
		{"gt-abc`tick`", false},    // backtick in suffix
		{"gt-abc>redir", false},    // redirect in suffix
		{"gt-abc<redir", false},    // redirect in suffix
		{"gt-abc'quote", false},    // single quote in suffix
		{"gt-abc\"dquote", false},  // double quote in suffix
		{"gt-abc\\slash", false},   // backslash in suffix
		{"gt-abc xyz", false},      // space in suffix
		{"gt-ABC", false},          // uppercase in suffix
		{"gt-abc/path", false},     // slash in suffix
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := looksLikeBeadID(tt.input)
			if got != tt.want {
				t.Errorf("looksLikeBeadID(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

// TestCheckCrossRigGuard verifies that cross-rig sling is rejected when a bead's
// prefix doesn't match the target rig. This prevents slinging beads-codebase issues
// to gastown polecats, which cannot fix code in a different rig's repo.
// Fixes: gt-myecw
func TestCheckCrossRigGuard(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	beadsDir := filepath.Join(tmpDir, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	routesContent := `{"prefix":"gt-","path":"gastown/mayor/rig"}
{"prefix":"bd-","path":"beads/mayor/rig"}
{"prefix":"hq-","path":"."}
`
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(routesContent), 0644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		beadID      string
		targetAgent string
		wantErr     bool
	}{
		{
			name:        "same rig: gt bead to gastown polecat",
			beadID:      "gt-abc123",
			targetAgent: "gastown/polecats/Toast",
			wantErr:     false,
		},
		{
			name:        "same rig: bd bead to beads polecat",
			beadID:      "bd-ka761",
			targetAgent: "beads/polecats/obsidian",
			wantErr:     false,
		},
		{
			name:        "cross-rig: bd bead to gastown polecat",
			beadID:      "bd-ka761",
			targetAgent: "gastown/polecats/Toast",
			wantErr:     true,
		},
		{
			name:        "cross-rig: gt bead to beads polecat",
			beadID:      "gt-abc123",
			targetAgent: "beads/polecats/obsidian",
			wantErr:     true,
		},
		{
			// Known town-root prefix: warn but allow. A crew member with a broken
			// redirect chain may create hq-* beads that legitimately target a rig
			// polecat (gt-gbu). Hard-rejecting silently drops all their polecat work.
			name:        "town-level: hq bead to rig (warns but allows — gt-gbu)",
			beadID:      "hq-abc123",
			targetAgent: "gastown/polecats/Toast",
			wantErr:     false,
		},
		{
			// Truly unknown prefix (not in routes.jsonl): hard reject.
			name:        "unknown prefix: rejected (no route exists at all)",
			beadID:      "xx-unknown",
			targetAgent: "gastown/polecats/Toast",
			wantErr:     true,
		},
		{
			name:        "empty bead prefix: allowed",
			beadID:      "nohyphen",
			targetAgent: "gastown/polecats/Toast",
			wantErr:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkCrossRigGuard(tc.beadID, tc.targetAgent, tmpDir)
			if (err != nil) != tc.wantErr {
				t.Errorf("checkCrossRigGuard(%q, %q) error = %v, wantErr %v", tc.beadID, tc.targetAgent, err, tc.wantErr)
			}
			if err != nil && tc.wantErr {
				errMsg := err.Error()
				if !strings.Contains(errMsg, "cross-rig mismatch") && !strings.Contains(errMsg, "not in routes") {
					t.Errorf("expected cross-rig mismatch or unknown-prefix error, got: %v", err)
				}
				if !strings.Contains(errMsg, "--force") {
					t.Errorf("error should mention --force override, got: %v", err)
				}
				if !strings.Contains(errMsg, "gt bead create --rig=") {
					t.Errorf("error should mention gt bead create --rig=, got: %v", err)
				}
			}
		})
	}
}

func TestIsHookedAgentDead_UnknownFormat(t *testing.T) {
	t.Parallel()
	// Unknown assignee formats should return false (conservative)
	tests := []struct {
		name     string
		assignee string
	}{
		{"empty", ""},
		{"unknown_single", "foobar"},
		{"four_parts", "a/b/c/d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if isHookedAgentDead(tt.assignee) {
				t.Errorf("isHookedAgentDead(%q) = true, want false (unknown format)", tt.assignee)
			}
		})
	}
}

// TestHookedAgentDead: a crew address (rig or town) is never dead and the
// session read is never called; a polecat is dead only when the read confirms
// there is no session.
func TestHookedAgentDead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		assignee   string
		alive      bool
		readErr    error
		wantDead   bool
		wantNoRead bool
	}{
		{"rig crew address is never dead and is never read", "gastown/crew/operator", false, nil, false, true},
		{"town crew address is never dead and is never read", "town/crew/overseer", false, nil, false, true},
		{"polecat without a session is dead", "gastown/polecats/toast", false, nil, true, false},
		{"polecat with a session is not dead", "gastown/polecats/toast", true, nil, false, false},
		{"polecat read error is not dead", "gastown/polecats/toast", false, errors.New("tmux unavailable"), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called := false
			got := isHookedAgentDeadWith(tt.assignee, func(sessionName string) (bool, error) {
				called = true
				return tt.alive, tt.readErr
			})
			if got != tt.wantDead {
				t.Errorf("isHookedAgentDeadWith(%q) = %v, want %v", tt.assignee, got, tt.wantDead)
			}
			if called == tt.wantNoRead {
				t.Errorf("session read called = %v, want %v", called, !tt.wantNoRead)
			}
		})
	}
}

// TestHookBeadWithRetryWritesHookDirDatabase: the hook lands as hooked to the
// target agent in hookDir's own database (a pinned store, whose mutations
// auto-commit, so the read-back and every later bd call see it).
func TestHookBeadWithRetryWritesHookDirDatabase(t *testing.T) {
	t.Parallel()
	hookDir := t.TempDir()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-test123", Title: "t", Status: "open"})
	stores := dirSlingStores(map[string]*beadsfake.Fake{beads.ResolveBeadsDir(hookDir): db}, beadsfake.New())

	if err := stores.hookWithRetry(nil, "gt-test123", "gastown/polecats/toast", hookDir, nil); err != nil {
		t.Fatalf("hookBeadWithRetry: %v", err)
	}
	got, err := db.Show("gt-test123")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "hooked" || got.Assignee != "gastown/polecats/toast" {
		t.Fatalf("hooked bead = status %q assignee %q", got.Status, got.Assignee)
	}
}

// countingUpdates counts the Update calls that reach the wrapped store: each
// is one bd update, and one Dolt commit on a pinned store.
type countingUpdates struct {
	slingStore
	updates *[]beads.UpdateOptions
}

func (c countingUpdates) Update(id string, opts beads.UpdateOptions) error {
	*c.updates = append(*c.updates, opts)
	return c.slingStore.Update(id, opts)
}

// TestHookWithRetryBatchesFieldsWithTheHook: the hook and the attachment
// fields (dispatcher, attached molecule, formula) land in one bd update, so a
// sling costs one Dolt commit for them, and the read-back still sees the hook.
func TestHookWithRetryBatchesFieldsWithTheHook(t *testing.T) {
	t.Parallel()
	hookDir := t.TempDir()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-test123", Title: "t", Status: "open", Description: "Goal: do it"})
	var updates []beads.UpdateOptions
	stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
	verified := 0
	verify := func(id string) (*beadInfo, error) {
		verified++
		issue, err := db.Show(id)
		if err != nil {
			return nil, err
		}
		return beadInfoOf(issue), nil
	}

	fields := beadFieldUpdates{
		Dispatcher:       "daemon/spec-dispatch",
		AttachedMolecule: "gt-wisp-abc",
		AttachedFormula:  "mol-polecat-work",
	}
	if err := stores.hookWithRetry(verify, "gt-test123", "gastown/polecats/toast", hookDir, &fields); err != nil {
		t.Fatalf("hookWithRetry: %v", err)
	}

	if len(updates) != 1 {
		t.Fatalf("%d bd updates, want 1 for the hook and the fields together", len(updates))
	}
	if u := updates[0]; u.Status == nil || *u.Status != "hooked" || u.Assignee == nil || u.Description == nil {
		t.Fatalf("update = %+v, want status, assignee and description", u)
	}
	if verified != 1 {
		t.Errorf("hook read back %d times, want 1", verified)
	}
	got, err := db.Show("gt-test123")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "hooked" || got.Assignee != "gastown/polecats/toast" {
		t.Errorf("hooked bead = status %q assignee %q", got.Status, got.Assignee)
	}
	af := beads.ParseAttachmentFields(got)
	if af == nil || af.AttachedMolecule != "gt-wisp-abc" || af.AttachedFormula != "mol-polecat-work" || af.DispatchedBy != "daemon/spec-dispatch" {
		t.Errorf("attachment fields = %+v", af)
	}
	if !strings.Contains(got.Description, "Goal: do it") {
		t.Errorf("description lost its body: %q", got.Description)
	}
}

// TestHookWithRetryWithoutFieldsLeavesTheDescription: a hook given no fields
// (raw metadata already stored, or a wisp) writes status and assignee alone.
func TestHookWithRetryWithoutFieldsLeavesTheDescription(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-test123", Title: "t", Status: "open"})
	var updates []beads.UpdateOptions
	stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
	if err := stores.hookWithRetry(nil, "gt-test123", "gastown/polecats/toast", t.TempDir(), nil); err != nil {
		t.Fatalf("hookWithRetry: %v", err)
	}
	if len(updates) != 1 || updates[0].Description != nil {
		t.Fatalf("updates = %+v, want one without a description", updates)
	}
}

func TestBuildSlingFieldUpdates(t *testing.T) {
	t.Parallel()
	got := buildSlingFieldUpdates(
		"gastown/crew/operator",
		"review this",
		[]string{"feature=test"},
		"gt-wisp-test",
		"mol-polecat-work",
		false,
		false,
		"ralph",
		"feature=test",
	)

	if got.Dispatcher != "gastown/crew/operator" || got.Args != "review this" {
		t.Fatalf("updates = %+v", got)
	}
	if got.AttachedMolecule != "gt-wisp-test" || got.AttachedFormula != "mol-polecat-work" {
		t.Fatalf("updates = %+v", got)
	}
	if got.Mode == nil || *got.Mode != "ralph" {
		t.Fatalf("Mode = %v, want ralph", got.Mode)
	}
}

// TestStoreFieldsInBeadWritesNoConvoyFields: a sling writes no convoy
// membership onto the bead (gt-gzhin.4).
func TestStoreFieldsInBeadWritesNoConvoyFields(t *testing.T) {
	t.Parallel()
	text := applyBeadFieldUpdates(&beads.Issue{}, beadFieldUpdates{
		Dispatcher: "gastown/crew/operator",
		NoMerge:    true,
	})

	for _, unwanted := range []string{"convoy_id:", "merge_strategy:", "convoy_owned:"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("unexpected %s in description:\n%s", unwanted, text)
		}
	}
}

func TestBeadFieldModeUpdateCanClearStaleRalphMode(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{Description: "attached_formula: mol-polecat-work\nmode: ralph"}
	fields := beads.ParseAttachmentFields(issue)
	if fields == nil {
		t.Fatal("expected attachment fields")
	}
	mode := ""
	updates := beadFieldUpdates{Mode: &mode}
	if updates.Mode != nil {
		fields.Mode = *updates.Mode
	}
	desc := beads.SetAttachmentFields(issue, fields)
	if strings.Contains(desc, "mode: ralph") || strings.Contains(desc, "mode:") {
		t.Fatalf("expected stale ralph mode to be cleared, got:\n%s", desc)
	}
	if !strings.Contains(desc, "attached_formula: mol-polecat-work") {
		t.Fatalf("expected unrelated attachment fields preserved, got:\n%s", desc)
	}
}

// TestStoreFieldsInBeadFormulaSetsAttachedAt: attaching a formula stamps
// attached_at.
func TestStoreFieldsInBeadFormulaSetsAttachedAt(t *testing.T) {
	t.Parallel()
	body := applyBeadFieldUpdates(&beads.Issue{}, beadFieldUpdates{
		AttachedFormula: "mol-dog-reaper",
	})

	fields := beads.ParseAttachmentFields(&beads.Issue{Description: body})
	if fields == nil || fields.AttachedFormula != "mol-dog-reaper" || fields.AttachedAt == "" {
		t.Fatalf("formula attachment fields = %#v, want formula and attached_at", fields)
	}
	if _, err := time.Parse(time.RFC3339Nano, fields.AttachedAt); err != nil {
		t.Fatalf("attached_at %q is not RFC3339Nano: %v", fields.AttachedAt, err)
	}
}

// TestStoreFieldsInBeadRawReviewRefreshesAttachedAt: re-slinging raw review
// work refreshes a stale attached_at.
func TestStoreFieldsInBeadRawReviewRefreshesAttachedAt(t *testing.T) {
	t.Parallel()
	stale := "2026-06-30T12:00:00Z"
	issue := &beads.Issue{Description: "attached_at: " + stale + "\nno_merge: true\nreview_only: true\n"}

	body := applyBeadFieldUpdates(issue, beadFieldUpdates{
		NoMerge:    true,
		ReviewOnly: true,
	})

	fields := beads.ParseAttachmentFields(&beads.Issue{Description: body})
	if fields == nil || !fields.NoMerge || !fields.ReviewOnly {
		t.Fatalf("raw review fields = %#v", fields)
	}
	if fields.AttachedAt == "" || fields.AttachedAt == stale {
		t.Fatalf("attached_at = %q, want refreshed from %q", fields.AttachedAt, stale)
	}
	if _, err := time.Parse(time.RFC3339Nano, fields.AttachedAt); err != nil {
		t.Fatalf("attached_at %q is not RFC3339Nano: %v", fields.AttachedAt, err)
	}
}

// TestResolveTargetSelfSlingByPane verifies that a named target resolving to the
// caller's own tmux pane sets IsSelfSling=true (GH#3839). Without this, gt sling
// deacon (from the deacon itself) injects the ack prompt into the running agent's
// pane, wedging it mid-command.
func TestResolveTargetSelfSlingByPane(t *testing.T) {
	t.Parallel()
	const callerPane = "%42"
	for _, tt := range []struct {
		name       string
		targetPane string
		want       bool
	}{
		{"named_target_same_pane_is_self_sling", callerPane, true},
		{"named_target_different_pane_is_not_self_sling", "%99", false},
		{"empty_pane_is_not_self_sling", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.env["TMUX_PANE"] = callerPane
			h.run.resolveAgent = func(string) (string, string, string, error) {
				return "deacon/", tt.targetPane, "/home/deacon", nil
			}

			result, err := h.run.resolveSlingTarget("deacon", ResolveTargetOptions{})
			if err != nil {
				t.Fatalf("resolveTarget: %v", err)
			}
			if result.IsSelfSling != tt.want {
				t.Errorf("IsSelfSling = %v, want %v (target pane %q, caller pane %q)", result.IsSelfSling, tt.want, tt.targetPane, callerPane)
			}
		})
	}
}
