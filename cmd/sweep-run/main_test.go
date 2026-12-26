package main

import (
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

// TestDepsAreWired: every seam the command hands a run is set, and the
// environment it passes on is the one it was given, not the live process's.
func TestDepsAreWired(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/bin", "GT_SWEEP_RIG=gastown"}
	d := depsWith(env)
	if d.Clone == nil || d.Sweep == nil || d.WriteResult == nil {
		t.Errorf("a step seam is nil: clone %v, sweep %v, write %v", d.Clone != nil, d.Sweep != nil, d.WriteResult != nil)
	}
	if d.TreeHas == nil {
		t.Errorf("a sweep-choice seam is nil: treeHas %v", d.TreeHas != nil)
	}
	if d.MkdirTemp == nil || d.MkdirAll == nil || d.RemoveAll == nil || d.Lstat == nil || d.Now == nil {
		t.Errorf("a filesystem or clock seam is nil: mkdirTemp %v, mkdirAll %v, removeAll %v, lstat %v, now %v",
			d.MkdirTemp != nil, d.MkdirAll != nil, d.RemoveAll != nil, d.Lstat != nil, d.Now != nil)
	}
	if d.Trim == nil || d.Trim.Claim == nil || d.Trim.Remove == nil || d.Trim.Root != sweepCacheRoot || d.Trim.CapBytes != 10<<30 {
		t.Errorf("the cache trim is not the shared claim's: %+v, want root %s and cap %d", d.Trim, sweepCacheRoot, 10<<30)
	}
	if !slices.Equal(d.Environ, env) {
		t.Errorf("environment = %d entries, want the %d it was given", len(d.Environ), len(env))
	}
}

// TestDepsHasNoScriptSeam: a run starts only the tree's Go sweep, so Deps has no
// seam that runs a program the tree ships as a script.
func TestDepsHasNoScriptSeam(t *testing.T) {
	t.Parallel()
	if _, ok := reflect.TypeOf(Deps{}).FieldByName("RunScript"); ok {
		t.Error("Deps has a RunScript field, want none: the runner starts the tree's Go sweep only")
	}
}
