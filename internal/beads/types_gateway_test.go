package beads

import (
	"os"
	"reflect"
	"testing"
)

// gatewayEnv returns a getenv that answers only BD_GATEWAY_URL, so the test
// sets no process variable.
func gatewayEnv(url string) func(string) string {
	return func(key string) string {
		if key == gatewayURLEnv {
			return url
		}
		return ""
	}
}

// dirEntryNames lists the entry names in dir, so a test can show that a call
// created or removed nothing.
func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestTypesGatewaySkipsServerDirectory: under a gateway, a server-mode beads
// directory with no .dolt-data and no sentinel is left alone and reports nil.
// Without the gateway branch the call would run the database check and bd.
func TestTypesGatewaySkipsServerDirectory(t *testing.T) {
	t.Parallel()

	beadsDir := t.TempDir()
	writeNamedBeadsWorkspace(t, beadsDir)
	before := dirEntryNames(t, beadsDir)

	if err := ensureCustomTypes(beadsDir, gatewayEnv("https://gateway.example")); err != nil {
		t.Fatalf("ensureCustomTypes with %s set: got error %v, want nil", gatewayURLEnv, err)
	}

	if after := dirEntryNames(t, beadsDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("beads directory entries changed under a gateway: before %v, after %v", before, after)
	}
}

// TestTypesGatewayExportedEntry: EnsureCustomTypes hands the real process
// environment to the gateway check. This is the one row that sets a process
// variable: the process-state cost is accepted for this row only, t.Setenv is
// restored by the test framework, and the row does not call t.Parallel.
func TestTypesGatewayExportedEntry(t *testing.T) {
	t.Setenv(gatewayURLEnv, "https://gateway.example")

	beadsDir := t.TempDir()
	writeNamedBeadsWorkspace(t, beadsDir)
	before := dirEntryNames(t, beadsDir)

	if err := EnsureCustomTypes(beadsDir); err != nil {
		t.Fatalf("EnsureCustomTypes with %s set: got error %v, want nil", gatewayURLEnv, err)
	}

	if after := dirEntryNames(t, beadsDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("beads directory entries changed under a gateway: before %v, after %v", before, after)
	}
}
