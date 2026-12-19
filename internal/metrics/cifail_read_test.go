package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"strings"
	"testing"
)

const ciFailuresFile = "/town/.runtime/ci-failures.jsonl"

func TestReadCIFailures(t *testing.T) {
	t.Parallel()
	ledger := strings.Join([]string{
		`{"time":"t1","rig":"gastown","bead":"gt-a","package":"internal/x","test":"TestOne"}`,
		`{"time":"t2","rig":"gastown","bead":"gt-a","package":"internal/x","test":"TestTwo"}`,
		`{"time":"t3","rig":"gastown","bead":"gt-a","package":"internal/y","test":"TestOne"}`,
		`{"time":"t4","rig":"gastown","bead":"gt-a","unparsed":true}`,
		`{"time":"t5","rig":"gastown","bead":"gt-b","package":"internal/x","test":"TestOne"}`,
		`not json`,
		`{"time":"t6","rig":"gastown","package":"internal/x","test":"TestOne"}`,
	}, "\n")
	tests := []struct {
		name  string
		files map[string]string
		want  map[string]CIFailures
	}{
		{"per-bead counts", map[string]string{ciFailuresFile: ledger}, map[string]CIFailures{
			"gt-a": {Lines: 4, Tests: 3, Packages: 2, Unparsed: 1},
			"gt-b": {Lines: 1, Tests: 1, Packages: 1},
		}},
		{"missing file", nil, map[string]CIFailures{}},
		{"only bad lines", map[string]string{ciFailuresFile: "[1]\n{\"bead\":5}\n"}, map[string]CIFailures{}},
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
			got, err := ReadCIFailures(env)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("ReadCIFailures = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestReadCIFailuresReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("permission denied")
	env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return nil, boom }}
	got, err := ReadCIFailures(env)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), ciFailuresFile) || got != nil {
		t.Fatalf("ReadCIFailures = %+v, %v; want nil and an error naming the ledger file", got, err)
	}
}
