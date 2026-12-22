package bdgateway

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The names here are placeholders. The real reserved list is a file outside the
// repository, so no test can name one.
const (
	reservedOne = "reserved-one"
	reservedTwo = "reserved-two"
	unlistedOne = "unlisted-one"
)

// writeReservedFile writes content as a reserved-actor file in a new directory
// and returns its path.
func writeReservedFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reserved.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write reserved actors file: %v", err)
	}
	return path
}

// TestReservedActorsCheck is the refusal the gateway relies on: only the
// operator class may speak as a listed actor, every other class is refused with
// ErrActorReserved, and an unlisted actor is allowed to any class.
func TestReservedActorsCheck(t *testing.T) {
	t.Parallel()
	reserved, err := LoadReservedActors(writeReservedFile(t, `["reserved-one","reserved-two"]`))
	if err != nil {
		t.Fatalf("LoadReservedActors: %v", err)
	}
	tests := []struct {
		name    string
		class   TokenClass
		actor   string
		refused bool
	}{
		{"operator speaks as a listed actor", TokenOperator, reservedOne, false},
		{"daemon speaks as a listed actor", TokenDaemon, reservedOne, true},
		{"read speaks as a listed actor", TokenRead, reservedTwo, true},
		{"unknown class speaks as a listed actor", TokenClass("other"), reservedOne, true},
		{"operator speaks as an unlisted actor", TokenOperator, unlistedOne, false},
		{"daemon speaks as an unlisted actor", TokenDaemon, unlistedOne, false},
		{"read speaks as an unlisted actor", TokenRead, unlistedOne, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := reserved.Check(tt.class, tt.actor)
			if !tt.refused {
				if err != nil {
					t.Fatalf("Check(%s, %s) = %v, want nil", tt.class, tt.actor, err)
				}
				return
			}
			if !errors.Is(err, ErrActorReserved) {
				t.Fatalf("Check(%s, %s) = %v, want an error wrapping ErrActorReserved", tt.class, tt.actor, err)
			}
		})
	}
}

// TestReservedActorsNilAndEmptyAllowEverything covers the two lists that reserve
// nothing: a nil *ReservedActors, and a file holding an empty array.
func TestReservedActorsNilAndEmptyAllowEverything(t *testing.T) {
	t.Parallel()
	empty, err := LoadReservedActors(writeReservedFile(t, `[]`))
	if err != nil {
		t.Fatalf("LoadReservedActors of an empty array: %v", err)
	}
	var nilList *ReservedActors
	tests := []struct {
		name string
		list *ReservedActors
	}{
		{"nil list", nilList},
		{"empty list", empty},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for _, class := range []TokenClass{TokenRead, TokenDaemon, TokenOperator} {
				if err := tt.list.Check(class, reservedOne); err != nil {
					t.Fatalf("Check(%s, %s) = %v, want nil", class, reservedOne, err)
				}
			}
		})
	}
}

// TestReservedActorsLoadErrors is each refusal of the list file: it names the
// path, and no listed name appears in the error.
func TestReservedActorsLoadErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
	}{
		{"missing file", filepath.Join(t.TempDir(), "absent.json")},
		{"unreadable path, a directory", t.TempDir()},
		{"not valid JSON", writeReservedFile(t, `["reserved-one", `)},
		{"top level is an object", writeReservedFile(t, `{"reserved-one": true}`)},
		{"top level is a string", writeReservedFile(t, `"reserved-one"`)},
		{"element is a number", writeReservedFile(t, `["reserved-one", 7]`)},
		{"element is null", writeReservedFile(t, `["reserved-one", null]`)},
		{"element is an empty string", writeReservedFile(t, `["reserved-one", ""]`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadReservedActors(tt.path)
			if err == nil {
				t.Fatalf("LoadReservedActors(%s) returned no error, want one", tt.path)
			}
			if !strings.Contains(err.Error(), tt.path) {
				t.Fatalf("LoadReservedActors error does not name the path %s", tt.path)
			}
			for _, name := range []string{reservedOne, reservedTwo} {
				if strings.Contains(err.Error(), name) {
					t.Fatalf("LoadReservedActors error names a listed actor (%s)", name)
				}
			}
		})
	}
}
