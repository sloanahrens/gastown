package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"strings"
	"testing"
)

const helpRotated, helpCurrent = "/town/.runtime/attention/events.jsonl.1", "/town/.runtime/attention/events.jsonl"

func TestReadHelps(t *testing.T) {
	t.Parallel()
	rotated := `{"class":"escalation","state":"new","text":"HELP: gt-a: one"}
{"class":"escalation","state":"new","text":"HELP: gt-a, two"}
{"class":"escalation","state":"cleared","text":"HELP: gt-b: cleared"}
{"class":"red-main","state":"new","text":"HELP: gt-c: other class"}
{"class":"escalation","state":"new","text":"no help prefix"}`
	current := `{"class":"escalation","state":"new","text":"HELP: gt-b: other bead"}` + "\nnot json"
	tests := map[string]struct {
		files map[string]string
		want  map[string]int
	}{
		"rotated and current add": {map[string]string{helpRotated: rotated, helpCurrent: current}, map[string]int{"gt-a": 2, "gt-b": 1}},
		"missing rotated file":    {map[string]string{helpCurrent: current}, map[string]int{"gt-b": 1}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := Env{Town: "/town", ReadFile: func(path string) ([]byte, error) {
				if data, ok := tc.files[path]; ok {
					return []byte(data), nil
				}
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			}}
			got, err := ReadHelps(env)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("ReadHelps = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
func TestReadHelpsReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("permission denied")
	env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return nil, boom }}
	got, err := ReadHelps(env)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), helpRotated) || got != nil {
		t.Fatalf("ReadHelps = %v, %v; want nil and an error naming %s", got, err, helpRotated)
	}
}
