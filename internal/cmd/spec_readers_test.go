package cmd

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// grepTree is fakeRiskTree with a grep answer: GrepFilesAtRev returns grep's
// entry for rev:needles, and grepErr fails every grep.
type grepTree struct {
	fakeRiskTree
	grep    map[string][]string
	grepErr error
}

func (g grepTree) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if g.grepErr != nil {
		return nil, g.grepErr
	}
	return g.grep[rev+":"+strings.Join(needles, ",")], nil
}

// TestSpecTargetTreeReaders checks the ReadersOf binding: a tree read at origin/main
// greps that ref, a grep failure is an error and not an empty list, and a reader
// without GrepFilesAtRev leaves ReadersOf nil.
func TestSpecTargetTreeReaders(t *testing.T) {
	t.Parallel()
	refs := fakeTree{"origin/main": {".om.json", "internal/cmd/spec.go"}}
	// main:.om.json is a decoy a binding to the wrong ref would return.
	grep := map[string][]string{
		"origin/main:.om.json": {"internal/cmd/spec_readers_test.go"},
		"main:.om.json":        {"internal/cmd/wrong_ref_test.go"},
	}
	tests := []struct {
		name    string
		reader  treeReader
		path    string
		want    []string
		wantErr bool
		unbound bool
	}{
		{
			name:   "a tree at a ref answers the files its grep returns at that ref",
			reader: grepTree{fakeRiskTree: fakeRiskTree{fakeTree: refs}, grep: grep},
			path:   ".om.json",
			want:   []string{"internal/cmd/spec_readers_test.go"},
		},
		{
			name:   "a path the grep matches nothing for is an empty list and no error",
			reader: grepTree{fakeRiskTree: fakeRiskTree{fakeTree: refs}, grep: grep},
			path:   "docs/none.md",
		},
		{
			name:    "a failed grep is an error, never an empty list",
			reader:  grepTree{fakeRiskTree: fakeRiskTree{fakeTree: refs}, grep: grep, grepErr: errors.New("git: grep failed")},
			path:    ".om.json",
			wantErr: true,
		},
		{
			name:    "a reader without GrepFilesAtRev leaves ReadersOf nil",
			reader:  fakeRiskTree{fakeTree: refs},
			unbound: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := specTargetTree(rigAt(t), func(string) treeReader { return tc.reader })
			if target.Err != "" {
				t.Fatalf("target inventory: %s", target.Err)
			}
			if tc.unbound {
				if target.ReadersOf != nil {
					t.Fatal("ReadersOf is bound to a reader without GrepFilesAtRev; want nil")
				}
				return
			}
			if target.ReadersOf == nil {
				t.Fatal("ReadersOf is nil for a reader with GrepFilesAtRev; want bound")
			}
			got, err := target.ReadersOf(tc.path)
			if tc.wantErr {
				if err == nil || got != nil {
					t.Fatalf("ReadersOf(%q) = %q, %v; want no list and an error", tc.path, got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("ReadersOf(%q) = %q, %v; want %q and no error", tc.path, got, err, tc.want)
			}
		})
	}
}
