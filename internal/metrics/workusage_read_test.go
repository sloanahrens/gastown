package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestReadWorkUsage(t *testing.T) {
	t.Parallel()
	const dir = "/town/.runtime/usage/beads/"
	const full = `{"est_cost_usd":1.23456,"wall_s":12.6,"activity":{"tool_calls":7,"edits":5,"test_runs":3,"failed_test_runs":2},"sessions":[{},{}],"seat":"nux"}`
	fullUsage := WorkUsage{CostUSD: "1.2346", WallS: 13, ToolCalls: 7, Edits: 5, TestRuns: 3, FailedTestRuns: 2, Sessions: 2}
	tests := []struct {
		name    string
		files   map[string]string
		beads   []string
		want    map[string]WorkUsage
		wantErr string
	}{
		{"full record", map[string]string{dir + "gt-a.work.json": full}, []string{"gt-a"}, map[string]WorkUsage{"gt-a": fullUsage}, ""},
		{"null cost", map[string]string{dir + "gt-b.work.json": `{"est_cost_usd":null,"wall_s":4,"activity":{},"sessions":[]}`}, []string{"gt-b"}, map[string]WorkUsage{"gt-b": {WallS: 4}}, ""},
		{"missing file", nil, []string{"gt-missing"}, map[string]WorkUsage{}, ""},
		{"bad file among good", map[string]string{dir + "gt-a.work.json": full, dir + "gt-b.work.json": `not json`}, []string{"gt-a", "gt-b"}, map[string]WorkUsage{"gt-a": fullUsage}, ""},
		{"every file bad", map[string]string{dir + "gt-a.work.json": `not json`, dir + "gt-b.work.json": `{`}, []string{"gt-a", "gt-b"}, nil, "2 records"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{Town: "/town", ReadFile: func(path string) ([]byte, error) {
				if data, ok := tc.files[path]; ok {
					return []byte(data), nil
				}
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			}}
			got, err := ReadWorkUsage(env, tc.beads)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != nil {
					t.Fatalf("ReadWorkUsage = %+v, %v; want nil and error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("ReadWorkUsage = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
func TestReadWorkUsageReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("permission denied")
	env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return nil, boom }}
	got, err := ReadWorkUsage(env, []string{"gt-a"})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "gt-a") || got != nil {
		t.Fatalf("ReadWorkUsage = %+v, %v; want nil and error naming gt-a", got, err)
	}
}

func TestReadWorkUsageSkipsIdsThatAreNotPlainIds(t *testing.T) {
	t.Parallel()
	const dir = "/town/.runtime/usage/beads/"
	const plain = dir + "gt-ok.work.json"
	tests := []struct{ name, bad, file string }{
		{"parent path", "../x", "/town/.runtime/usage/x.work.json"},
		{"slash", "a/b", dir + "a/b.work.json"},
		{"empty id", "", dir + ".work.json"},
		{"leading dot", ".hidden", dir + ".hidden.work.json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var read []string
			env := Env{Town: "/town", ReadFile: func(path string) ([]byte, error) {
				read = append(read, path)
				if path == tc.file || path == plain {
					return []byte(`{"est_cost_usd":null,"wall_s":4,"activity":{},"sessions":[]}`), nil
				}
				return nil, fs.ErrNotExist
			}}
			got, err := ReadWorkUsage(env, []string{tc.bad, "gt-ok"})
			want := map[string]WorkUsage{"gt-ok": {WallS: 4}}
			if err != nil || !maps.Equal(got, want) || !slices.Equal(read, []string{plain}) {
				t.Fatalf("ReadWorkUsage = %+v, %v, read %q; want %+v and only %q read", got, err, read, want, plain)
			}
		})
	}
}
