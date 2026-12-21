package presubmit

import (
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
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
