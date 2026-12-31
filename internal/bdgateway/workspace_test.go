package bdgateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// testWorkspaceFiles is a valid document's files: the town's routes, one rig's
// redirect, and the rig's own workspace files, laid out as the workspace proof
// (workspace_proof_integration_test.go) shows a real bd reading. season varies
// every content, so a push of another season differs byte for byte.
func testWorkspaceFiles(season string) map[string]string {
	return map[string]string{
		".beads/routes.jsonl":                  fmt.Sprintf(`{"path":".","prefix":"hq-"%s}`+"\n", ""),
		"gt/.beads/redirect":                   "/ws/gt/mayor/rig/.beads\n",
		"gt/mayor/rig/.beads/metadata.json":    fmt.Sprintf(`{"database":"dolt","backend":"dolt","dolt_mode":"server","dolt_database":"gt","season":%q}`+"\n", season),
		"gt/mayor/rig/.beads/config.yaml":      fmt.Sprintf("issue-prefix: \"gt-\"\nseason: %s\n", season),
		"gt/mayor/rig/.beads/dolt-server.port": "3307",
	}
}

// overTotalCapFiles is a valid document's files whose total is over
// MaxWorkspaceTotalBytes while every file is under its own cap: a town formula
// at the per-file cap for each file, one more file than the total holds.
func overTotalCapFiles(season string) map[string]string {
	files := testWorkspaceFiles(season)
	n := MaxWorkspaceTotalBytes/MaxWorkspaceFileBytes + 1
	for i := 0; i < n; i++ {
		files[fmt.Sprintf(".beads/formulas/bulk-%02d.formula.toml", i)] = strings.Repeat("x", MaxWorkspaceFileBytes)
	}
	return files
}

// openTestStore opens a store whose root is a fresh directory under the test's
// temp dir, and returns it with that root.
func openTestStore(t *testing.T) (*WorkspaceStore, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "ws")
	s, err := openWorkspaceStore(root, testLockedFS())
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	return s, root
}

// pushWorkspace pushes files as a valid document and returns the manifest.
func pushWorkspace(t *testing.T, s *WorkspaceStore, files map[string]string) string {
	t.Helper()
	manifest, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files})
	if err != nil {
		t.Fatalf("pushing the workspace: %v", err)
	}
	return manifest
}

// lostLiveTree drives a push that fails both to publish its tree and to restore
// the previous one. It returns the store with the previous tree beside an absent
// root, the root path, and the previous tree's manifest and contents.
func lostLiveTree(t *testing.T) (*WorkspaceStore, string, string, map[string]string) {
	t.Helper()
	s, root := openTestStore(t)
	before := pushWorkspace(t, s, testWorkspaceFiles("one"))
	beforeTree := readWorkspace(t, root)
	calls := 0
	s.fs.rename = func(oldpath, newpath string) error {
		calls++
		if calls >= 2 { // publishing fails, and so does moving the old tree back
			return errors.New("rename refused")
		}
		return os.Rename(oldpath, newpath)
	}
	second := testWorkspaceFiles("two")
	if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(second), Files: second}); !errors.Is(err, ErrWorkspaceLiveTreeLost) {
		t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceLiveTreeLost)
	}
	s.fs.rename = os.Rename
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the lost-tree state still has a tree at the root: %v", err)
	}
	return s, root, before, beforeTree
}

// readWorkspace reads the live tree at root into the document's shape.
func readWorkspace(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(content)
		return nil
	})
	if err != nil {
		t.Fatalf("reading the workspace tree: %v", err)
	}
	return files
}

// siblingNames returns the names of the entries beside the live tree, which a
// push must never leave half-written or accumulating without bound.
func siblingNames(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(root))
	if err != nil {
		t.Fatalf("reading the store directory: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Name() != filepath.Base(root) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// TestWorkspaceValidation drives every refusal a push makes and checks that a
// refused document leaves the live tree and its manifest exactly as they were.
func TestWorkspaceValidation(t *testing.T) {
	t.Parallel()
	base := testWorkspaceFiles("one")
	cases := []struct {
		name     string
		files    func() map[string]string
		manifest func(files map[string]string) string // nil: the files' own hash
		want     error
	}{
		{
			name: "a path that climbs out of the tree",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/../evil/.beads/metadata.json"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a path that starts with a parent",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["../evil/.beads/metadata.json"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "an absolute path",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["/ws/gt/.beads/redirect"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a backslash path",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[`gt\mayor\rig\.beads\metadata.json`] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a path with a NUL byte",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/.beads/metadata\x00.json"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "an empty path",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[""] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a double slash",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt//.beads/redirect"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a dot component",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/./.beads/redirect"] = "x"
				return files
			},
			want: ErrWorkspacePath,
		},
		{
			name: "a file name the gateway does not serve",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/.beads/README"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			// bd's runtime files are admitted by the live-tree walk only: an
			// unknown name directly beside the town's .beads files is refused
			// from a push like any other.
			name: "an unknown name beside the town's .beads files",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[".beads/other.txt"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a workspace file outside a .beads directory",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/metadata.json"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a town formula with another extension",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[".beads/formulas/x.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a town formula one level too deep",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[".beads/formulas/a/x.formula.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a town formula with no name",
			files: func() map[string]string {
				files := maps.Clone(base)
				files[".beads/formulas/.formula.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a rig formula with another extension",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/.beads/formulas/x.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a rig formula one level too deep",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/.beads/formulas/a/x.formula.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a formula under a rig's own formulas directory, not its beads directory",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/formulas/x.formula.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			// A rig's own beads tree lives deeper down the redirect path; the copy
			// is only at `<rig>/.beads/formulas`, so the deeper shape is no formula.
			name: "a formula under a rig's redirected beads directory",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/mayor/rig/.beads/formulas/x.formula.toml"] = "x"
				return files
			},
			want: ErrWorkspaceFileName,
		},
		{
			name: "a file over the per-file cap",
			files: func() map[string]string {
				files := maps.Clone(base)
				files["gt/mayor/rig/.beads/metadata.json"] = strings.Repeat("x", MaxWorkspaceFileBytes+1)
				return files
			},
			want: ErrWorkspaceFileTooLarge,
		},
		{
			name: "a document over the total cap",
			files: func() map[string]string {
				return overTotalCapFiles("one")
			},
			want: ErrWorkspaceTooLarge,
		},
		{
			name:  "a document with no files",
			files: func() map[string]string { return map[string]string{} },
			want:  ErrWorkspaceNoFiles,
		},
		{
			name:     "a manifest that does not match the files",
			files:    func() map[string]string { return maps.Clone(base) },
			manifest: func(map[string]string) string { return "00" },
			want:     ErrWorkspaceManifestMismatch,
		},
		{
			name:     "a document with no manifest",
			files:    func() map[string]string { return maps.Clone(base) },
			manifest: func(map[string]string) string { return "" },
			want:     ErrWorkspaceManifestMismatch,
		},
		{
			name: "a path that collides with a file in the same document",
			files: func() map[string]string {
				files := maps.Clone(base)
				// base holds gt/.beads/redirect as a file; this path needs it to
				// be a directory, which no tree can be both of.
				files["gt/.beads/redirect/.beads/config.yaml"] = "x"
				return files
			},
			want: ErrWorkspacePathCollision,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, root := openTestStore(t)
			before := pushWorkspace(t, s, base)
			beforeTree := readWorkspace(t, root)

			files := tc.files()
			doc := WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files}
			if tc.manifest != nil {
				doc.ManifestSHA = tc.manifest(files)
			}
			if _, err := s.Put(doc); !errors.Is(err, tc.want) {
				t.Fatalf("Put error = %v, want %v", err, tc.want)
			}

			if after := readWorkspace(t, root); !maps.Equal(beforeTree, after) {
				t.Errorf("a refused push changed the live tree:\nbefore: %v\nafter:  %v", beforeTree, after)
			}
			if after := s.Manifest(); after != before {
				t.Errorf("manifest after a refused push = %s, want %s", after, before)
			}
		})
	}

	// A refused file name is quoted in the error, so an overlong one is
	// shortened rather than echoed whole.
	t.Run("an overlong file name is shortened in the error", func(t *testing.T) {
		s, _ := openTestStore(t)
		files := maps.Clone(base)
		files["gt/.beads/"+strings.Repeat("x", 4096)] = "x"
		_, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files})
		if !errors.Is(err, ErrWorkspaceFileName) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceFileName)
		}
		if len(err.Error()) > 256 {
			t.Errorf("the refusal echoed %d bytes of the caller's name", len(err.Error()))
		}
	})
}

// TestWorkspaceRuntimeFilePushRefused: a document that names a file bd writes
// into a live workspace is refused, whatever its place. The runtime names are
// for the live-tree walk only; the pushed tree holds the files the town builder
// reads.
func TestWorkspaceRuntimeFilePushRefused(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"gt/mayor/rig/.beads.gate.lock",
		"gt/mayor/rig/.beads/.local_version",
		"gt/mayor/rig/.beads/last-touched",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			files := testWorkspaceFiles("runtime")
			files[path] = "x"
			s, _ := openTestStore(t)
			_, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files})
			if !errors.Is(err, ErrWorkspaceFileName) {
				t.Fatalf("Put with %q error = %v, want %v", path, err, ErrWorkspaceFileName)
			}
		})
	}
}

// TestWorkspaceAcceptsTownFormulas: the gateway stores a town formula pushed at
// `.beads/formulas/<name>.formula.toml`, serves it from the live tree, and reads
// it back on Open, so a bd cooking through the gateway finds it.
func TestWorkspaceAcceptsTownFormulas(t *testing.T) {
	t.Parallel()
	s, root := openTestStore(t)
	files := testWorkspaceFiles("one")
	files[".beads/formulas/mol-sample.formula.toml"] = "formula = \"mol-sample\"\ntype = \"workflow\"\n"
	manifest := WorkspaceManifest(files)
	encoded, err := json.Marshal(files)
	if err != nil {
		t.Fatalf("encoding the files: %v", err)
	}
	body := fmt.Sprintf(`{"manifest_sha":%q,"files":%s}`, manifest, encoded)

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("a push carrying a formula answered %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(WorkspaceHashHeader); got != manifest {
		t.Errorf("header = %q, want the pushed hash %q", got, manifest)
	}
	if got := readWorkspace(t, root); !maps.Equal(files, got) {
		t.Errorf("the live tree = %v, want the pushed files %v", got, files)
	}
	// A restart reads the tree back through the same path rules, so a path the
	// store accepted must also be one it can serve after Open.
	reopened, err := openWorkspaceStore(root, testLockedFS())
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	if got := reopened.Manifest(); got != manifest {
		t.Errorf("the reopened store's manifest = %s, want %s", got, manifest)
	}
}

// TestWorkspaceAcceptsRigFormulas: the gateway stores a town formula's copy under
// a registered rig at `<rig>/.beads/formulas/<name>.formula.toml`, serves it from
// the live tree, and reads it back on Open, so a rig-scoped bd cooking through
// the gateway finds it.
func TestWorkspaceAcceptsRigFormulas(t *testing.T) {
	t.Parallel()
	s, root := openTestStore(t)
	files := testWorkspaceFiles("one")
	files["gt/.beads/formulas/mol-sample.formula.toml"] = "formula = \"mol-sample\"\ntype = \"workflow\"\n"
	manifest := WorkspaceManifest(files)

	if _, err := s.Put(WorkspaceDocument{ManifestSHA: manifest, Files: files}); err != nil {
		t.Fatalf("a push carrying a rig formula was refused: %v", err)
	}
	if got := readWorkspace(t, root); !maps.Equal(files, got) {
		t.Errorf("the live tree = %v, want the pushed files %v", got, files)
	}
	// A restart reads the tree back through the same path rules, so a path the
	// store accepted must also be one it can serve after Open.
	reopened, err := openWorkspaceStore(root, testLockedFS())
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	if got := reopened.Manifest(); got != manifest {
		t.Errorf("the reopened store's manifest = %s, want %s", got, manifest)
	}
}

// TestWorkspaceRefusesATreeOverTheTotalCapWhole: a document over the total cap
// is refused with the named refusal before the store writes anything, so the
// gateway keeps serving the tree it had rather than a truncated one.
func TestWorkspaceRefusesATreeOverTheTotalCapWhole(t *testing.T) {
	t.Parallel()
	s, root := openTestStore(t)
	before := pushWorkspace(t, s, testWorkspaceFiles("one"))
	beforeTree := readWorkspace(t, root)

	files := overTotalCapFiles("two")
	if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files}); !errors.Is(err, ErrWorkspaceTooLarge) {
		t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceTooLarge)
	}
	if after := readWorkspace(t, root); !maps.Equal(beforeTree, after) {
		t.Errorf("a refused push changed the live tree:\nbefore: %v\nafter:  %v", beforeTree, after)
	}
	if after := s.Manifest(); after != before {
		t.Errorf("manifest after a refused push = %s, want %s", after, before)
	}
	if siblings := siblingNames(t, root); len(siblings) != 0 {
		t.Errorf("a refused push left %v beside the live tree", siblings)
	}
}

// TestWorkspaceDocumentAtTheTotalCapFitsTheDocumentCap: a document whose files
// total exactly the total cap, with every content byte the worst case for JSON
// escaping (0x01 encodes as six bytes, "\u0001"), still fits the document cap
// and the gateway accepts it, so a tree at the cap arrives whole rather than as
// a 413.
func TestWorkspaceDocumentAtTheTotalCapFitsTheDocumentCap(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	n := MaxWorkspaceTotalBytes / MaxWorkspaceFileBytes
	for i := 0; i < n; i++ {
		files[fmt.Sprintf(".beads/formulas/bulk-%02d.formula.toml", i)] = strings.Repeat("\x01", MaxWorkspaceFileBytes)
	}
	total := n * MaxWorkspaceFileBytes
	if total != MaxWorkspaceTotalBytes {
		t.Fatalf("the fixture totals %d bytes, want exactly the cap %d, so the caps are not multiples of the per-file cap", total, MaxWorkspaceTotalBytes)
	}
	doc := WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files}
	if _, err := validatedManifest(doc); err != nil {
		t.Fatalf("the gateway refuses a document at the total cap: %v", err)
	}
	// The pusher's encoding (GatewayPusher.Push), so the body is the one the
	// gateway's MaxBytesReader reads.
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encoding the document: %v", err)
	}
	if len(body) < 6*total {
		t.Fatalf("the body is %d bytes, not the worst case of six per byte (%d)", len(body), 6*total)
	}
	if len(body) > MaxWorkspaceDocumentBytes {
		t.Fatalf("a document at the total cap encodes to %d bytes, over the document cap %d", len(body), MaxWorkspaceDocumentBytes)
	}

	s, root := openTestStore(t)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("a push at the total cap answered %d: %s", rec.Code, rec.Body.String())
	}
	if got := len(readWorkspace(t, root)); got != n {
		t.Errorf("the live tree holds %d files, want the %d the push carried", got, n)
	}
}

// TestWorkspaceAtomicSwap checks that a push replaces the whole tree and that a
// failure part-way leaves the previous tree readable and served.
func TestWorkspaceAtomicSwap(t *testing.T) {
	t.Parallel()
	first := testWorkspaceFiles("one")

	t.Run("a push replaces the whole tree", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)

		second := testWorkspaceFiles("two")
		delete(second, "gt/mayor/rig/.beads/config.yaml") // a dropped file must vanish
		manifest := pushWorkspace(t, s, second)

		if got := readWorkspace(t, root); !maps.Equal(second, got) {
			t.Errorf("live tree = %v, want %v", got, second)
		}
		if s.Manifest() != manifest {
			t.Errorf("Manifest() = %s, want the push's %s", s.Manifest(), manifest)
		}
	})

	t.Run("a push sweeps the tree it replaced", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)
		pushWorkspace(t, s, testWorkspaceFiles("two"))
		pushWorkspace(t, s, testWorkspaceFiles("three"))

		if siblings := siblingNames(t, root); len(siblings) != 1 {
			t.Errorf("siblings after three pushes = %v, want only the one tree the last push replaced", siblings)
		}
	})

	t.Run("a write failure leaves the old tree", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		s.fs.writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a write failure = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after a write failure = %s, want %s", s.Manifest(), before)
		}
		if siblings := siblingNames(t, root); len(siblings) != 0 {
			t.Errorf("an abandoned temp tree survived the failure: %v", siblings)
		}
	})

	t.Run("a publish failure restores the old tree", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		calls := 0
		s.fs.rename = func(oldpath, newpath string) error {
			calls++
			if calls == 2 { // the root moved aside; publishing the new tree fails
				return errors.New("rename refused")
			}
			return os.Rename(oldpath, newpath)
		}

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a publish failure = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after a publish failure = %s, want %s", s.Manifest(), before)
		}
		if siblings := siblingNames(t, root); len(siblings) != 0 {
			t.Errorf("the failed push left %v beside the restored tree", siblings)
		}
	})

	t.Run("a temp tree that cannot be created is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		s.fs.mkdirTemp = func(string, string) (string, error) { return "", errors.New("no space left") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a temp-tree failure = %v, want %v", got, beforeTree)
		}
	})

	t.Run("a tree directory that cannot be created is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		s.fs.mkdirAll = func(string, os.FileMode) error { return errors.New("permission denied") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a directory failure = %v, want %v", got, beforeTree)
		}
	})

	t.Run("a failed cleanup is reported", func(t *testing.T) {
		s, _ := openTestStore(t)
		pushWorkspace(t, s, first)
		s.fs.writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
		s.fs.removeAll = func(string) error { return errors.New("permission denied") }

		_, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")})
		if !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if !strings.Contains(err.Error(), "removing the temp tree") {
			t.Errorf("error does not say the cleanup failed: %v", err)
		}
	})

	t.Run("a first push that cannot publish is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		s.fs.rename = func(string, string) error { return errors.New("rename refused") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(first), Files: first}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a failed first push left a tree at the root: %v", err)
		}
		if got, want := s.Manifest(), WorkspaceManifest(map[string]string{}); got != want {
			t.Errorf("manifest after a failed first push = %s, want the empty workspace's %s", got, want)
		}
		if siblings := siblingNames(t, root); len(siblings) != 0 {
			t.Errorf("an abandoned temp tree survived the failure: %v", siblings)
		}
	})

	t.Run("a live tree that cannot be read is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		lstat := s.fs.lstat
		calls := 0
		s.fs.lstat = func(p string) (os.FileInfo, error) {
			calls++
			if calls > 1 { // the recovery check reads the root first; swap's read fails
				return nil, errors.New("permission denied")
			}
			return lstat(p)
		}

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after an unreadable root = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after an unreadable root = %s, want %s", s.Manifest(), before)
		}
		if siblings := siblingNames(t, root); len(siblings) != 0 {
			t.Errorf("an abandoned temp tree survived the failure: %v", siblings)
		}
	})

	t.Run("a root the recovery check cannot read is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		s.fs.lstat = func(string) (os.FileInfo, error) { return nil, errors.New("permission denied") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceRoot)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after an uninspectable root = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after an uninspectable root = %s, want %s", s.Manifest(), before)
		}
	})

	t.Run("a sweep failure refuses the push", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)
		second := testWorkspaceFiles("two")
		before := pushWorkspace(t, s, second)
		beforeTree := readWorkspace(t, root)
		s.fs.removeAll = func(string) error { return errors.New("permission denied") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("three")), Files: testWorkspaceFiles("three")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a sweep failure = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after a sweep failure = %s, want %s", s.Manifest(), before)
		}
	})

	// The leftover's name comes from the store directory, so an overlong one is
	// shortened rather than echoed whole.
	t.Run("an overlong leftover name is shortened in the error", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), strings.Repeat("r", 200))
		s, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening the store: %v", err)
		}
		pushWorkspace(t, s, first)
		if err := os.WriteFile(root+".old", []byte("x"), 0o600); err != nil {
			t.Fatalf("writing the leftover: %v", err)
		}
		s.fs.removeAll = func(string) error { return errors.New("permission denied") }

		_, err = s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")})
		if !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if len(err.Error()) > 256 {
			t.Errorf("the refusal echoed %d bytes of an on-disk name", len(err.Error()))
		}
	})

	t.Run("a store directory that cannot be read is refused", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		s.fs.readDir = func(string) ([]os.DirEntry, error) { return nil, errors.New("permission denied") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after an unreadable store directory = %v, want %v", got, beforeTree)
		}
		if s.Manifest() != before {
			t.Errorf("manifest after an unreadable store directory = %s, want %s", s.Manifest(), before)
		}
	})

	t.Run("a failed restore leaves no live tree and says so", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)
		calls := 0
		s.fs.rename = func(oldpath, newpath string) error {
			calls++
			if calls >= 2 { // publishing fails, and so does moving the old tree back
				return errors.New("rename refused")
			}
			return os.Rename(oldpath, newpath)
		}

		_, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")})
		if !errors.Is(err, ErrWorkspaceSwap) || !errors.Is(err, ErrWorkspaceLiveTreeLost) {
			t.Fatalf("Put error = %v, want %v and %v", err, ErrWorkspaceSwap, ErrWorkspaceLiveTreeLost)
		}
		if !strings.Contains(err.Error(), "could not be restored") {
			t.Errorf("error does not say the restore failed: %v", err)
		}
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a failed restore left a tree at the root: %v", err)
		}
		wantEmpty := WorkspaceManifest(map[string]string{})
		if got := s.Manifest(); got != wantEmpty {
			t.Errorf("Manifest() = %s, want the empty workspace's %s", got, wantEmpty)
		}
		header := http.Header{}
		s.AddWorkspaceHeader(header)
		if got := header.Get(WorkspaceHashHeader); got != wantEmpty {
			t.Errorf("%s = %q, want the empty workspace's %q", WorkspaceHashHeader, got, wantEmpty)
		}

		// The tree the swap moved aside is the last published one, so a restart
		// serves it rather than the empty workspace.
		reopened, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("reopening after a failed restore: %v", err)
		}
		if got := reopened.Manifest(); got != before {
			t.Errorf("a reopened store reports %s, want the previous tree's %s", got, before)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after reopening = %v, want %v", got, beforeTree)
		}
	})

	t.Run("a crash between the renames keeps the previous tree", func(t *testing.T) {
		s, root := openTestStore(t)
		before := pushWorkspace(t, s, first)
		beforeTree := readWorkspace(t, root)

		// The process stopped after moving the live tree aside, before
		// publishing the new one, and left its temp tree behind.
		if err := os.Rename(root, root+".old"); err != nil {
			t.Fatalf("moving the live tree aside: %v", err)
		}
		leftover := filepath.Join(filepath.Dir(root), filepath.Base(root)+".new.1")
		if err := os.Mkdir(leftover, 0o700); err != nil {
			t.Fatalf("creating the leftover temp tree: %v", err)
		}

		reopened, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening after a crashed swap: %v", err)
		}
		if got := reopened.Manifest(); got != before {
			t.Errorf("a store opened after a crash reports %s, want the previous tree's %s", got, before)
		}
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a crash = %v, want %v", got, beforeTree)
		}

		second := testWorkspaceFiles("two")
		if got := pushWorkspace(t, reopened, second); got != WorkspaceManifest(second) {
			t.Errorf("the push after a crash returned %s, want %s", got, WorkspaceManifest(second))
		}
		if got := readWorkspace(t, root); !maps.Equal(second, got) {
			t.Errorf("live tree after the next push = %v, want %v", got, second)
		}
		if siblings := siblingNames(t, root); len(siblings) != 1 {
			t.Errorf("siblings after the push = %v, want only the tree it replaced", siblings)
		}
	})

	t.Run("a push in the lost-tree state keeps the previous tree when it fails", func(t *testing.T) {
		s, root, before, beforeTree := lostLiveTree(t)
		s.fs.writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("three")), Files: testWorkspaceFiles("three")}); !errors.Is(err, ErrWorkspaceSwap) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceSwap)
		}
		// The sweep must not remove the tree a failed restore left beside the
		// root: recovering it first is what keeps this push's failure from
		// discarding the only copy of the previous workspace.
		if got := readWorkspace(t, root); !maps.Equal(beforeTree, got) {
			t.Errorf("live tree after a failed push in the lost-tree state = %v, want %v", got, beforeTree)
		}
		if got := s.Manifest(); got != before {
			t.Errorf("Manifest() = %s, want the recovered tree's %s", got, before)
		}
	})

	t.Run("a push in the lost-tree state recovers the previous tree before replacing it", func(t *testing.T) {
		s, root, _, _ := lostLiveTree(t)
		second := testWorkspaceFiles("two")

		if got := pushWorkspace(t, s, second); got != WorkspaceManifest(second) {
			t.Errorf("Put returned %s, want %s", got, WorkspaceManifest(second))
		}
		if got := readWorkspace(t, root); !maps.Equal(second, got) {
			t.Errorf("live tree after the next push = %v, want %v", got, second)
		}
		if siblings := siblingNames(t, root); len(siblings) != 1 {
			t.Errorf("siblings after the push = %v, want only the tree it replaced", siblings)
		}
	})

	t.Run("a tree a swap moved aside that cannot be read refuses the push", func(t *testing.T) {
		s, root, _, _ := lostLiveTree(t)
		s.fs.readFile = func(string) ([]byte, error) { return nil, errors.New("permission denied") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceRoot)
		}
		// A tree the store cannot serve is refused where it lies, not published
		// at the root and not swept.
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused recovery published a tree at the root: %v", err)
		}
		if _, err := os.Stat(root + ".old"); err != nil {
			t.Errorf("a refused recovery removed the tree beside the root: %v", err)
		}
		if got, want := s.Manifest(), WorkspaceManifest(map[string]string{}); got != want {
			t.Errorf("Manifest() = %s, want the empty workspace's %s", got, want)
		}
	})

	t.Run("a tree a swap moved aside that cannot be restored is kept", func(t *testing.T) {
		s, root, _, _ := lostLiveTree(t)
		s.fs.rename = func(string, string) error { return errors.New("rename refused") }

		if _, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(testWorkspaceFiles("two")), Files: testWorkspaceFiles("two")}); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("Put error = %v, want %v", err, ErrWorkspaceRoot)
		}
		if _, err := os.Stat(root + ".old"); err != nil {
			t.Errorf("the push moved the recoverable tree: %v", err)
		}
	})

	t.Run("racing pushes leave one whole tree", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, first)
		docs := make([]map[string]string, 8)
		for i := range docs {
			docs[i] = testWorkspaceFiles(fmt.Sprintf("race-%d", i))
		}
		errs := make([]error, len(docs))
		var wg sync.WaitGroup
		for i, files := range docs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files})
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("racing push %d failed: %v", i, err)
			}
		}
		live := readWorkspace(t, root)
		matches := false
		for _, files := range append(docs, first) {
			if maps.Equal(files, live) {
				matches = true
				break
			}
		}
		if !matches {
			t.Errorf("the live tree is not any one push's tree: %v", live)
		}
		if s.Manifest() != WorkspaceManifest(live) {
			t.Errorf("manifest %s does not hash the live tree %s", s.Manifest(), WorkspaceManifest(live))
		}
	})
}

// TestWorkspacePresent is the readiness read another process makes: true only
// for a tree with files, false for one not pushed yet, and an error for a root
// that cannot be read, never a false that reads as "nothing pushed".
func TestWorkspacePresent(t *testing.T) {
	t.Parallel()
	t.Run("an empty root path", func(t *testing.T) {
		if _, err := WorkspacePresent(""); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf(`WorkspacePresent("") error = %v, want %v`, err, ErrWorkspaceRoot)
		}
	})
	t.Run("no tree pushed yet", func(t *testing.T) {
		present, err := WorkspacePresent(filepath.Join(t.TempDir(), "ws"))
		if err != nil || present {
			t.Fatalf("WorkspacePresent(missing root) = %v, %v, want false, nil", present, err)
		}
	})
	t.Run("a pushed tree", func(t *testing.T) {
		s, root := openTestStore(t)
		pushWorkspace(t, s, testWorkspaceFiles("one"))
		present, err := WorkspacePresent(root)
		if err != nil || !present {
			t.Fatalf("WorkspacePresent = %v, %v, want true, nil", present, err)
		}
	})
	// A live workspace bd has run in holds the lock and state files bd writes
	// itself. The readiness check must read it as ready, or the container
	// reports unhealthy while bd serves calls.
	t.Run("a tree holding bd's runtime files", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, ".beads/routes.jsonl", `{"path":".","prefix":"hq-"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/metadata.json", `{"dolt_database":"gt"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/.local_version", "6")
		writeFileIn(t, root, "gt/mayor/rig/.beads/last-touched", "2026-11-17T19:30:00Z")
		writeFileIn(t, root, "gt/mayor/rig/.beads.gate.lock", "")
		present, err := WorkspacePresent(root)
		if err != nil || !present {
			t.Fatalf("WorkspacePresent = %v, %v, want true, nil", present, err)
		}
	})
	// The runtime names are admitted only where bd writes them, and only as
	// regular files: every other shape stays refused, so the wider walk does
	// not admit a foreign tree.
	liveTree := func(t *testing.T) string {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, ".beads/routes.jsonl", `{"path":".","prefix":"hq-"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/metadata.json", `{"dolt_database":"gt"}`+"\n")
		return root
	}
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, root string)
	}{
		{
			name: "an unknown file name",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/.beads/README", "x")
			},
		},
		{
			name: "a symbolic link named .beads.gate.lock",
			build: func(t *testing.T, root string) {
				link := filepath.Join(root, "gt", "mayor", "rig", ".beads.gate.lock")
				if err := os.Symlink(filepath.Join(root, "gt", "mayor", "rig", ".beads", "metadata.json"), link); err != nil {
					t.Fatalf("creating the symlink: %v", err)
				}
			},
		},
		{
			// The files under the directory would pass the push rules, so only
			// the directory's own name is what makes the tree refused.
			name: "a directory named .beads.gate.lock",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/.beads.gate.lock/.beads/redirect", "x")
			},
		},
		{
			name: "a directory named last-touched",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/.beads/last-touched/.beads/redirect", "x")
			},
		},
		{
			// The same names away from the place bd writes them are still
			// directories, never runtime files: the walk refuses the directory
			// by its name instead of descending and admitting the files its
			// nested .beads makes legal.
			name: "a directory named .beads.gate.lock with no .beads directory beside it",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/.beads.gate.lock/.beads/redirect", "x")
			},
		},
		{
			name: "a directory named last-touched outside a .beads directory",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/last-touched/.beads/redirect", "x")
			},
		},
		{
			name: "a directory named .local_version outside a .beads directory",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/.local_version/.beads/redirect", "x")
			},
		},
		{
			name: "a .beads.gate.lock with no .beads directory beside it",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/.beads.gate.lock", "")
			},
		},
		{
			name: "a last-touched outside a .beads directory",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/mayor/rig/last-touched", "")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := liveTree(t)
			tc.build(t, root)
			if present, err := WorkspacePresent(root); !errors.Is(err, ErrWorkspaceRoot) {
				t.Fatalf("WorkspacePresent = %v, %v, want an error wrapping %v", present, err, ErrWorkspaceRoot)
			}
		})
	}
	t.Run("a root that cannot be read", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
			t.Fatalf("writing the root file: %v", err)
		}
		if _, err := WorkspacePresent(root); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("WorkspacePresent(file) error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})
}

// TestWorkspaceManifestHeader checks the manifest hash's two jobs: it follows
// the content exactly, and every answer names the live tree's hash.
func TestWorkspaceManifestHeader(t *testing.T) {
	t.Parallel()
	s, root := openTestStore(t)
	first := testWorkspaceFiles("one")
	want := WorkspaceManifest(first)
	if got := pushWorkspace(t, s, first); got != want {
		t.Fatalf("Put returned %s, want the hash of the files %s", got, want)
	}
	if got := s.Manifest(); got != want {
		t.Errorf("Manifest() = %s, want %s", got, want)
	}
	if got := WorkspaceManifest(nil); got == want {
		t.Errorf("an empty workspace hashes to the pushed tree's %s", got)
	}

	// The same content built in another map, in another insertion order, is the
	// same workspace.
	reordered := map[string]string{}
	for _, name := range []string{
		"gt/mayor/rig/.beads/dolt-server.port",
		"gt/mayor/rig/.beads/config.yaml",
		"gt/mayor/rig/.beads/metadata.json",
		"gt/.beads/redirect",
		".beads/routes.jsonl",
	} {
		reordered[name] = first[name]
	}
	if got := WorkspaceManifest(reordered); got != want {
		t.Errorf("the same files in another order hash to %s, want %s", got, want)
	}

	// A restart recomputes the live tree's hash from the tree itself.
	reopened, err := openWorkspaceStore(root, testLockedFS())
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	if got := reopened.Manifest(); got != want {
		t.Errorf("a reopened store reports %s, want %s", got, want)
	}

	changed := testWorkspaceFiles("two")
	if got := WorkspaceManifest(changed); got == want {
		t.Errorf("changed content kept the hash %s", got)
	}
	manifest := pushWorkspace(t, s, changed)
	if manifest == want {
		t.Errorf("the new push kept the old hash %s", manifest)
	}

	// The 200 body and the header both name the tree now served.
	if got := s.Manifest(); got != manifest {
		t.Fatalf("Manifest() = %s, want %s", got, manifest)
	}
	encoded, err := json.Marshal(changed)
	if err != nil {
		t.Fatalf("encoding the files: %v", err)
	}
	doc := fmt.Sprintf(`{"manifest_sha":%q,"files":%s}`, manifest, encoded)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(doc)))
	if rec.Code != http.StatusOK {
		t.Fatalf("re-pushing the same content answered %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(WorkspaceHashHeader); got != manifest {
		t.Errorf("%s = %q, want %q", WorkspaceHashHeader, got, manifest)
	}
	if !strings.Contains(rec.Body.String(), manifest) {
		t.Errorf("the 200 body does not name %s: %s", manifest, rec.Body.String())
	}
}

// TestWorkspaceHandler checks the HTTP answers around the store: the manifest
// header on success and on every refusal, the statuses a bad request gets, and
// that a store failure is never reported as a successful push.
func TestWorkspaceHandler(t *testing.T) {
	t.Parallel()
	body := func(t *testing.T, files map[string]string) string {
		t.Helper()
		encoded, err := json.Marshal(files)
		if err != nil {
			t.Fatalf("encoding the files: %v", err)
		}
		return fmt.Sprintf(`{"manifest_sha":%q,"files":%s}`, WorkspaceManifest(files), encoded)
	}
	push := func(t *testing.T, s *WorkspaceStore) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, testWorkspaceFiles("one")))))
		if rec.Code != http.StatusOK {
			t.Fatalf("a valid push answered %d: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(WorkspaceHashHeader); got != WorkspaceManifest(testWorkspaceFiles("one")) {
			t.Fatalf("a valid push answered with header %q, want the pushed hash", got)
		}
	}

	t.Run("a valid push answers with the manifest", func(t *testing.T) {
		s, _ := openTestStore(t)
		push(t, s)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, testWorkspaceFiles("two")))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		manifest := WorkspaceManifest(testWorkspaceFiles("two"))
		if got := rec.Header().Get(WorkspaceHashHeader); got != manifest {
			t.Errorf("header = %q, want %q", got, manifest)
		}
		if !strings.Contains(rec.Body.String(), manifest) {
			t.Errorf("body does not name %s: %s", manifest, rec.Body.String())
		}
	})

	t.Run("a refusal carries the unchanged manifest", func(t *testing.T) {
		s, _ := openTestStore(t)
		push(t, s)
		before := s.Manifest()
		files := maps.Clone(testWorkspaceFiles("one"))
		files["../evil/.beads/metadata.json"] = "x"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, files))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(WorkspaceHashHeader); got != before {
			t.Errorf("refusal header = %q, want the live hash %q", got, before)
		}
		if !strings.Contains(rec.Body.String(), "workspace_path_refused") {
			t.Errorf("body does not name the refusal code: %s", rec.Body.String())
		}
	})

	t.Run("a path collision is refused", func(t *testing.T) {
		s, _ := openTestStore(t)
		push(t, s)
		before := s.Manifest()
		files := maps.Clone(testWorkspaceFiles("one"))
		files["gt/.beads/redirect/.beads/config.yaml"] = "x"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, files))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "workspace_path_collision") {
			t.Errorf("body does not name the refusal code: %s", rec.Body.String())
		}
		if got := rec.Header().Get(WorkspaceHashHeader); got != before {
			t.Errorf("refusal header = %q, want the live hash %q", got, before)
		}
	})

	t.Run("a lost live tree answers with the empty workspace", func(t *testing.T) {
		s, _ := openTestStore(t)
		push(t, s)
		calls := 0
		s.fs.rename = func(oldpath, newpath string) error {
			calls++
			if calls >= 2 { // publishing fails, and so does moving the old tree back
				return errors.New("rename refused")
			}
			return os.Rename(oldpath, newpath)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, testWorkspaceFiles("two")))))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "workspace_live_tree_lost") {
			t.Errorf("body does not name the refusal code: %s", rec.Body.String())
		}
		if got, want := rec.Header().Get(WorkspaceHashHeader), WorkspaceManifest(map[string]string{}); got != want {
			t.Errorf("failure header = %q, want the empty workspace's %q", got, want)
		}
	})

	t.Run("a method other than PUT is refused", func(t *testing.T) {
		s, _ := openTestStore(t)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/workspace", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != http.MethodPut {
			t.Errorf("Allow = %q, want PUT", got)
		}
	})

	t.Run("a malformed body is refused", func(t *testing.T) {
		s, _ := openTestStore(t)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader("{")))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "workspace_document_malformed") {
			t.Errorf("body does not name the refusal code: %s", rec.Body.String())
		}
	})

	t.Run("a body over the document cap is refused", func(t *testing.T) {
		s, _ := openTestStore(t)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(strings.Repeat("x", MaxWorkspaceDocumentBytes+1))))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
	})

	t.Run("a store failure is not reported as a push", func(t *testing.T) {
		s, _ := openTestStore(t)
		push(t, s)
		before := s.Manifest()
		s.fs.rename = func(string, string) error { return errors.New("volume gone") }
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/workspace", strings.NewReader(body(t, testWorkspaceFiles("two")))))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "workspace_store_failed") {
			t.Errorf("body does not name the refusal code: %s", rec.Body.String())
		}
		if got := rec.Header().Get(WorkspaceHashHeader); got != before {
			t.Errorf("failure header = %q, want the live hash %q", got, before)
		}
	})
}

// TestOpenWorkspaceStore checks the tree the store takes ownership of: a
// missing root is empty, and a tree it would not have written is refused rather
// than hashed and served.
func TestOpenWorkspaceStore(t *testing.T) {
	t.Parallel()
	t.Run("a missing root is an empty workspace", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		s, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening a missing root: %v", err)
		}
		if got, want := s.Manifest(), WorkspaceManifest(map[string]string{}); got != want {
			t.Errorf("Manifest() = %s, want the empty tree's %s", got, want)
		}
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("opening created the root before any push: %v", err)
		}
	})

	// bd writes .local_version into a rig's .beads directory while the gateway
	// serves calls, so a tree the readiness check reads holds it. Opening that
	// tree must succeed, and the marker is served like any other workspace file.
	t.Run("a tree holding bd's version marker in a rig directory", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, ".beads/routes.jsonl", `{"path":".","prefix":"hq-"}`+"\n")
		writeFileIn(t, root, "gt/.beads/redirect", "/ws/gt/mayor/rig/.beads\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/metadata.json", `{"dolt_database":"gt"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/.local_version", "6")
		s, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening a tree with .local_version: %v", err)
		}
		want := WorkspaceManifest(readWorkspace(t, root))
		if got := s.Manifest(); got != want {
			t.Errorf("Manifest() = %s, want the tree's %s", got, want)
		}
	})

	// bd also writes its lock beside a .beads directory and a last-touched
	// stamp inside one. A gateway restarting over that live tree must open it,
	// not refuse the workspace it just served.
	t.Run("a tree holding bd's lock and state files", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, ".beads/routes.jsonl", `{"path":".","prefix":"hq-"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/metadata.json", `{"dolt_database":"gt"}`+"\n")
		writeFileIn(t, root, "gt/mayor/rig/.beads/last-touched", "2026-11-17T19:30:00Z")
		writeFileIn(t, root, "gt/mayor/rig/.beads.gate.lock", "")
		s, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening a tree with bd's lock and state files: %v", err)
		}
		want := WorkspaceManifest(readWorkspace(t, root))
		if got := s.Manifest(); got != want {
			t.Errorf("Manifest() = %s, want the tree's %s", got, want)
		}
	})

	t.Run("an empty root path", func(t *testing.T) {
		if _, err := openWorkspaceStore("", testLockedFS()); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf(`OpenWorkspaceStore("") error = %v, want %v`, err, ErrWorkspaceRoot)
		}
	})

	cases := []struct {
		name  string
		build func(t *testing.T, root string)
	}{
		{
			name: "a root that is a file",
			build: func(t *testing.T, root string) {
				if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
					t.Fatalf("writing the root file: %v", err)
				}
			},
		},
		{
			name: "a tree with a file the store does not serve",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/.beads/README", "x")
			},
		},
		{
			// Admitting bd's runtime files widens the live-tree name rule by
			// that closed set only: any other file under a .beads directory is
			// still refused.
			name: "a tree with an unknown file name under the town's .beads",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, ".beads/other.txt", "x")
			},
		},
		{
			name: "a tree with an oversized file",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/.beads/redirect", strings.Repeat("x", MaxWorkspaceFileBytes+1))
			},
		},
		{
			name: "a tree over the total cap",
			build: func(t *testing.T, root string) {
				writeOverTotalCapTree(t, root, "")
			},
		},
		{
			name: "a tree with a symlink",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/.beads/target", "x")
				if err := os.Symlink(filepath.Join(root, "gt/.beads/target"), filepath.Join(root, "gt/.beads/redirect")); err != nil {
					t.Fatalf("creating the symlink: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "ws")
			tc.build(t, root)
			if _, err := openWorkspaceStore(root, testLockedFS()); !errors.Is(err, ErrWorkspaceRoot) {
				t.Fatalf("OpenWorkspaceStore(%q) error = %v, want %v", root, err, ErrWorkspaceRoot)
			}
		})
	}

	// A name read from the tree reaches the error, so an overlong path is
	// shortened rather than echoed whole, as a pushed name is.
	longDir := strings.Repeat("d", 200)
	fill := func(n int) string { return strings.Repeat("x", n) }
	overlong := []struct {
		name  string
		build func(t *testing.T, root string)
	}{
		{
			name: "a non-regular file at an overlong path",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, longDir+"/.beads/redirect", "x")
				target := filepath.Join(root, longDir, ".beads", "redirect")
				if err := os.Remove(target); err != nil {
					t.Fatalf("removing the file: %v", err)
				}
				if err := os.Symlink("nowhere", target); err != nil {
					t.Fatalf("creating the symlink: %v", err)
				}
			},
		},
		{
			name: "an oversized file at an overlong path",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, longDir+"/mayor/rig/.beads/metadata.json", fill(MaxWorkspaceFileBytes+1))
			},
		},
		{
			name: "a tree over the total cap at an overlong path",
			build: func(t *testing.T, root string) {
				writeOverTotalCapTree(t, root, longDir)
			},
		},
	}
	for _, tc := range overlong {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "ws")
			tc.build(t, root)
			_, err := openWorkspaceStore(root, testLockedFS())
			if !errors.Is(err, ErrWorkspaceRoot) {
				t.Fatalf("OpenWorkspaceStore error = %v, want %v", err, ErrWorkspaceRoot)
			}
			if len(err.Error()) > 256 {
				t.Errorf("the refusal echoed %d bytes of an on-disk name", len(err.Error()))
			}
		})
	}

	t.Run("a root that cannot be read", func(t *testing.T) {
		fsys := testLockedFS()
		fsys.lstat = func(string) (os.FileInfo, error) { return nil, errors.New("permission denied") }
		if _, err := openWorkspaceStore(filepath.Join(t.TempDir(), "ws"), fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	// The recovery check reads the root first, so this fails the read that
	// readTree makes itself.
	t.Run("a root that becomes unreadable after the recovery check", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		fsys := testLockedFS()
		lstat := fsys.lstat
		calls := 0
		fsys.lstat = func(p string) (os.FileInfo, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("permission denied")
			}
			return lstat(p)
		}
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a tree file that cannot be read", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		fsys := testLockedFS()
		fsys.readFile = func(string) ([]byte, error) { return nil, errors.New("permission denied") }
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a tree directory that cannot be read", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		fsys := testLockedFS()
		fsys.readDir = func(string) ([]os.DirEntry, error) { return nil, errors.New("permission denied") }
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a nested tree directory that cannot be read", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		fsys := testLockedFS()
		readDir := fsys.readDir
		fsys.readDir = func(dir string) ([]os.DirEntry, error) {
			if dir != root {
				return nil, errors.New("permission denied")
			}
			return readDir(dir)
		}
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a tree a swap moved aside that cannot be inspected", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		fsys := testLockedFS()
		fsys.lstat = func(p string) (os.FileInfo, error) {
			if p == root {
				return nil, fs.ErrNotExist
			}
			return nil, errors.New("permission denied")
		}
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a swap-moved entry that is not a tree", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		if err := os.WriteFile(root+".old", []byte("x"), 0o600); err != nil {
			t.Fatalf("writing the moved-aside file: %v", err)
		}
		if _, err := openWorkspaceStore(root, testLockedFS()); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused recovery moved a foreign file to the root: %v", err)
		}
	})

	t.Run("a tree a swap moved aside that cannot be restored", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		if err := os.Rename(root, root+".old"); err != nil {
			t.Fatalf("moving the live tree aside: %v", err)
		}
		fsys := testLockedFS()
		fsys.rename = func(string, string) error { return errors.New("rename refused") }
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
	})

	t.Run("a tree a swap moved aside whose file cannot be read", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeFileIn(t, root, "gt/.beads/redirect", "x")
		if err := os.Rename(root, root+".old"); err != nil {
			t.Fatalf("moving the live tree aside: %v", err)
		}
		fsys := testLockedFS()
		fsys.readFile = func(string) ([]byte, error) { return nil, errors.New("permission denied") }
		if _, err := openWorkspaceStore(root, fsys); !errors.Is(err, ErrWorkspaceRoot) {
			t.Fatalf("error = %v, want %v", err, ErrWorkspaceRoot)
		}
		// The tree is checked before it is renamed, so a tree the store cannot
		// serve stays where the swap left it.
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused recovery moved the tree to the root: %v", err)
		}
	})
}

// TestWorkspaceLiveTreeEmptyDir holds the live tree to the rule that a nested
// directory with no entries is one bd or the executor made: the tree opens and
// is served as if the directory were not there, and the refusals around it stay.
func TestWorkspaceLiveTreeEmptyDir(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		".beads/routes.jsonl":               `{"path":".","prefix":"hq-"}` + "\n",
		"gt/.beads/redirect":                "/ws/gt/mayor/rig/.beads\n",
		"gt/mayor/rig/.beads/metadata.json": `{"dolt_database":"gt"}` + "\n",
	}
	writeTree := func(t *testing.T, root string) {
		t.Helper()
		for p, c := range files {
			writeFileIn(t, root, p, c)
		}
	}
	shapes := []struct {
		name string
		dirs []string
	}{
		{name: "one level deep", dirs: []string{"gt/empty"}},
		{name: "two levels deep", dirs: []string{"gt/mayor/rig/empty/deeper"}},
		{name: "a directory holding only empty directories", dirs: []string{"toolbox/mayor/rig"}},
	}
	for _, sh := range shapes {
		t.Run("an empty directory "+sh.name+" opens as the tree without it", func(t *testing.T) {
			withDir := filepath.Join(t.TempDir(), "ws")
			writeTree(t, withDir)
			for _, dir := range sh.dirs {
				if err := os.MkdirAll(filepath.Join(withDir, filepath.FromSlash(dir)), 0o700); err != nil {
					t.Fatalf("creating %s: %v", dir, err)
				}
			}
			plain := filepath.Join(t.TempDir(), "ws")
			writeTree(t, plain)
			got, err := openWorkspaceStore(withDir, testLockedFS())
			if err != nil {
				t.Fatalf("opening a tree with an empty directory: %v", err)
			}
			want, err := openWorkspaceStore(plain, testLockedFS())
			if err != nil {
				t.Fatalf("opening the tree without it: %v", err)
			}
			if got.Manifest() != want.Manifest() {
				t.Errorf("Manifest() = %s, want the tree without the directory's %s", got.Manifest(), want.Manifest())
			}
			gotFiles, err := got.readTree()
			if err != nil {
				t.Fatalf("reading the tree with an empty directory: %v", err)
			}
			wantFiles, err := want.readTree()
			if err != nil {
				t.Fatalf("reading the tree without it: %v", err)
			}
			if !reflect.DeepEqual(gotFiles, wantFiles) {
				t.Errorf("file map = %v, want %v", gotFiles, wantFiles)
			}
		})
	}

	// The daemon's drift probe compares the hash the gateway serves with the
	// hash of its own copy. An empty directory appearing or going must not move
	// the hash, so the probe does not push for it.
	t.Run("the drift hash does not move when an empty directory appears or goes", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "ws")
		writeTree(t, root)
		s, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("opening the tree: %v", err)
		}
		before := s.Manifest()
		empty := filepath.Join(root, "toolbox", "mayor", "rig")
		if err := os.MkdirAll(empty, 0o700); err != nil {
			t.Fatalf("creating the empty directory: %v", err)
		}
		if present, err := WorkspacePresent(root); err != nil || !present {
			t.Fatalf("WorkspacePresent with an empty directory = %v, %v; want true, nil", present, err)
		}
		appeared, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("reopening the tree with an empty directory: %v", err)
		}
		if got := appeared.Manifest(); got != before {
			t.Errorf("Manifest() with the directory = %s, want the drift-free %s", got, before)
		}
		if err := os.RemoveAll(filepath.Join(root, "toolbox")); err != nil {
			t.Fatalf("removing the empty directory: %v", err)
		}
		gone, err := openWorkspaceStore(root, testLockedFS())
		if err != nil {
			t.Fatalf("reopening the tree without the directory: %v", err)
		}
		if got := gone.Manifest(); got != before {
			t.Errorf("Manifest() after the directory goes = %s, want %s", got, before)
		}
	})

	// The empty directory is accepted only as an empty directory: beside it a
	// symlink, an oversized file or a non-regular file is still refused. Each
	// file sits at a name the live tree admits, so the refusal is the one named.
	// readTreeAt flattens the cause into the root's error, so the cause is
	// matched by its message.
	refused := []struct {
		name  string
		build func(t *testing.T, root string)
		cause error
	}{
		{
			name: "a symlink",
			build: func(t *testing.T, root string) {
				target := filepath.Join(root, "gt/mayor/rig/.beads/metadata.json")
				if err := os.Symlink(target, filepath.Join(root, "gt/mayor/rig/.beads/last-touched")); err != nil {
					t.Fatalf("creating the symlink: %v", err)
				}
			},
			cause: ErrWorkspacePath,
		},
		{
			name: "an oversized file",
			build: func(t *testing.T, root string) {
				writeFileIn(t, root, "gt/.beads/redirect", strings.Repeat("x", MaxWorkspaceFileBytes+1))
			},
			cause: ErrWorkspaceFileTooLarge,
		},
		{
			name: "a non-regular file",
			build: func(t *testing.T, root string) {
				if err := syscall.Mkfifo(filepath.Join(root, "gt/mayor/rig/.beads.gate.lock"), 0o600); err != nil {
					t.Fatalf("creating the fifo: %v", err)
				}
			},
			cause: ErrWorkspacePath,
		},
	}
	for _, tc := range refused {
		t.Run("a tree with an empty directory and "+tc.name+" is refused", func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "ws")
			writeTree(t, root)
			if err := os.MkdirAll(filepath.Join(root, "gt", "empty"), 0o700); err != nil {
				t.Fatalf("creating the empty directory: %v", err)
			}
			tc.build(t, root)
			_, err := openWorkspaceStore(root, testLockedFS())
			if !errors.Is(err, ErrWorkspaceRoot) || !strings.Contains(fmt.Sprint(err), tc.cause.Error()) {
				t.Fatalf("OpenWorkspaceStore(%q) error = %v, want a refusal of %q", root, err, tc.cause)
			}
		})
	}
}

// writeFileIn creates path under root and writes content to it.
func writeFileIn(t *testing.T, root, path, content string) {
	t.Helper()
	target := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(target), err)
	}
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatalf("writing %s: %v", target, err)
	}
}

// writeOverTotalCapTree writes a live tree whose files are over the total cap
// while each is under its own: town formulas at the per-file cap, one more than
// the total holds, under dir ("" is the tree's root, else dir is a rig).
func writeOverTotalCapTree(t *testing.T, root, dir string) {
	t.Helper()
	for i := 0; i < MaxWorkspaceTotalBytes/MaxWorkspaceFileBytes+1; i++ {
		rel := fmt.Sprintf(".beads/formulas/bulk-%02d.formula.toml", i)
		if dir != "" {
			rel = dir + "/" + rel
		}
		writeFileIn(t, root, rel, strings.Repeat("x", MaxWorkspaceFileBytes))
	}
}

// TestWorkspaceCrashStates is the one table of the states a crash leaves beside
// the live root. Each row sets a state up, pushes a document (valid or refused)
// and asserts three things together: a recoverable previous tree is live and
// readable afterwards even when the push is refused, a refused push never loses a
// tree that existed, and the sweep removes only leftovers.
func TestWorkspaceCrashStates(t *testing.T) {
	t.Parallel()
	valid := func() WorkspaceDocument {
		files := testWorkspaceFiles("next")
		return WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files}
	}
	refused := func() WorkspaceDocument {
		return WorkspaceDocument{ManifestSHA: "refused", Files: map[string]string{"not-served.txt": "x"}}
	}
	for _, tc := range []struct {
		name string
		// setup returns the store, its root and the tree that must be live after
		// the push, or nil when the push replaces it.
		setup     func(t *testing.T) (*WorkspaceStore, string, map[string]string)
		doc       func() WorkspaceDocument
		wantErr   bool
		wantAfter func(t *testing.T, root string, prev map[string]string)
	}{
		{
			name: "live and old: the old copy is a leftover and is swept",
			setup: func(t *testing.T) (*WorkspaceStore, string, map[string]string) {
				s, root := openTestStore(t)
				pushWorkspace(t, s, testWorkspaceFiles("one"))
				writeFileIn(t, filepath.Dir(root), filepath.Base(root)+".old/stale/file", "x")
				return s, root, nil
			},
			doc: valid,
			wantAfter: func(t *testing.T, root string, _ map[string]string) {
				if got := readWorkspace(t, root); !reflect.DeepEqual(got, testWorkspaceFiles("next")) {
					t.Errorf("the live tree is not the pushed one: %v", got)
				}
				wantOldIsPreviousTree(t, root)
			},
		},
		{
			name: "no live and old, push refused: the previous tree is restored",
			setup: func(t *testing.T) (*WorkspaceStore, string, map[string]string) {
				s, root, _, prev := lostLiveTree(t)
				return s, root, prev
			},
			doc:     refused,
			wantErr: true,
			wantAfter: func(t *testing.T, root string, prev map[string]string) {
				if got := readWorkspace(t, root); !reflect.DeepEqual(got, prev) {
					t.Errorf("the previous tree was not restored by the refused push: got %v", got)
				}
			},
		},
		{
			name: "no live and old, push valid: restored first, then replaced, nothing left over",
			setup: func(t *testing.T) (*WorkspaceStore, string, map[string]string) {
				s, root, _, _ := lostLiveTree(t)
				return s, root, nil
			},
			doc: valid,
			wantAfter: func(t *testing.T, root string, _ map[string]string) {
				if got := readWorkspace(t, root); !reflect.DeepEqual(got, testWorkspaceFiles("next")) {
					t.Errorf("the live tree is not the pushed one: %v", got)
				}
				wantOldIsPreviousTree(t, root)
			},
		},
		{
			name: "no live and no old, temp leftovers: nothing to recover, the push publishes",
			setup: func(t *testing.T) (*WorkspaceStore, string, map[string]string) {
				s, root := openTestStore(t)
				writeFileIn(t, filepath.Dir(root), filepath.Base(root)+".new.abc/x/file", "x")
				return s, root, nil
			},
			doc: valid,
			wantAfter: func(t *testing.T, root string, _ map[string]string) {
				if got := readWorkspace(t, root); !reflect.DeepEqual(got, testWorkspaceFiles("next")) {
					t.Errorf("the live tree is not the pushed one: %v", got)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, root, prev := tc.setup(t)
			_, err := s.Put(tc.doc())
			if (err != nil) != tc.wantErr {
				t.Fatalf("Put error = %v, want error: %v", err, tc.wantErr)
			}
			tc.wantAfter(t, root, prev)
		})
	}
}

// TestWorkspaceErrorsDoNotEchoOnDiskNames: an error from the disk names the path
// it failed on, which can be any length, and the store's error does not repeat it.
func TestWorkspaceErrorsDoNotEchoOnDiskNames(t *testing.T) {
	t.Parallel()
	s, _ := openTestStore(t)
	pushWorkspace(t, s, testWorkspaceFiles("one"))
	long := strings.Repeat("x", 500)
	s.fs.readDir = func(string) ([]os.DirEntry, error) {
		return nil, &fs.PathError{Op: "open", Path: long, Err: errors.New("denied")}
	}
	files := testWorkspaceFiles("two")
	_, err := s.Put(WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files})
	if err == nil {
		t.Fatal("Put succeeded although the store directory could not be read")
	}
	if strings.Contains(err.Error(), long) || len(err.Error()) > 300 {
		t.Errorf("the error echoes the on-disk name or is unbounded (%d bytes): %.200s", len(err.Error()), err)
	}
	if !strings.Contains(err.Error(), "denied") {
		t.Errorf("the error lost the cause: %v", err)
	}
}

// wantOldIsPreviousTree asserts what a successful push leaves beside the root:
// exactly the tree it replaced under the .old name, kept as the recovery copy
// until the next push, and no temp tree or stale copy.
func wantOldIsPreviousTree(t *testing.T, root string) {
	t.Helper()
	wantName := filepath.Base(root) + ".old"
	if names := siblingNames(t, root); !reflect.DeepEqual(names, []string{wantName}) {
		t.Fatalf("beside the root = %v, want only %s", names, wantName)
	}
	if got, want := readWorkspace(t, filepath.Join(filepath.Dir(root), wantName)), testWorkspaceFiles("one"); !reflect.DeepEqual(got, want) {
		t.Errorf("the .old copy is not the tree the push replaced: %v", got)
	}
}
