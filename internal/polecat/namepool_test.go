package polecat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/rig"
)

func TestNamePool_Allocate(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// First allocation should be first themed name (furiosa)
	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "furiosa" {
		t.Errorf("expected furiosa, got %s", name)
	}

	// Second allocation should be nux
	name, err = pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "nux" {
		t.Errorf("expected nux, got %s", name)
	}
}

func TestNamePool_Release(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// Allocate first two
	name1, _ := pool.Allocate()
	name2, _ := pool.Allocate()

	if name1 != "furiosa" || name2 != "nux" {
		t.Fatalf("unexpected allocations: %s, %s", name1, name2)
	}

	// Release first one
	pool.Release("furiosa")

	// Next allocation should reuse furiosa
	name, _ := pool.Allocate()
	if name != "furiosa" {
		t.Errorf("expected furiosa to be reused, got %s", name)
	}
}

func TestNamePool_PrefersOrder(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// Allocate first 5
	for i := 0; i < 5; i++ {
		pool.Allocate()
	}

	// Release slit and furiosa
	pool.Release("slit")
	pool.Release("furiosa")

	// Next allocation should be furiosa (first in theme order)
	name, _ := pool.Allocate()
	if name != "furiosa" {
		t.Errorf("expected furiosa (first in order), got %s", name)
	}

	// Next should be slit
	name, _ = pool.Allocate()
	if name != "slit" {
		t.Errorf("expected slit, got %s", name)
	}
}

func TestNamePool_Overflow(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "gastown", "mad-max", nil, 5)

	// Exhaust the small pool
	for i := 0; i < 5; i++ {
		pool.Allocate()
	}

	// Next allocation should be overflow format (just number, not rig-prefixed)
	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	expected := "6"
	if name != expected {
		t.Errorf("expected overflow name %s, got %s", expected, name)
	}

	// Next overflow
	name, _ = pool.Allocate()
	if name != "7" {
		t.Errorf("expected 7, got %s", name)
	}
}

func TestNamePool_OverflowNotReusable(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "gastown", "mad-max", nil, 3)

	// Exhaust the pool
	for i := 0; i < 3; i++ {
		pool.Allocate()
	}

	// Get overflow name (just number, not rig-prefixed)
	overflow1, _ := pool.Allocate()
	if overflow1 != "4" {
		t.Fatalf("expected 4, got %s", overflow1)
	}

	// Release it - should not be reused
	pool.Release(overflow1)

	// Next allocation should be 5, not 4 (overflow increments)
	name, _ := pool.Allocate()
	if name != "5" {
		t.Errorf("expected 5 (overflow increments), got %s", name)
	}
}

// TestNamePool_RefuseOverflow pins the refusal message and that OverflowNext
// does not move when a draw is refused.
func TestNamePool_RefuseOverflow(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "gastown", "mad-max", nil, 2)
	pool.RefuseOverflow = true
	for i := 0; i < 2; i++ {
		if _, err := pool.Allocate(); err != nil {
			t.Fatalf("Allocate %d: %v", i, err)
		}
	}
	before := pool.OverflowNext
	name, err := pool.AllocateFor("claude-sonnet")
	if name != "" || !errors.Is(err, ErrSeatNamesSpent) {
		t.Fatalf("AllocateFor = %q, %v; want no name and ErrSeatNamesSpent", name, err)
	}
	if pool.OverflowNext != before {
		t.Errorf("OverflowNext = %d after refusal, want %d", pool.OverflowNext, before)
	}
	const want = "namepool seat names spent: rig gastown: every name is held; a numbered name has no Forgejo account: free a seat with gt polecat list gastown, or raise namepool.max_before_numbering and provision the new names"
	if err.Error() != want {
		t.Errorf("refusal = %q, want %q", err, want)
	}
}

func TestNamePool_SaveLoad(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Use config to set MaxSize from the start (affects OverflowNext initialization)
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, 3)

	// Exhaust the pool to trigger overflow, which increments OverflowNext
	pool.Allocate()                    // furiosa
	pool.Allocate()                    // nux
	pool.Allocate()                    // slit
	overflowName, _ := pool.Allocate() // 4 (overflow - just number, not rig-prefixed)

	if overflowName != "4" {
		t.Errorf("expected 4 for first overflow, got %s", overflowName)
	}

	// Save state
	if err := pool.Save(); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	// Create new pool and load
	pool2 := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, 3)
	if err := pool2.Load(); err != nil {
		t.Fatalf("Load error: %v", err)
	}

	// ZFC: InUse is NOT persisted - it's transient state derived from filesystem.
	// After Load(), InUse should be empty (0 active).
	if pool2.ActiveCount() != 0 {
		t.Errorf("expected 0 active after Load (ZFC: InUse is transient), got %d", pool2.ActiveCount())
	}

	// OverflowNext SHOULD persist - it's the one piece of state that can't be derived.
	// Next overflow should be 5, not 4 (OverflowNext persisted).
	pool2.Allocate()                     // furiosa (InUse empty, so starts from beginning)
	pool2.Allocate()                     // nux
	pool2.Allocate()                     // slit
	overflowName2, _ := pool2.Allocate() // Should be 5

	if overflowName2 != "5" {
		t.Errorf("expected 5 (OverflowNext persisted), got %s", overflowName2)
	}
}

func TestNamePool_LoadKeepsBuiltLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		savedLimit int
		builtLimit int
	}{
		{name: "saved limit higher than built", savedLimit: 50, builtLimit: 2},
		{name: "saved limit lower than built", savedLimit: 2, builtLimit: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			saved := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, tt.savedLimit)
			if err := saved.Save(); err != nil {
				t.Fatalf("Save: %v", err)
			}

			pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, tt.builtLimit)
			if err := pool.Load(); err != nil {
				t.Fatalf("Load: %v", err)
			}

			themed := BuiltinThemes["mad-max"]
			for i := 0; i < tt.builtLimit; i++ {
				name, err := pool.Allocate()
				if err != nil {
					t.Fatalf("Allocate %d: %v", i+1, err)
				}
				if name != themed[i] {
					t.Fatalf("allocation %d = %q, want themed name %q", i+1, name, themed[i])
				}
			}
			name, err := pool.Allocate()
			if err != nil {
				t.Fatalf("Allocate past the limit: %v", err)
			}
			if n, convErr := strconv.Atoi(name); convErr != nil || n < tt.builtLimit+1 {
				t.Fatalf("allocation past the limit = %q, want an overflow number %d or higher", name, tt.builtLimit+1)
			}

			drawable, err := pool.DrawableNames()
			if err != nil {
				t.Fatalf("DrawableNames: %v", err)
			}
			want := make(map[string]bool)
			for _, theme := range themed[:tt.builtLimit] {
				want[theme] = true
			}
			if len(drawable) != tt.builtLimit {
				t.Fatalf("DrawableNames = %v, want the %d theme names of the built limit", drawable, tt.builtLimit)
			}
			for _, got := range drawable {
				if !want[got] {
					t.Fatalf("DrawableNames lists %q, which is outside the built limit of %d", got, tt.builtLimit)
				}
			}
		})
	}
}

func TestNamePool_Reconcile(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// Simulate existing polecats from filesystem
	existing := []string{"slit", "valkyrie", "some-other-name"}

	pool.Reconcile(existing)

	if pool.ActiveCount() != 2 {
		t.Errorf("expected 2 active after reconcile, got %d", pool.ActiveCount())
	}

	// Should allocate furiosa first (not slit or valkyrie)
	name, _ := pool.Allocate()
	if name != "furiosa" {
		t.Errorf("expected furiosa, got %s", name)
	}
}

func TestNamePool_ReconcileAdvancesOverflowPastNumericPolecats(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, 3)

	pool.Reconcile([]string{"furiosa", "nux", "slit", "62", "65"})

	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "66" {
		t.Fatalf("expected next overflow name 66, got %s", name)
	}
}

func TestNamePool_IsPoolName(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	tests := []struct {
		name     string
		expected bool
	}{
		{"furiosa", true},
		{"nux", true},
		{"max", true},
		{"51", false}, // overflow format (just number)
		{"random-name", false},
		{"polecat-01", false}, // old format
	}

	for _, tc := range tests {
		result := pool.IsPoolName(tc.name)
		if result != tc.expected {
			t.Errorf("IsPoolName(%q) = %v, expected %v", tc.name, result, tc.expected)
		}
	}
}

func TestNamePool_ActiveNames(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	pool.Allocate() // furiosa
	pool.Allocate() // nux
	pool.Allocate() // slit
	pool.Release("nux")

	names := pool.ActiveNames()
	if len(names) != 2 {
		t.Errorf("expected 2 active names, got %d", len(names))
	}
	// Names are sorted
	if names[0] != "furiosa" || names[1] != "slit" {
		t.Errorf("expected [furiosa, slit], got %v", names)
	}
}

func TestNamePool_MarkInUse(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// Mark some slots as in use
	pool.MarkInUse("dementus")
	pool.MarkInUse("valkyrie")

	// Allocate should skip those
	name, _ := pool.Allocate()
	if name != "furiosa" {
		t.Errorf("expected furiosa, got %s", name)
	}

	// Verify count
	if pool.ActiveCount() != 3 { // furiosa, dementus, valkyrie
		t.Errorf("expected 3 active, got %d", pool.ActiveCount())
	}
}

func TestNamePool_StateFilePath(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePool(tmpDir, "testrig")
	pool.Allocate()
	if err := pool.Save(); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	// Verify file was created in expected location
	expectedPath := filepath.Join(tmpDir, ".runtime", "namepool-state.json")
	if _, err := os.Stat(expectedPath); err != nil {
		t.Errorf("state file not found at expected path: %v", err)
	}
}

func TestNamePool_Themes(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Test minerals theme
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "minerals", nil, 50)

	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "obsidian" {
		t.Errorf("expected obsidian (first mineral), got %s", name)
	}

	// Test theme switching
	if err := pool.SetTheme("wasteland"); err != nil {
		t.Fatalf("SetTheme error: %v", err)
	}

	// obsidian should be released (not in wasteland theme)
	name, _ = pool.Allocate()
	if name != "rust" {
		t.Errorf("expected rust (first wasteland name), got %s", name)
	}
}

func TestNamePool_CustomNames(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	custom := []string{"alpha", "beta", "gamma", "delta"}
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "", custom, 4)

	name, _ := pool.Allocate()
	if name != "alpha" {
		t.Errorf("expected alpha, got %s", name)
	}

	name, _ = pool.Allocate()
	if name != "beta" {
		t.Errorf("expected beta, got %s", name)
	}
}

func TestListThemes(t *testing.T) {
	t.Parallel()
	themes := ListThemes()
	if len(themes) != 3 {
		t.Errorf("expected 3 themes, got %d", len(themes))
	}

	// Check that all expected themes are present
	expected := map[string]bool{"mad-max": true, "minerals": true, "wasteland": true}
	for _, theme := range themes {
		if !expected[theme] {
			t.Errorf("unexpected theme: %s", theme)
		}
	}
}

func TestGetThemeNames(t *testing.T) {
	t.Parallel()
	names, err := GetThemeNames("mad-max")
	if err != nil {
		t.Fatalf("GetThemeNames error: %v", err)
	}
	if len(names) != 50 {
		t.Errorf("expected 50 mad-max names, got %d", len(names))
	}
	if names[0] != "furiosa" {
		t.Errorf("expected first name to be furiosa, got %s", names[0])
	}

	// Test invalid theme
	_, err = GetThemeNames("invalid-theme")
	if err == nil {
		t.Error("expected error for invalid theme")
	}
}

func TestNamePool_Reset(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	// Allocate several names
	for i := 0; i < 10; i++ {
		pool.Allocate()
	}

	if pool.ActiveCount() != 10 {
		t.Errorf("expected 10 active, got %d", pool.ActiveCount())
	}

	// Reset
	pool.Reset()

	if pool.ActiveCount() != 0 {
		t.Errorf("expected 0 active after reset, got %d", pool.ActiveCount())
	}

	// Should allocate furiosa again
	name, _ := pool.Allocate()
	if name != "furiosa" {
		t.Errorf("expected furiosa after reset, got %s", name)
	}
}

func TestThemeForRig(t *testing.T) {
	t.Parallel()
	// Different rigs should get different themes (with high probability)
	themes := make(map[string]bool)
	for _, rigName := range []string{"gastown", "beads", "myproject", "webapp"} {
		themes[ThemeForRig(rigName)] = true
	}
	// Should have at least 2 different themes across 4 rigs
	if len(themes) < 2 {
		t.Errorf("expected variety in themes, got only %d unique theme(s)", len(themes))
	}
}

func TestThemeForRigDeterministic(t *testing.T) {
	t.Parallel()
	// Same rig name should always get same theme
	theme1 := ThemeForRig("myrig")
	theme2 := ThemeForRig("myrig")
	if theme1 != theme2 {
		t.Errorf("theme not deterministic: got %q and %q", theme1, theme2)
	}
}

func TestThemeForRigAvoiding(t *testing.T) {
	t.Parallel()
	themes := ListThemes()

	t.Run("avoids used themes", func(t *testing.T) {
		// Use all themes except one
		used := themes[:len(themes)-1]
		result := ThemeForRigAvoiding("newrig", used)
		// Should pick the remaining unused theme
		for _, u := range used {
			if result == u {
				t.Errorf("ThemeForRigAvoiding returned already-used theme %q", result)
			}
		}
	})

	t.Run("all themes taken falls back", func(t *testing.T) {
		result := ThemeForRigAvoiding("newrig", themes)
		// Should still return a valid theme (falls back to hash-based)
		if result == "" {
			t.Error("ThemeForRigAvoiding returned empty string when all themes taken")
		}
		expected := ThemeForRig("newrig")
		if result != expected {
			t.Errorf("expected fallback to ThemeForRig result %q, got %q", expected, result)
		}
	})

	t.Run("no used themes", func(t *testing.T) {
		result := ThemeForRigAvoiding("newrig", nil)
		// Should pick a valid theme
		found := false
		for _, th := range themes {
			if result == th {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("ThemeForRigAvoiding returned unknown theme %q", result)
		}
	})

	t.Run("deterministic", func(t *testing.T) {
		used := []string{"mad-max"}
		r1 := ThemeForRigAvoiding("myrig", used)
		r2 := ThemeForRigAvoiding("myrig", used)
		if r1 != r2 {
			t.Errorf("not deterministic: %q vs %q", r1, r2)
		}
	})
}

func TestNamePool_ReservedNamesExcluded(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Test all themes to ensure reserved names are excluded
	for themeName := range BuiltinThemes {
		pool := NewNamePoolWithConfig(tmpDir, "testrig", themeName, nil, 100)

		// Allocate all available names (up to 100)
		allocated := make(map[string]bool)
		for i := 0; i < 100; i++ {
			name, err := pool.Allocate()
			if err != nil {
				t.Fatalf("Allocate error: %v", err)
			}
			allocated[name] = true
		}

		// Verify no reserved names were allocated
		for reserved := range ReservedInfraAgentNames {
			if allocated[reserved] {
				t.Errorf("theme %q allocated reserved name %q", themeName, reserved)
			}
		}

		pool.Reset()
	}
}

func TestNamePool_ReservedNamesInCustomNames(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Custom names that include reserved names should have them filtered out
	custom := []string{"alpha", "witness", "beta", "deacon", "gamma"}
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "", custom, 10)

	// Allocate all names
	allocated := make(map[string]bool)
	for i := 0; i < 5; i++ {
		name, _ := pool.Allocate()
		allocated[name] = true
	}

	// Should only get alpha, beta, gamma (3 non-reserved names)
	// Then overflow names for the remaining allocations
	if allocated["witness"] {
		t.Error("allocated reserved name 'witness' from custom names")
	}
	if allocated["deacon"] {
		t.Error("allocated reserved name 'deacon' from custom names")
	}
	if !allocated["alpha"] || !allocated["beta"] || !allocated["gamma"] {
		t.Errorf("expected alpha, beta, gamma to be allocated, got %v", allocated)
	}
}

// --- Custom theme tests ---

func TestParseThemeFile(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	content := `# Tolkien characters
aragorn
legolas
gimli
GANDALF
frodo

# duplicates should be removed
aragorn
samwise
`
	path := filepath.Join(tmpDir, "tolkien.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	names, err := ParseThemeFile(path)
	if err != nil {
		t.Fatalf("ParseThemeFile error: %v", err)
	}

	expected := []string{"aragorn", "legolas", "gimli", "gandalf", "frodo", "samwise"}
	if len(names) != len(expected) {
		t.Fatalf("expected %d names, got %d: %v", len(expected), len(names), names)
	}
	for i, name := range names {
		if name != expected[i] {
			t.Errorf("name[%d] = %q, expected %q", i, name, expected[i])
		}
	}
}

func TestParseThemeFile_MinLength(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// All names <=3 chars should be rejected
	content := "ab\nabc\nab1\nvalid-name\n"
	path := filepath.Join(tmpDir, "short.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	names, err := ParseThemeFile(path)
	if err != nil {
		t.Fatalf("ParseThemeFile error: %v", err)
	}
	if len(names) != 1 || names[0] != "valid-name" {
		t.Errorf("expected [valid-name], got %v", names)
	}
}

func TestParseThemeFile_ReservedNames(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	content := "witness\nrefinery\nalpha\nbeta-name\n"
	path := filepath.Join(tmpDir, "reserved.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	names, err := ParseThemeFile(path)
	if err != nil {
		t.Fatalf("ParseThemeFile error: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("expected 2 names (alpha, beta-name), got %v", names)
	}
	if names[0] != "alpha" || names[1] != "beta-name" {
		t.Errorf("expected [alpha, beta-name], got %v", names)
	}
}

func TestParseThemeFile_InvalidFormat(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Names with spaces, special chars should be filtered
	content := "valid-name\nhas space\nfoo/bar\ngood-name\n123-start\n"
	path := filepath.Join(tmpDir, "invalid.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	names, err := ParseThemeFile(path)
	if err != nil {
		t.Fatalf("ParseThemeFile error: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("expected 2 valid names (valid-name, good-name), got %v", names)
	}
	if names[0] != "valid-name" || names[1] != "good-name" {
		t.Errorf("expected [valid-name, good-name], got %v", names)
	}
}

func TestParseThemeFile_Empty(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	content := "# just a comment\n\n"
	path := filepath.Join(tmpDir, "empty.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	_, err = ParseThemeFile(path)
	if err == nil {
		t.Error("expected error for empty theme file")
	}
}

func TestResolveThemeNames_Builtin(t *testing.T) {
	t.Parallel()
	names, err := ResolveThemeNames("/nonexistent", "mad-max")
	if err != nil {
		t.Fatalf("ResolveThemeNames error: %v", err)
	}
	if len(names) != 50 {
		t.Errorf("expected 50 names, got %d", len(names))
	}
}

func TestResolveThemeNames_Custom(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-resolve-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create theme file
	themesDir := filepath.Join(tmpDir, "settings", "themes")
	if err := os.MkdirAll(themesDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := "alpha\nbeta-name\ngamma-ray\ndelta-force\n"
	if err := os.WriteFile(filepath.Join(themesDir, "test-theme.txt"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	names, err := ResolveThemeNames(tmpDir, "test-theme")
	if err != nil {
		t.Fatalf("ResolveThemeNames error: %v", err)
	}
	if len(names) != 4 {
		t.Errorf("expected 4 names, got %d: %v", len(names), names)
	}
}

func TestResolveThemeNames_NotFound(t *testing.T) {
	t.Parallel()
	_, err := ResolveThemeNames("/nonexistent", "no-such-theme")
	if err == nil {
		t.Error("expected error for missing theme")
	}
}

func TestListAllThemes(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-list-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create a custom theme
	themesDir := filepath.Join(tmpDir, "settings", "themes")
	if err := os.MkdirAll(themesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "custom-one.txt"), []byte("alpha\nbeta-name\ngamma-ray\n"), 0644); err != nil {
		t.Fatal(err)
	}

	themes := ListAllThemes(tmpDir)

	// Should have 3 built-in + 1 custom = 4
	if len(themes) != 4 {
		t.Fatalf("expected 4 themes, got %d: %v", len(themes), themes)
	}

	// Find custom theme
	found := false
	for _, ti := range themes {
		if ti.Name == "custom-one" {
			found = true
			if !ti.IsCustom {
				t.Error("expected custom-one to be marked as custom")
			}
			if ti.Count != 3 {
				t.Errorf("expected 3 names in custom-one, got %d", ti.Count)
			}
		}
	}
	if !found {
		t.Error("custom-one theme not found in ListAllThemes")
	}
}

func TestIsBuiltinTheme(t *testing.T) {
	t.Parallel()
	if !IsBuiltinTheme("mad-max") {
		t.Error("mad-max should be built-in")
	}
	if !IsBuiltinTheme("minerals") {
		t.Error("minerals should be built-in")
	}
	if IsBuiltinTheme("tolkien") {
		t.Error("tolkien should not be built-in")
	}
}

func TestValidatePoolName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		wantErr bool
	}{
		{"furiosa", false},
		{"beta-name", false},
		{"alpha123", false},
		{"abc", true},   // too short
		{"ab", true},    // too short
		{"", true},      // empty
		{"UPPER", true}, // uppercase
		{"has space", true},
		{"witness", true},  // reserved
		{"refinery", true}, // reserved
		{"valid-name", false},
	}
	for _, tc := range tests {
		err := ValidatePoolName(tc.name)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidatePoolName(%q) error=%v, wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}

func TestSetTheme_Custom(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-settheme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create custom theme file
	themesDir := filepath.Join(tmpDir, "settings", "themes")
	if err := os.MkdirAll(themesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "tolkien.txt"), []byte("aragorn\nlegolas\ngimli-son\ngandalf\n"), 0644); err != nil {
		t.Fatal(err)
	}

	pool := NewNamePool(tmpDir, "testrig")
	pool.SetTownRoot(tmpDir)

	if err := pool.SetTheme("tolkien"); err != nil {
		t.Fatalf("SetTheme error: %v", err)
	}
	if pool.GetTheme() != "tolkien" {
		t.Errorf("expected theme tolkien, got %s", pool.GetTheme())
	}
}

func TestCustomTheme_Allocation(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-alloc-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create custom theme file
	themesDir := filepath.Join(tmpDir, "settings", "themes")
	if err := os.MkdirAll(themesDir, 0755); err != nil {
		t.Fatal(err)
	}
	names := "aragorn\nlegolas\ngimli-son\ngandalf\nfrodo-baggins\nsamwise\n"
	if err := os.WriteFile(filepath.Join(themesDir, "tolkien.txt"), []byte(names), 0644); err != nil {
		t.Fatal(err)
	}

	// Create pool with custom theme
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "tolkien", nil, 10)
	pool.SetTownRoot(tmpDir)

	// Allocate should return custom theme names
	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "aragorn" {
		t.Errorf("expected aragorn, got %s", name)
	}

	name, _ = pool.Allocate()
	if name != "legolas" {
		t.Errorf("expected legolas, got %s", name)
	}
}

func TestSaveCustomTheme(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-save-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	names := []string{"aragorn", "legolas", "gimli-son"}
	if err := SaveCustomTheme(tmpDir, "tolkien", names); err != nil {
		t.Fatalf("SaveCustomTheme error: %v", err)
	}

	// Re-read and verify
	loaded, err := ParseThemeFile(filepath.Join(tmpDir, "settings", "themes", "tolkien.txt"))
	if err != nil {
		t.Fatalf("ParseThemeFile error: %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("expected 3 names, got %d", len(loaded))
	}
	for i, name := range names {
		if loaded[i] != name {
			t.Errorf("loaded[%d] = %q, expected %q", i, loaded[i], name)
		}
	}
}

func TestSaveCustomTheme_AppendName(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-append-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create initial theme
	initial := []string{"aragorn", "legolas", "gimli-son"}
	if err := SaveCustomTheme(tmpDir, "tolkien", initial); err != nil {
		t.Fatalf("SaveCustomTheme error: %v", err)
	}

	// Read back, append, save again (simulates what `gt namepool add` does)
	existing, err := ResolveThemeNames(tmpDir, "tolkien")
	if err != nil {
		t.Fatalf("ResolveThemeNames error: %v", err)
	}
	updated := append(existing, "gandalf")
	if err := SaveCustomTheme(tmpDir, "tolkien", updated); err != nil {
		t.Fatalf("SaveCustomTheme (append) error: %v", err)
	}

	// Verify the theme now has 4 names
	final, err := ResolveThemeNames(tmpDir, "tolkien")
	if err != nil {
		t.Fatalf("ResolveThemeNames error: %v", err)
	}
	if len(final) != 4 {
		t.Fatalf("expected 4 names after append, got %d: %v", len(final), final)
	}
	if final[3] != "gandalf" {
		t.Errorf("expected gandalf at index 3, got %s", final[3])
	}

	// Verify pool allocation uses the updated theme
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "tolkien", nil, 10)
	pool.SetTownRoot(tmpDir)
	for i, expected := range []string{"aragorn", "legolas", "gimli-son", "gandalf"} {
		name, err := pool.Allocate()
		if err != nil {
			t.Fatalf("Allocate error: %v", err)
		}
		if name != expected {
			t.Errorf("allocation %d: expected %s, got %s", i, expected, name)
		}
	}
}

func TestSaveCustomTheme_BuiltinConflict(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-save-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	err = SaveCustomTheme(tmpDir, "mad-max", []string{"test-name"})
	if err == nil {
		t.Error("expected error when creating theme that conflicts with built-in")
	}
}

func TestDeleteCustomTheme(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-delete-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create then delete
	names := []string{"aragorn", "legolas", "gimli-son"}
	if err := SaveCustomTheme(tmpDir, "tolkien", names); err != nil {
		t.Fatalf("SaveCustomTheme error: %v", err)
	}

	if err := DeleteCustomTheme(tmpDir, "tolkien"); err != nil {
		t.Fatalf("DeleteCustomTheme error: %v", err)
	}

	// Verify gone
	path := filepath.Join(tmpDir, "settings", "themes", "tolkien.txt")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("expected theme file to be deleted")
	}
}

func TestDeleteCustomTheme_BuiltinRefused(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-delete-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	err = DeleteCustomTheme(tmpDir, "mad-max")
	if err == nil {
		t.Error("expected error when deleting built-in theme")
	}
}

func TestFindRigsUsingTheme(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-findrig-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create mayor/rigs.json with two rigs
	mayorDir := filepath.Join(tmpDir, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigsJSON := `{"version":1,"rigs":{"rig-alpha":{},"rig-beta":{},"rig-gamma":{}}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(rigsJSON), 0644); err != nil {
		t.Fatal(err)
	}

	// rig-alpha uses "tolkien" theme
	alphaSettings := filepath.Join(tmpDir, "rig-alpha", "settings")
	if err := os.MkdirAll(alphaSettings, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alphaSettings, "config.json"), []byte(`{"namepool":{"style":"tolkien"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	// rig-beta uses "mad-max" theme
	betaSettings := filepath.Join(tmpDir, "rig-beta", "settings")
	if err := os.MkdirAll(betaSettings, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(betaSettings, "config.json"), []byte(`{"namepool":{"style":"mad-max"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	// rig-gamma carries a key the rig settings type does not declare, so the
	// strict loader rejects the file and its style never counts (gt-y3pgh.2.7).
	gammaSettings := filepath.Join(tmpDir, "rig-gamma", "settings")
	if err := os.MkdirAll(gammaSettings, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gammaSettings, "config.json"), []byte(`{"namepool":{"style":"tolkien"},"undeclared_key":true}`), 0644); err != nil {
		t.Fatal(err)
	}

	// Should find rig-alpha using tolkien, and not rig-gamma
	using := FindRigsUsingTheme(tmpDir, "tolkien")
	if len(using) != 1 || using[0] != "rig-alpha" {
		t.Errorf("expected [rig-alpha], got %v", using)
	}

	// Should find rig-beta using mad-max
	using = FindRigsUsingTheme(tmpDir, "mad-max")
	if len(using) != 1 || using[0] != "rig-beta" {
		t.Errorf("expected [rig-beta], got %v", using)
	}

	// Should find nothing for unused theme
	using = FindRigsUsingTheme(tmpDir, "unused-theme")
	if len(using) != 0 {
		t.Errorf("expected empty, got %v", using)
	}
}

func TestDeleteCustomTheme_NotFound(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-delete-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	err = DeleteCustomTheme(tmpDir, "nonexistent")
	if err == nil {
		t.Error("expected error when deleting nonexistent theme")
	}
}

func TestDeleteCustomTheme_PathTraversal(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-delete-traversal-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// ValidatePoolName should reject path traversal attempts
	err = ValidatePoolName("../../etc/passwd")
	if err == nil {
		t.Error("expected ValidatePoolName to reject path traversal")
	}

	err = ValidatePoolName("../secret")
	if err == nil {
		t.Error("expected ValidatePoolName to reject path with dots")
	}
}

func TestAppendToCustomTheme(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-append-atomic-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create initial theme
	initial := []string{"aragorn", "legolas", "gimli-son"}
	if err := SaveCustomTheme(tmpDir, "tolkien", initial); err != nil {
		t.Fatalf("SaveCustomTheme error: %v", err)
	}

	// Append a new name
	alreadyExists, err := AppendToCustomTheme(tmpDir, "tolkien", "gandalf")
	if err != nil {
		t.Fatalf("AppendToCustomTheme error: %v", err)
	}
	if alreadyExists {
		t.Error("expected alreadyExists=false for new name")
	}

	// Append a duplicate
	alreadyExists, err = AppendToCustomTheme(tmpDir, "tolkien", "aragorn")
	if err != nil {
		t.Fatalf("AppendToCustomTheme error: %v", err)
	}
	if !alreadyExists {
		t.Error("expected alreadyExists=true for duplicate name")
	}

	// Verify final state
	names, err := ResolveThemeNames(tmpDir, "tolkien")
	if err != nil {
		t.Fatalf("ResolveThemeNames error: %v", err)
	}
	if len(names) != 4 {
		t.Fatalf("expected 4 names, got %d: %v", len(names), names)
	}
	if names[3] != "gandalf" {
		t.Errorf("expected gandalf at index 3, got %s", names[3])
	}
}

func TestParseThemeFile_MaxSize(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-maxsize-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Generate a file with MaxThemeNames+1 valid names
	var sb strings.Builder
	for i := 0; i <= MaxThemeNames; i++ {
		fmt.Fprintf(&sb, "name-%06d\n", i)
	}
	path := filepath.Join(tmpDir, "huge.txt")
	if err := os.WriteFile(path, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}

	_, err = ParseThemeFile(path)
	if err == nil {
		t.Errorf("expected error when theme file exceeds %d names", MaxThemeNames)
	}
	if !strings.Contains(err.Error(), "exceeds maximum") {
		t.Errorf("expected 'exceeds maximum' error, got: %v", err)
	}
}

func TestThemeFile_DeletedRefusesAllocation(t *testing.T) {
	t.Parallel()
	tmpDir, err := os.MkdirTemp("", "namepool-deleted-theme-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Create a custom theme file
	themesDir := filepath.Join(tmpDir, "settings", "themes")
	if err := os.MkdirAll(themesDir, 0755); err != nil {
		t.Fatal(err)
	}
	themePath := filepath.Join(themesDir, "ephemeral.txt")
	if err := os.WriteFile(themePath, []byte("alpha-one\nbeta-two\ngamma-three\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create pool pointing at custom theme
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "ephemeral", nil, 10)
	pool.SetTownRoot(tmpDir)

	// Verify custom theme works
	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate error: %v", err)
	}
	if name != "alpha-one" {
		t.Errorf("expected alpha-one, got %s", name)
	}
	pool.Release(name)

	// Delete the theme file out from under the pool
	if err := os.Remove(themePath); err != nil {
		t.Fatal(err)
	}

	// The pool refuses: a built-in name is shared across rigs, so it is never
	// drawn in place of the missing theme.
	pool.Reset()
	name, err = pool.Allocate()
	if !errors.Is(err, ErrThemeUnresolved) {
		t.Fatalf("Allocate after the theme file was deleted = %q, %v; want ErrThemeUnresolved", name, err)
	}
	if name != "" {
		t.Errorf("Allocate drew %q with the theme unresolved, want no name", name)
	}
}

// A name drawn while its theme resolved is freed by Release even after the theme
// file goes missing: the theme is no longer needed to clear the in-use mark, and
// a name left marked in use would stay unavailable for good (gt-pno1e6).
func TestThemeFile_ReleaseClearsInUseWhenThemeIsUnresolved(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	themePath := filepath.Join(townRoot, "settings", "themes", "ephemeral.txt")
	writeNamepoolFile(t, themePath, "alpha-one\nbeta-two\ngamma-three\n")

	pool := NewNamePoolWithConfig(filepath.Join(townRoot, "alpha"), "alpha", "ephemeral", nil, 10)
	pool.SetTownRoot(townRoot)
	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if !pool.IsInUse(name) {
		t.Fatalf("Allocate did not mark %q in use", name)
	}

	if err := os.Remove(themePath); err != nil {
		t.Fatal(err)
	}
	pool.Release(name)

	if pool.IsInUse(name) {
		t.Errorf("Release left %q in use with its theme unresolved", name)
	}
}

// A style with no theme file refuses, and the error names the rig, the style and
// the file the pool looked for. A style that is not built-in and has no town
// root to look in refuses too.
func TestThemeFile_MissingStyleRefusesNamingRigStyleAndPath(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	wantPath := filepath.Join(tmpDir, "settings", "themes", "gone.txt")

	t.Run("theme file absent", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(tmpDir, "alpha", "gone", nil, 10)
		pool.SetTownRoot(tmpDir)
		_, err := pool.Allocate()
		if !errors.Is(err, ErrThemeUnresolved) {
			t.Fatalf("Allocate = %v, want ErrThemeUnresolved", err)
		}
		for _, want := range []string{"alpha", `"gone"`, wantPath} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %q", err, want)
			}
		}
	})

	t.Run("theme file has no valid names", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		themesDir := filepath.Join(townRoot, "settings", "themes")
		if err := os.MkdirAll(themesDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(themesDir, "empty.txt"), []byte("# nothing here\n"), 0644); err != nil {
			t.Fatal(err)
		}
		pool := NewNamePoolWithConfig(townRoot, "alpha", "empty", nil, 10)
		pool.SetTownRoot(townRoot)
		if _, err := pool.Allocate(); !errors.Is(err, ErrThemeUnresolved) {
			t.Fatalf("Allocate = %v, want ErrThemeUnresolved for a theme file with no names", err)
		}
	})

	t.Run("no town root to look in", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(tmpDir, "alpha", "gone", nil, 10)
		_, err := pool.Allocate()
		if !errors.Is(err, ErrThemeUnresolved) {
			t.Fatalf("Allocate = %v, want ErrThemeUnresolved", err)
		}
		if !strings.Contains(err.Error(), "no town root") {
			t.Errorf("error %q does not say the town root is missing", err)
		}
	})
}

// A built-in style still resolves, with or without a town root or a theme file.
func TestThemeFile_BuiltinStillResolves(t *testing.T) {
	t.Parallel()
	for _, theme := range []string{"mad-max", "minerals", "wasteland"} {
		t.Run(theme, func(t *testing.T) {
			t.Parallel()
			pool := NewNamePoolWithConfig(t.TempDir(), "alpha", theme, nil, 10)
			name, err := pool.Allocate()
			if err != nil {
				t.Fatalf("Allocate: %v", err)
			}
			if want := BuiltinThemes[theme][0]; name != want {
				t.Errorf("Allocate = %q, want the first %s name %q", name, theme, want)
			}
		})
	}
}

// EffectiveTheme is what the dashboard labels a rig with, so each case also
// builds the pool the manager builds for the same rig and holds the two
// together: a theme the page names but the pool does not draw from would send
// the operator looking in the wrong rig (gt-yieek).
func TestEffectiveTheme(t *testing.T) {
	t.Parallel()

	settings := func(t *testing.T, rigPath, body string) {
		t.Helper()
		dir := filepath.Join(rigPath, "settings")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("making settings dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o644); err != nil {
			t.Fatalf("writing rig settings: %v", err)
		}
	}
	harborTheme := func(t *testing.T, town string) {
		t.Helper()
		themes := filepath.Join(town, "settings", "themes")
		if err := os.MkdirAll(themes, 0o755); err != nil {
			t.Fatalf("making themes dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(themes, "harbor.txt"), []byte("anchor\nberth\nchannel\n"), 0o644); err != nil {
			t.Fatalf("writing theme file: %v", err)
		}
	}

	tests := []struct {
		name     string
		rigName  string
		write    func(t *testing.T, town, rigPath string)
		want     string   // the theme reported; "" for an explicit name list
		wantHash bool     // the theme is the rig-name hash
		list     []string // the rig's own names, for the explicit-list cases
	}{
		{
			name:    "built-in style",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				settings(t, rigPath, `{"namepool": {"style": "minerals"}}`)
			},
			want: "minerals",
		},
		{
			name:    "custom theme file",
			rigName: "harbor",
			write: func(t *testing.T, town, rigPath string) {
				settings(t, rigPath, `{"namepool": {"style": "harbor"}}`)
				harborTheme(t, town)
			},
			want: "harbor",
		},
		{
			name:    "explicit namepool names",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				settings(t, rigPath, `{"namepool": {"names": ["anchor", "berth"]}}`)
			},
			list: []string{"anchor", "berth"},
		},
		{
			name:    "explicit namepool names beat a style set beside them",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				settings(t, rigPath, `{"namepool": {"style": "minerals", "names": ["anchor", "berth"]}}`)
			},
			list: []string{"anchor", "berth"},
		},
		{
			name:    "explicit namepool names beat a custom theme file beside them",
			rigName: "harbor",
			write: func(t *testing.T, town, rigPath string) {
				settings(t, rigPath, `{"namepool": {"style": "harbor", "names": ["anchor", "berth"]}}`)
				harborTheme(t, town)
			},
			list: []string{"anchor", "berth"},
		},
		{
			name:    "rig config polecat_names",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				body := `{"type": "rig", "version": 1, "name": "harbor", "polecat_names": ["anchor", "berth"]}`
				if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(body), 0o644); err != nil {
					t.Fatalf("writing rig config: %v", err)
				}
			},
			list: []string{"anchor", "berth"},
		},
		{
			name:    "namepool block with nothing set",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				settings(t, rigPath, `{"namepool": {}}`)
			},
			want: DefaultTheme,
		},
		{
			name:     "rig-name hash",
			rigName:  "harbor",
			write:    func(t *testing.T, _, _ string) {},
			wantHash: true,
		},
		{
			name:    "settings that do not decode",
			rigName: "harbor",
			write: func(t *testing.T, _, rigPath string) {
				settings(t, rigPath, `{"namepool": {`)
			},
			wantHash: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			town := t.TempDir()
			rigPath := filepath.Join(town, tc.rigName)
			if err := os.MkdirAll(rigPath, 0o755); err != nil {
				t.Fatalf("making rig dir: %v", err)
			}
			tc.write(t, town, rigPath)

			want := tc.want
			if tc.wantHash {
				want = ThemeForRig(tc.rigName)
			}
			if got := EffectiveTheme(rigPath, tc.rigName); got != want {
				t.Errorf("EffectiveTheme = %q, want %q", got, want)
			}

			pool := newManager(&rig.Rig{Name: tc.rigName, Path: rigPath}, nil, nil, nil).namePool
			wantNames := tc.list
			if want != "" {
				if got := pool.GetTheme(); got != want {
					t.Errorf("pool theme = %q, want the reported %q", got, want)
				}
				names, err := ResolveThemeNames(town, want)
				if err != nil {
					t.Fatalf("ResolveThemeNames(%q): %v", want, err)
				}
				wantNames = names
			}
			draws, err := pool.themeNames()
			if err != nil {
				t.Fatalf("themeNames: %v", err)
			}
			if got, wantList := strings.Join(draws, ","), strings.Join(filterReservedNames(wantNames), ","); got != wantList {
				t.Errorf("pool draws %q, want %q", got, wantList)
			}
		})
	}
}

func TestNamePool_AllocateForBindsName(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	name, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if name != "furiosa" {
		t.Fatalf("AllocateFor drew %q, want furiosa", name)
	}
	if got := pool.ModelOf(name); got != "claude-sonnet" {
		t.Errorf("ModelOf(%q) = %q, want claude-sonnet", name, got)
	}
}

// TestNamePool_FreedNameReturnsOnlyToItsModel pins the naming decision
// (gt-m9dty): names are kept as separate lists per model, so a freed Sonnet
// name is drawn by the next Sonnet seat and never by another model.
func TestNamePool_FreedNameReturnsOnlyToItsModel(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	sonnetName, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor(sonnet): %v", err)
	}
	flashName, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash): %v", err)
	}
	if sonnetName != "furiosa" || flashName != "nux" {
		t.Fatalf("allocation = %q, %q; want furiosa, nux", sonnetName, flashName)
	}

	pool.Release(sonnetName)

	// Furiosa is free, but bound to Sonnet: flash draws past it.
	next, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash) after release: %v", err)
	}
	if next == sonnetName {
		t.Fatalf("flash was handed %q, a name bound to claude-sonnet", next)
	}
	if next != "slit" {
		t.Fatalf("flash drew %q, want slit", next)
	}

	back, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor(sonnet) after release: %v", err)
	}
	if back != sonnetName {
		t.Fatalf("sonnet drew %q, want its freed name %q", back, sonnetName)
	}
}

// TestNamePool_UnboundAllocateLeavesNamesForModels: a caller that names no
// model (pool init, an identity add) draws only names no model has claimed.
func TestNamePool_UnboundAllocateLeavesNamesForModels(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, 2)

	for _, model := range []string{"claude-sonnet", "deepseek-flash"} {
		if _, err := pool.AllocateFor(model); err != nil {
			t.Fatalf("AllocateFor(%s): %v", model, err)
		}
	}

	name, err := pool.Allocate()
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if name != "3" {
		t.Fatalf("Allocate drew %q, want overflow 3: both themed names are bound", name)
	}
}

func TestNamePool_BindingSurvivesLoad(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	name, err := pool.AllocateFor("Claude-Sonnet")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if err := pool.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := reloaded.ModelOf(name); got != "claude-sonnet" {
		t.Fatalf("ModelOf(%q) after reload = %q, want claude-sonnet", name, got)
	}
	// InUse is derived from the filesystem, so the reloaded pool must not hand
	// the name back to another model even though nothing marks it in use.
	other, err := reloaded.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash): %v", err)
	}
	if other == name {
		t.Fatalf("flash was handed %q, a name bound to claude-sonnet across a restart", name)
	}
}

func TestNamePool_BindRefusesAnotherModel(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, DefaultPoolSize)

	if _, err := pool.AllocateFor("claude-sonnet"); err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if err := pool.Bind("furiosa", "deepseek-flash"); err == nil {
		t.Fatal("Bind moved a name to a second model; want a refusal")
	}
	if got := pool.ModelOf("furiosa"); got != "claude-sonnet" {
		t.Fatalf("ModelOf(furiosa) = %q after refused rebind, want claude-sonnet", got)
	}
	// The same model under different case or spacing is the same model.
	if err := pool.Bind("furiosa", " claude-sonnet "); err != nil {
		t.Fatalf("Bind to the same model: %v", err)
	}
}

// TestNamePool_OverflowNamesAreNotBound: an overflow name is drawn once and
// never handed out again, so binding it would only grow the state file
// forever (gt-m9dty).
func TestNamePool_OverflowNamesAreNotBound(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	pool := NewNamePoolWithConfig(tmpDir, "testrig", "mad-max", nil, 1)

	if _, err := pool.AllocateFor("claude-sonnet"); err != nil {
		t.Fatalf("AllocateFor(sonnet): %v", err)
	}
	overflow, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash): %v", err)
	}
	if overflow != "2" {
		t.Fatalf("AllocateFor drew %q, want overflow 2", overflow)
	}
	if got := pool.ModelOf(overflow); got != "" {
		t.Fatalf("ModelOf(%q) = %q; overflow names are not bound", overflow, got)
	}
	if err := pool.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(tmpDir, ".runtime", "namepool-state.json"))
	if err != nil {
		t.Fatalf("reading pool state: %v", err)
	}
	if strings.Contains(string(data), "deepseek-flash") {
		t.Fatalf("the overflow name's model was persisted; bindings would grow without bound:\n%s", data)
	}
}

func TestNamePool_SeatNamesAreAllocatedToTheirAgent(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel", "merlin"}})

	first, err := pool.AllocateFor("claude-haiku")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	second, err := pool.AllocateFor("Claude-Haiku")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if first != "kestrel" || second != "merlin" {
		t.Fatalf("haiku drew %q, %q; want kestrel, merlin", first, second)
	}
	for _, name := range []string{first, second} {
		if got := pool.ModelOf(name); got != "claude-haiku" {
			t.Errorf("ModelOf(%q) = %q, want claude-haiku", name, got)
		}
	}
}

func TestNamePool_SeatNameIsNeverAllocatedToAnotherAgent(t *testing.T) {
	t.Parallel()
	// Furiosa is a themed name; the haiku seat lists it, so it is haiku's alone.
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel", "furiosa"}})

	for _, model := range []string{"claude-sonnet", "deepseek-flash", ""} {
		for i := 0; i < 3; i++ {
			name, err := pool.AllocateFor(model)
			if err != nil {
				t.Fatalf("AllocateFor(%q): %v", model, err)
			}
			if name == "kestrel" || name == "furiosa" {
				t.Fatalf("AllocateFor(%q) drew %q, a name the haiku seat lists", model, name)
			}
		}
	}
	if err := pool.Bind("kestrel", "claude-sonnet"); err == nil {
		t.Fatal("Bind gave haiku's listed name to sonnet; want a refusal")
	}
	if err := pool.Bind("kestrel", "claude-haiku"); err != nil {
		t.Fatalf("Bind to the listing seat: %v", err)
	}
}

func TestNamePool_BoundSeatNameComesBackOnlyToItsAgent(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel", "merlin"}})

	name, err := pool.AllocateFor("claude-haiku")
	if err != nil || name != "kestrel" {
		t.Fatalf("AllocateFor = %q, %v; want kestrel", name, err)
	}
	pool.Release(name)

	other, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor(sonnet): %v", err)
	}
	if other == "kestrel" {
		t.Fatal("a freed bound name went to another agent")
	}
	back, err := pool.AllocateFor("claude-haiku")
	if err != nil || back != "kestrel" {
		t.Fatalf("haiku drew %q, %v; want its freed name kestrel", back, err)
	}
}

func TestNamePool_SeatWithoutListUsesThemedDefault(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel"}})

	name, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if name != "furiosa" {
		t.Fatalf("a seat with no list drew %q, want the themed default furiosa", name)
	}
	if got := pool.ModelOf(name); got != "deepseek-flash" {
		t.Errorf("ModelOf(%q) = %q, want deepseek-flash", name, got)
	}
}

func TestNamePool_SpentSeatListFallsBackToThemedDefault(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel"}})

	if _, err := pool.AllocateFor("claude-haiku"); err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	name, err := pool.AllocateFor("claude-haiku")
	if err != nil {
		t.Fatalf("AllocateFor with a spent list: %v", err)
	}
	if name != "furiosa" {
		t.Fatalf("a spent list drew %q, want the themed default furiosa", name)
	}
}

func TestNamePool_ExistingBindingsSurviveSeatNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// A pool state written before any seat lists its names.
	old := NewNamePoolWithConfig(dir, "testrig", "mad-max", nil, DefaultPoolSize)
	if err := old.Bind("furiosa", "claude-sonnet"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if err := old.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// The haiku seat now lists furiosa, but the binding keeps it with sonnet.
	pool := NewNamePoolWithConfig(dir, "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"furiosa", "kestrel"}})
	if err := pool.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := pool.ModelOf("furiosa"); got != "claude-sonnet" {
		t.Fatalf("ModelOf(furiosa) = %q after Load, want claude-sonnet", got)
	}
	haiku, err := pool.AllocateFor("claude-haiku")
	if err != nil || haiku != "kestrel" {
		t.Fatalf("haiku drew %q, %v; want kestrel, not the name bound to sonnet", haiku, err)
	}
	sonnet, err := pool.AllocateFor("claude-sonnet")
	if err != nil || sonnet != "furiosa" {
		t.Fatalf("sonnet drew %q, %v; want its bound furiosa", sonnet, err)
	}
}

func TestNamePool_SeatNamesAreNotPersisted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pool := NewNamePoolWithConfig(dir, "testrig", "mad-max", nil, DefaultPoolSize)
	pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel"}})
	if _, err := pool.AllocateFor("claude-haiku"); err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	if err := pool.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".runtime", "namepool-state.json"))
	if err != nil {
		t.Fatalf("reading pool state: %v", err)
	}
	if strings.Contains(string(data), "seat") {
		t.Fatalf("seat lists are configuration and must not reach the state file:\n%s", data)
	}
}

// TestNamePool_ResetClearsBindings pins that Reset frees a bound name for
// any model: the binding goes with the name, not just the in-use mark.
func TestNamePool_ResetClearsBindings(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)

	name, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor: %v", err)
	}
	pool.Reset()

	if got := pool.ModelOf(name); got != "" {
		t.Errorf("ModelOf(%q) after Reset = %q, want unbound", name, got)
	}
	if pool.ActiveCount() != 0 {
		t.Errorf("ActiveCount after Reset = %d, want 0", pool.ActiveCount())
	}
	next, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash) after Reset: %v", err)
	}
	if next != name {
		t.Fatalf("flash drew %q after Reset, want the freed %q", next, name)
	}
	if got := pool.ModelOf(name); got != "deepseek-flash" {
		t.Errorf("ModelOf(%q) = %q, want deepseek-flash", name, got)
	}
}

// TestNamePool_InUseBeforeRuleStaysUnbound pins that a name already in use
// when reconcile runs carries no binding. It stays out of reach while in use
// and becomes anyone's once released.
func TestNamePool_InUseBeforeRuleStaysUnbound(t *testing.T) {
	t.Parallel()
	pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
	pool.Reconcile([]string{"furiosa"})

	if got := pool.ModelOf("furiosa"); got != "" {
		t.Fatalf("ModelOf(furiosa) after reconcile = %q, want unbound", got)
	}
	sonnet, err := pool.AllocateFor("claude-sonnet")
	if err != nil {
		t.Fatalf("AllocateFor(sonnet): %v", err)
	}
	if sonnet != "nux" {
		t.Fatalf("sonnet drew %q while furiosa is in use, want nux", sonnet)
	}

	pool.Release("furiosa")
	flash, err := pool.AllocateFor("deepseek-flash")
	if err != nil {
		t.Fatalf("AllocateFor(flash) after release: %v", err)
	}
	if flash != "furiosa" {
		t.Fatalf("flash drew %q after release, want furiosa", flash)
	}
	if got := pool.ModelOf("furiosa"); got != "deepseek-flash" {
		t.Errorf("ModelOf(furiosa) = %q, want deepseek-flash", got)
	}
}

func TestSameModel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want bool
	}{
		{"claude-sonnet", "claude-sonnet", true},
		{"Claude-Sonnet", "claude-sonnet", true},
		{" deepseek-flash ", "deepseek-flash", true},
		{"claude-sonnet", "claude-haiku", false},
		{"", "", true},
	}
	for _, tt := range tests {
		if got := sameModel(tt.a, tt.b); got != tt.want {
			t.Errorf("sameModel(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

// UnresolvedTheme names the style a rig's polecat names cannot be drawn from, with
// the pool's own refusal. A rig on a built-in style, on an explicit name list, or
// on a custom style whose file resolves has nothing unresolved.
func TestThemeFile_UnresolvedThemeReportsOnlyAMissingStyle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		settings  string
		themeFile string
		wantTheme string
		wantErr   bool
	}{
		{"missing custom style", `{"namepool":{"style":"gone"}}`, "", "gone", true},
		{"custom style with its file", `{"namepool":{"style":"here"}}`, "here", "", false},
		{"built-in style", `{"namepool":{"style":"minerals"}}`, "", "", false},
		{"explicit name list", `{"namepool":{"names":["alpha-one"]}}`, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			rigPath := filepath.Join(townRoot, "alpha")
			writeNamepoolFile(t, filepath.Join(rigPath, "settings", "config.json"), tc.settings)
			if tc.themeFile != "" {
				writeNamepoolFile(t, filepath.Join(townRoot, "settings", "themes", tc.themeFile+".txt"), "alpha-one\n")
			}

			theme, err := UnresolvedTheme(townRoot, rigPath, "alpha")
			if theme != tc.wantTheme {
				t.Errorf("UnresolvedTheme theme = %q, want %q", theme, tc.wantTheme)
			}
			if got := err != nil; got != tc.wantErr {
				t.Fatalf("UnresolvedTheme err = %v, want an error: %v", err, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, ErrThemeUnresolved) {
				t.Errorf("err = %v, want ErrThemeUnresolved", err)
			}
		})
	}
}

func writeNamepoolFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNamePoolAvoid pins the allocator's skip of a name the caller reports
// unusable (gt-1sj0qy): the draw passes it over, leaving it free and unbound,
// and takes it once the caller stops avoiding it. The manager row is the path
// the hand sling allocates on (gt-mfnsho), where the caller installs the
// avoider through Manager.SetNameAvoider.
func TestNamePoolAvoid(t *testing.T) {
	t.Parallel()

	t.Run("theme skips the avoided name", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
		avoided := "furiosa"
		pool.setNameAvoider(func(name string) bool { return name == avoided })

		name, err := pool.AllocateFor("claude-sonnet")
		if err != nil {
			t.Fatalf("AllocateFor: %v", err)
		}
		if name != "nux" {
			t.Fatalf("drew %q, want the second themed name nux", name)
		}
		if pool.IsInUse(avoided) {
			t.Errorf("%q is marked in use after being skipped", avoided)
		}
		if got := pool.ModelOf(avoided); got != "" {
			t.Errorf("ModelOf(%q) = %q after being skipped, want unbound", avoided, got)
		}

		pool.setNameAvoider(nil)
		back, err := pool.AllocateFor("claude-sonnet")
		if err != nil {
			t.Fatalf("AllocateFor after clearing the avoider: %v", err)
		}
		if back != avoided {
			t.Fatalf("drew %q after clearing the avoider, want the freed %q", back, avoided)
		}
	})

	t.Run("nil avoid changes nothing", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)

		for i, want := range []string{"furiosa", "nux", "slit"} {
			got, err := pool.AllocateFor("claude-sonnet")
			if err != nil {
				t.Fatalf("AllocateFor #%d: %v", i+1, err)
			}
			if got != want {
				t.Fatalf("AllocateFor #%d drew %q, want %q", i+1, got, want)
			}
		}
	})

	t.Run("seat list skips the avoided name", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, DefaultPoolSize)
		pool.SetSeatNames(map[string][]string{"claude-haiku": {"kestrel", "mica"}})
		pool.setNameAvoider(func(name string) bool { return name == "kestrel" })

		name, err := pool.AllocateFor("claude-haiku")
		if err != nil {
			t.Fatalf("AllocateFor: %v", err)
		}
		if name != "mica" {
			t.Fatalf("drew %q, want the seat's next listed name mica", name)
		}
		if pool.IsInUse("kestrel") {
			t.Errorf("kestrel is marked in use after being skipped")
		}
		if got := pool.ModelOf("kestrel"); got != "" {
			t.Errorf("ModelOf(kestrel) = %q after being skipped, want unbound", got)
		}
	})

	t.Run("overflow is not avoided", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "mad-max", nil, 1)
		pool.setNameAvoider(func(name string) bool { return name == "furiosa" })

		name, err := pool.Allocate()
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		if name != "2" {
			t.Fatalf("drew %q, want overflow 2 when the only themed name is avoided", name)
		}
	})

	t.Run("manager reaches AllocateName", func(t *testing.T) {
		t.Parallel()
		mgr, _, _, _ := canonicalRig(t)
		names, err := mgr.GetNamePool().themeNames()
		if err != nil {
			t.Fatalf("theme names: %v", err)
		}
		if len(names) < 2 {
			t.Fatalf("theme names = %v, want at least two to tell an avoided draw from the next", names)
		}
		mgr.SetNameAvoider(func(name string) bool { return name == names[0] })

		name, err := mgr.AllocateName()
		if err != nil {
			t.Fatalf("AllocateName: %v", err)
		}
		if name != names[1] {
			t.Fatalf("AllocateName drew %q, want the next free name %q", name, names[1])
		}
	})
}

// TestDrawableNames pins the read a seat-name check makes (gt-f80c0w).
func TestDrawableNames(t *testing.T) {
	t.Parallel()
	t.Run("first MaxSize themed names plus a seat name", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "units", []string{"alpha-one", "bravo-two", "charlie-three"}, 2)
		pool.SetSeatNames(map[string][]string{"claude-haiku": {"delta-four"}})
		names, err := pool.DrawableNames()
		if err != nil {
			t.Fatalf("DrawableNames: %v", err)
		}
		if got := strings.Join(names, ","); got != "alpha-one,bravo-two,delta-four" {
			t.Fatalf("DrawableNames = %v, want the first two themed names and the seat name, sorted", names)
		}
	})
	t.Run("a name in a seat list and the theme appears once, in use and bound", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "units", []string{"alpha-one", "bravo-two", "charlie-three"}, 2)
		pool.SetSeatNames(map[string][]string{"claude-haiku": {"alpha-one", "delta-four"}})
		if _, err := pool.AllocateFor("claude-haiku"); err != nil {
			t.Fatalf("AllocateFor: %v", err)
		}
		if !pool.IsInUse("alpha-one") || pool.ModelOf("alpha-one") != "claude-haiku" {
			t.Fatalf("alpha-one is not in use and bound to haiku after the draw")
		}
		names, err := pool.DrawableNames()
		if err != nil {
			t.Fatalf("DrawableNames: %v", err)
		}
		if got := strings.Join(names, ","); got != "alpha-one,bravo-two,delta-four" {
			t.Fatalf("DrawableNames = %v, want alpha-one once and still listed", names)
		}
	})
	t.Run("unresolved theme returns no names", func(t *testing.T) {
		t.Parallel()
		pool := NewNamePoolWithConfig(t.TempDir(), "testrig", "no-such-theme", nil, 2)
		pool.SetSeatNames(map[string][]string{"claude-haiku": {"delta-four"}})
		names, err := pool.DrawableNames()
		if !errors.Is(err, ErrThemeUnresolved) {
			t.Fatalf("DrawableNames err = %v, want ErrThemeUnresolved", err)
		}
		if names != nil {
			t.Fatalf("DrawableNames = %v with an unresolved theme, want no names", names)
		}
	})
}
