package sling

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// noWispDeps is a dispatch whose formula step returns res and instErr; hooked
// and stored capture what the hook and store writes received.
func noWispDeps(res *FormulaResult, instErr error, hooked **FieldUpdates, stored *bool) *Deps {
	return &Deps{
		Out:             io.Discard,
		LockBead:        func(string, string) (func(), error) { return func() {}, nil },
		BeadInfoInTown:  func(string, string) (*Bead, error) { return &Bead{Status: "open"}, nil },
		Actor:           func(Options) string { return "daemon/spec-dispatch" },
		Requester:       func() string { return "daemon/spec-dispatch" },
		CheckDuplicates: func(string, string, *Bead) (*Duplicate, []DuplicateMatch, error) { return nil, nil, nil },
		SpawnPolecat: func(string, SpawnOptions) (*Spawn, error) {
			return &Spawn{RigName: "gastown", PolecatName: "onyx"}, nil
		},
		AgentDead:          func(string) bool { return false },
		SurvivingWorkGuard: func(string, string, string) error { return nil },
		CollectMolecules:   func(*Bead, string, string) ([]string, error) { return nil, nil },
		RigCommandVars:     func(string, string) []string { return nil },
		PriorAttempt:       func(string, string) []string { return nil },
		Cook:               func(string, string, string) error { return nil },
		InstantiateFormula: func(context.Context, string, string, string, string, string, []string) (*FormulaResult, error) {
			return res, instErr
		},
		LockAssignee:       func(string, string) (func(), error) { return func() {}, nil },
		WorktreeBranch:     func(string) (string, error) { return "main", nil },
		HookDir:            func(string, string, string) string { return "/town/hook" },
		Hook:               func(_, _, _, _ string, f *FieldUpdates, _ *string) error { *hooked = f; return nil },
		StoreFields:        func(string, string, FieldUpdates) error { *stored = true; return nil },
		RecordReassignment: func(string, string, string, string, string) {},
		ClearOrphanLabels:  func(string, string, string) {},
		NoteDispatched:     func(string, *Duplicate) {},
		LogFeed:            func(string, string, map[string]interface{}) error { return nil },
		RollbackArtifacts:  func(*Spawn, string, string, string) {},
		RestoreRawFields:   func(string, string, string, *Bead) {},
		ReleaseSeat:        func(*Spawn) {},
		StartSession:       func(*Spawn) (string, error) { return "%1", nil },
	}
}

// TestRunNoWisp: whether the formula applied, not whether it poured a molecule,
// decides if the bead keeps its formula name. A tracker rig pours none and still
// needs the name and vars for its checklist; a failed best-effort clears them.
func TestRunNoWisp(t *testing.T) {
	t.Parallel()
	vars := []string{"issue=gt-nowisp", "base_branch=main"}
	tests := []struct {
		name, wantMolecule, wantFormula string
		result                          *FormulaResult
		instErr                         error
		noMerge, wantClear              bool
		wantVars                        []string
	}{
		{name: "success with a wisp", result: &FormulaResult{BeadToHook: "gt-nowisp", WispRootID: "wisp-1", FormulaVars: vars},
			wantMolecule: "wisp-1", wantFormula: "mol-polecat-work", wantVars: vars},
		{name: "success without a wisp", result: &FormulaResult{BeadToHook: "gt-nowisp", FormulaVars: vars}, wantFormula: "mol-polecat-work", wantVars: vars},
		{name: "success without a wisp under no-merge", result: &FormulaResult{BeadToHook: "gt-nowisp", FormulaVars: vars}, noMerge: true, wantFormula: "mol-polecat-work", wantVars: vars},
		{name: "best-effort failure clears", instErr: errors.New("required var missing"), wantClear: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var hooked *FieldUpdates
			var stored bool
			deps := noWispDeps(tt.result, tt.instErr, &hooked, &stored)
			opts := Options{BeadID: "gt-nowisp", TownRoot: "/town", Agent: "deepseek-flash", FormulaName: "mol-polecat-work", NoMerge: tt.noMerge}
			if _, err := Run(context.Background(), deps, opts); err != nil {
				t.Fatalf("dispatch failed: %v", err)
			}
			if hooked == nil {
				t.Fatal("the hook write carried no attachment fields")
			}
			if stored {
				t.Error("fields were stored ahead of the hook write, want them to ride it")
			}
			if hooked.AttachedMolecule != tt.wantMolecule || hooked.AttachedFormula != tt.wantFormula || hooked.ClearAttachment != tt.wantClear || (hooked.AttachedAt != "") != (tt.wantFormula != "") {
				t.Errorf("attachment = molecule %q formula %q clear %v at %q, want %q %q %v", hooked.AttachedMolecule, hooked.AttachedFormula, hooked.ClearAttachment, hooked.AttachedAt, tt.wantMolecule, tt.wantFormula, tt.wantClear)
			}
			if !reflect.DeepEqual(hooked.Vars, tt.wantVars) || hooked.FormulaVars != strings.Join(tt.wantVars, "\n") {
				t.Errorf("Vars = %v, FormulaVars = %q, want %v", hooked.Vars, hooked.FormulaVars, tt.wantVars)
			}
		})
	}
}
