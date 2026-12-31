package land

import (
	"slices"
	"testing"
)

// TestHeldForgejoPaths checks held paths, paths that pass, and a mixed list
// whose held paths keep their order.
func TestHeldForgejoPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		paths []string
		want  []string
	}{
		{"gate workflow", []string{".forgejo/workflows/gate.yml"}, []string{".forgejo/workflows/gate.yml"}},
		{"post-land workflow", []string{".forgejo/workflows/post-land.yml"}, []string{".forgejo/workflows/post-land.yml"}},
		{"other workflow", []string{".forgejo/workflows/release/deploy.yml"}, []string{".forgejo/workflows/release/deploy.yml"}},
		{"local action", []string{".forgejo/actions/setup/action.yml"}, []string{".forgejo/actions/setup/action.yml"}},
		{"file directly under", []string{".forgejo/config.yml"}, []string{".forgejo/config.yml"}},
		{"directory itself", []string{".forgejo"}, []string{".forgejo"}},
		{"not held", []string{".forgejo-notes.md", "docs/.forgejo/workflows/x.yml", "internal/land/land.go"}, nil},
		{"empty", nil, nil},
		{"mixed", []string{
			"internal/land/land.go",
			".forgejo/workflows/post-land.yml",
			".forgejo-notes.md",
			".forgejo/actions/setup/action.yml",
			"docs/.forgejo/workflows/x.yml",
			".forgejo",
		}, []string{
			".forgejo/workflows/post-land.yml",
			".forgejo/actions/setup/action.yml",
			".forgejo",
		}},
	}
	for _, tc := range cases {
		if got := heldForgejoPaths(tc.paths); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: heldForgejoPaths(%d paths) = %q, want %q", tc.name, len(tc.paths), got, tc.want)
		}
	}
}

// TestOverseerOnlyPaths checks the true case, comment and blank lines, and
// every false case: empty paths, empty list, unlisted path, glob, list file.
func TestOverseerOnlyPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		paths []string
		list  string
		want  bool
	}{
		{"a listed path", []string{"eval/manifest.yaml"}, "eval/manifest.yaml\n", true},
		{"comments and blank lines skipped", []string{"eval/manifest.yaml", "eval/baseline.json"},
			"# the eval files the overseer confirms\n\neval/manifest.yaml\n  \n# baseline\neval/baseline.json\n", true},
		{"empty paths", nil, "eval/manifest.yaml\n", false},
		{"empty list", []string{"eval/manifest.yaml"}, "", false},
		{"one unlisted path", []string{"eval/manifest.yaml", "internal/land/land.go"}, "eval/manifest.yaml\n", false},
		{"the list file itself listed", []string{overseerPathsFile}, overseerPathsFile + "\n", false},
		{"the list file itself beside a listed path", []string{"eval/manifest.yaml", overseerPathsFile},
			"eval/manifest.yaml\n" + overseerPathsFile + "\n", false},
		{"a glob is not expanded", []string{"eval/manifest.yaml"}, "eval/*.yaml\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := overseerOnlyPaths(tc.paths, tc.list); got != tc.want {
				t.Fatalf("overseerOnlyPaths(%q, %q) = %v, want %v", tc.paths, tc.list, got, tc.want)
			}
		})
	}
}
