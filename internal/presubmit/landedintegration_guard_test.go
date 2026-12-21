package presubmit

import (
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// pgtestDirsMissing returns, sorted, the unlisted directories of tagged files
// that import pgtest. A file that does not parse is an error naming it.
func pgtestDirsMissing(files, listed map[string]string) ([]string, error) {
	missing := map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		src := []byte(files[p])
		parsed, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
		if err != nil {
			return nil, err
		}
		if _, ok := listed[path.Dir(p)]; ok || !IntegrationTagged(src) {
			continue
		}
		for _, imp := range parsed.Imports {
			if v, err := strconv.Unquote(imp.Path.Value); err == nil && v == "github.com/steveyegge/gastown/tracker/store/pgtest" {
				missing[path.Dir(p)] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(missing)), nil
}

func TestPgtestDirsMissing(t *testing.T) {
	t.Parallel()
	const dir, file = "tracker/store/e2e", "tracker/store/e2e/store_test.go"
	tagged := "//go:build integration\n\npackage e2e\n\nimport \"github.com/steveyegge/gastown/tracker/store/pgtest\"\n"
	tests := []struct {
		name    string
		files   map[string]string
		listed  map[string]string
		want    []string
		wantErr bool
	}{
		{name: "unlisted directory", files: map[string]string{file: tagged}, want: []string{dir}},
		{name: "listed directory", files: map[string]string{file: tagged}, listed: map[string]string{dir: "sweep"}},
		{name: "untagged file", files: map[string]string{file: "package e2e\n\nimport \"github.com/steveyegge/gastown/tracker/store/pgtest\"\n"}},
		{name: "no pgtest import", files: map[string]string{file: "//go:build integration\n\npackage e2e\n\nimport \"testing\"\n"}},
		{name: "repeated directory", files: map[string]string{file: tagged, dir + "/b_test.go": tagged}, want: []string{dir}},
		{name: "file that does not parse", files: map[string]string{file: "//go:build integration\n\npackage e2e\n\nimport (\n"}, wantErr: true},
	}
	for _, tt := range tests {
		got, err := pgtestDirsMissing(tt.files, tt.listed)
		if tt.wantErr != (err != nil) || !slices.Equal(got, tt.want) || (err != nil && !strings.Contains(err.Error(), file)) {
			t.Errorf("%s: got %q, %v; want %q, error %t naming %s", tt.name, got, err, tt.want, tt.wantErr, file)
		}
	}
}

// sweepOnlyProblems reads the root module's test files under internal, cmd and
// deploy from fsys and returns the lines TestEverySweepOnlyIntegrationDirIsListed
// reports. A nested module (a directory below a walked root with a go.mod) and
// testdata are not in the root build, so the walk skips them; a go.mod at a
// walked root does not skip it, and one that cannot be stat'ed does not skip its
// directory. A walk that reads no test file is a problem, not a pass.
func sweepOnlyProblems(fsys fs.FS, listed map[string]string) []string {
	files := map[string]string{}
	for _, top := range []string{"internal", "cmd", "deploy"} {
		err := fs.WalkDir(fsys, top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if _, statErr := fs.Stat(fsys, path.Join(p, "go.mod")); (statErr == nil && p != top) || d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, "_test.go") {
				return nil
			}
			src, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			files[p] = string(src)
			return nil
		})
		if err != nil {
			return []string{"walking " + top + ": " + err.Error()}
		}
	}
	if len(files) == 0 {
		return []string{"read no test file under internal, cmd or deploy"}
	}
	missing, err := pgtestDirsMissing(files, listed)
	if err != nil {
		return []string{"pgtestDirsMissing: " + err.Error()}
	}
	var problems []string
	for _, dir := range missing {
		problems = append(problems, dir+" has an integration-tagged test file that imports pgtest but is not in sweepOnlyIntegrationDirs")
	}
	return problems
}

// withRoots gives a case the cmd and deploy roots that the walk also reads, so
// the case's own files are its only input. Its files are not tests, so a case
// whose own test files are all skipped supplies an untagged test file itself.
func withRoots(fsys fstest.MapFS) fstest.MapFS {
	fsys["cmd/.keep"] = &fstest.MapFile{}
	fsys["deploy/.keep"] = &fstest.MapFile{}
	return fsys
}

func TestPgtestDirsMissingReportsEachDirectory(t *testing.T) {
	t.Parallel()
	const tagged = "//go:build integration\n\npackage e2e\n\nimport \"github.com/steveyegge/gastown/tracker/store/pgtest\"\n"
	const untagged = "package base\n"
	tests := []struct {
		name   string
		fsys   fstest.MapFS
		listed map[string]string
		want   []string // a substring each problem line holds, in order
	}{
		{name: "unlisted directory", fsys: fstest.MapFS{"internal/a/e2e/x_test.go": {Data: []byte(tagged)}}, want: []string{"internal/a/e2e has"}},
		{name: "listed directory", fsys: fstest.MapFS{"internal/a/e2e/x_test.go": {Data: []byte(tagged)}}, listed: map[string]string{"internal/a/e2e": "sweep"}},
		{name: "nested module", fsys: fstest.MapFS{"internal/a/go.mod": {Data: []byte("module a\n")}, "internal/a/x_test.go": {Data: []byte(tagged)}, "internal/base_test.go": {Data: []byte(untagged)}}},
		{name: "testdata", fsys: fstest.MapFS{"internal/a/testdata/x_test.go": {Data: []byte(tagged)}, "internal/base_test.go": {Data: []byte(untagged)}}},
		{name: "unparsable file", fsys: fstest.MapFS{"internal/a/x_test.go": {Data: []byte("//go:build integration\n\npackage e2e\n\nimport (\n")}}, want: []string{"pgtestDirsMissing: internal/a/x_test.go"}},
		{name: "go.mod at a walked root", fsys: fstest.MapFS{"internal/go.mod": {Data: []byte("module a\n")}, "internal/a/e2e/x_test.go": {Data: []byte(tagged)}}, want: []string{"internal/a/e2e has"}},
		{name: "no test file", fsys: fstest.MapFS{"internal/a/x.go": {}}, want: []string{"read no test file"}},
		{name: "missing root", fsys: fstest.MapFS{}, want: []string{"walking internal"}},
	}
	for _, tt := range tests {
		problems := sweepOnlyProblems(withRoots(tt.fsys), tt.listed)
		if len(problems) != len(tt.want) {
			t.Errorf("%s: got %q; want %d lines", tt.name, problems, len(tt.want))
			continue
		}
		for i, w := range tt.want {
			if !strings.Contains(problems[i], w) {
				t.Errorf("%s: %q does not hold %q", tt.name, problems[i], w)
			}
		}
	}
}

// TestEverySweepOnlyIntegrationDirIsListed: a root-module directory whose
// integration-tagged test file imports pgtest must be in
// sweepOnlyIntegrationDirs, or post-land runs its tests without PostgreSQL and
// goes red (gt-d78lda). The nested tracker module is run by the sweep and is
// not read here.
func TestEverySweepOnlyIntegrationDirIsListed(t *testing.T) {
	t.Parallel()
	for _, p := range sweepOnlyProblems(os.DirFS("../.."), sweepOnlyIntegrationDirs) {
		t.Error(p)
	}
}
