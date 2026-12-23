package daemon

import (
	"reflect"
	"testing"
)

// TestTierSweepSlowestLines names each tier's slowest packages, slowest first,
// one line per tier.
func TestTierSweepSlowestLines(t *testing.T) {
	t.Parallel()
	// c and e tie at 1m0s and both make the cut; f, the fastest, is left out.
	slowest := map[string]int64{
		"integration ./internal/a": 90000, "integration ./internal/b": 120000,
		"integration ./internal/c": 60000, "integration ./internal/d": 300000,
		"integration ./internal/e": 60000, "integration ./internal/f": 1000,
	}
	t.Run("the five slowest of six, slowest first", func(t *testing.T) {
		t.Parallel()
		want := []string{"tier_sweep: gastown: integration slowest packages: ./internal/d 5m0s, ./internal/b 2m0s, ./internal/a 1m30s, ./internal/c 1m0s, ./internal/e 1m0s"}
		if got := tierSweepSlowestLines("gastown", slowest); !reflect.DeepEqual(got, want) {
			t.Fatalf("tierSweepSlowestLines() = %q, want %q", got, want)
		}
	})
	t.Run("each tier gets its own line", func(t *testing.T) {
		t.Parallel()
		// The race wall rounds to the second; the key with no space is dropped.
		walls := map[string]int64{
			"race ./internal/cmd":        42400,
			"integration ./internal/cmd": 1088000,
			"nospace":                    999000,
		}
		want := []string{
			"tier_sweep: gastown: integration slowest packages: ./internal/cmd 18m8s",
			"tier_sweep: gastown: race slowest packages: ./internal/cmd 42s",
		}
		if got := tierSweepSlowestLines("gastown", walls); !reflect.DeepEqual(got, want) {
			t.Fatalf("tierSweepSlowestLines() = %q, want %q", got, want)
		}
	})
}
