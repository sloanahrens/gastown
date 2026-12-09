package land

import (
	"errors"
	"strings"
	"testing"
)

// pinCopyFake answers CheckPinCopy's reads from fixed values and records every
// call, so a row can assert the steps' order and which calls a refusal made.
type pinCopyFake struct {
	changed, grep, calls []string
	pin                  []byte
	pinErr               error
}

func (f *pinCopyFake) DiffNameOnly(b, h string) ([]string, error) {
	f.calls = append(f.calls, "Diff "+b+" "+h)
	return f.changed, nil
}
func (f *pinCopyFake) ShowFileBytesAtRev(r, p string) ([]byte, error) {
	f.calls = append(f.calls, "Show "+r+" "+p)
	return f.pin, f.pinErr
}
func (f *pinCopyFake) GrepFilesAtRev(r string, n ...string) ([]string, error) {
	f.calls = append(f.calls, "Grep "+r+" "+strings.Join(n, " "))
	return f.grep, nil
}
func (f *pinCopyFake) Add(...string) error { f.calls = append(f.calls, "Add"); return nil }
func (f *pinCopyFake) CommitPaths(string, ...string) error {
	f.calls = append(f.calls, "CommitPaths")
	return nil
}
func (f *pinCopyFake) ResetHard(string) error           { f.calls = append(f.calls, "ResetHard"); return nil }
func (f *pinCopyFake) Rev(string) (string, error)       { return "", nil }
func (f *pinCopyFake) Parents(string) ([]string, error) { return nil, nil }

// TestCheckPinCopy drives the four steps: a passing row checks the plan and the
// call order; each refusal row names its step and makes no later call (gt-55e5l8).
func TestCheckPinCopy(t *testing.T) {
	t.Parallel()
	old := PinDigests{AMD64: pinAMD64, ARM64: pinARM64}
	newD := PinDigests{AMD64: pinARM64, ARM64: pinAMD64}
	pinOK := []byte("[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n")
	type row struct {
		name, tail, wantErr string
		changed, grepFiles  []string
		pin                 []byte
		pinErr              error
		calls               []string
	}
	tests := []row{
		{"all steps pass", pinOther, "", nil, []string{ManifestPath}, pinOK, nil,
			[]string{"Diff base merged", "Show merged " + ManifestPath, "Grep merged " + pinAMD64 + " " + pinARM64 + " " + pinARM64 + " " + pinAMD64}},
		{"no PIN-DIGESTS line", "exit status 1", "parse the gate's PIN-DIGESTS line", nil, nil, pinOK, nil, nil},
		{"malformed line", "PIN-DIGESTS sha256-amd64=SECRET-TAIL", "parse the gate's PIN-DIGESTS line", nil, nil, pinOK, nil, nil},
		{"changed trust path", pinOther, "trusted pin inputs", []string{"pin/main.go"}, nil, pinOK, nil, []string{"Diff base merged"}},
		{"digests equal the pin", pinLine, "nothing to copy", nil, nil, pinOK, nil, []string{"Diff base merged", "Show merged " + ManifestPath}},
		{"pin-file read fails", pinOther, "read " + ManifestPath, nil, nil, nil, errors.New("read refused"), []string{"Diff base merged", "Show merged " + ManifestPath}},
		{"pin file has no table", pinOther, "no [gt-apply]", nil, nil, []byte("key = 1\n"), nil, []string{"Diff base merged", "Show merged " + ManifestPath}},
		{"digest in another file", pinOther, "only in " + ManifestPath, nil, []string{ManifestPath, "docs/x.md"}, pinOK, nil,
			[]string{"Diff base merged", "Show merged " + ManifestPath, "Grep merged " + pinAMD64 + " " + pinARM64 + " " + pinARM64 + " " + pinAMD64}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &pinCopyFake{changed: tc.changed, grep: tc.grepFiles, pin: tc.pin, pinErr: tc.pinErr}
			plan, err := CheckPinCopy(PinCopy{Base: "base", Merged: "merged", TrustPaths: []string{"pin/main.go"}, Git: f}, tc.tail)
			if tc.wantErr == "" {
				if err != nil || plan != (PinCopyPlan{Old: old, New: newD}) {
					t.Fatalf("CheckPinCopy = %+v, %v; want the old and gate digests, nil", plan, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("CheckPinCopy error = %v, want one naming %q", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), tc.tail) {
				t.Errorf("error quotes the gate tail: %v", err)
			}
			if got, want := strings.Join(f.calls, "\n"), strings.Join(tc.calls, "\n"); got != want {
				t.Errorf("calls = %q, want %q", got, want)
			}
			for _, c := range f.calls {
				if c == "Add" || c == "CommitPaths" || c == "ResetHard" {
					t.Errorf("check made the writing call %q", c)
				}
			}
		})
	}
}
