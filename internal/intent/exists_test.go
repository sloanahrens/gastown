package intent

import (
	"os"
	"testing"
)

// TestExistsPresent: a written record answers true.
func TestExistsPresent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seed(t, town, func(*Record) {})
	if ok, err := Exists(town, polecat); err != nil || !ok {
		t.Fatalf("Exists(present) = %v, %v, want true and no error", ok, err)
	}
}

// TestExistsAbsent: no file answers false with no error.
func TestExistsAbsent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if ok, err := Exists(town, polecat); err != nil || ok {
		t.Fatalf("Exists(absent) = %v, %v, want false and no error", ok, err)
	}
}

// TestExistsUnreadable: a present record that cannot be read or parsed, and a
// failed stat, are errors rather than absences.
func TestExistsUnreadable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"malformed", func(t *testing.T, town string) {
			seed(t, town, func(*Record) {})
			must(t, os.WriteFile(polecat.Path(town), []byte("{not json"), 0o644))
		}},
		{"stat_fails", func(t *testing.T, town string) {
			must(t, os.MkdirAll(town+"/.runtime", 0o755))
			must(t, os.WriteFile(town+"/.runtime/agents", nil, 0o644))
		}},
		{"read_fails", func(t *testing.T, town string) {
			must(t, os.MkdirAll(polecat.Path(town), 0o755))
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tc.setup(t, town)
			if ok, err := Exists(town, polecat); err == nil {
				t.Fatalf("%s: Exists = %v, nil, want an error", tc.name, ok)
			}
		})
	}
}
