package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

// skewPinnedDaemon is a daemon over a temp checkout holding body as its pins
// file, or over an ensure seam that fails with ensureErr when it is set.
func skewPinnedDaemon(t *testing.T, body []byte, ensureErr error) *Daemon {
	t.Helper()
	d := imagePinsTestDaemonFor(&Config{TownRoot: t.TempDir()}, io.Discard)
	if ensureErr != nil {
		d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
			return "", ensureErr
		}
		return d
	}
	checkout := t.TempDir()
	path := filepath.Join(checkout, filepath.FromSlash(daemonimage.PinsPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		return checkout, nil
	}
	return d
}

// TestSkewPinnedReadsTheNamedLine: skewPinned returns the commit the pins file
// pins for hm and for om, each its own fixture commit.
func TestSkewPinnedReadsTheNamedLine(t *testing.T) {
	t.Parallel()
	d := skewPinnedDaemon(t, pinsReadFixture(pinsReadPinURL), nil)
	for _, tc := range []struct{ tool, want string }{
		{"hm", pinsReadHMCommit},
		{"om", pinsReadOMCommit},
	} {
		got, err := d.skewPinned(context.Background(), tc.tool)
		if err != nil {
			t.Errorf("skewPinned(%q): %v", tc.tool, err)
		}
		if got != tc.want {
			t.Errorf("skewPinned(%q) = %q, want %q", tc.tool, got, tc.want)
		}
	}
}

// TestSkewPinnedFailures: an unresolvable checkout, a pins file that does not
// parse and a tool the file does not name each return an error and no commit.
func TestSkewPinnedFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		body      []byte
		ensureErr error
		tool      string
	}{
		{name: "a checkout that cannot be resolved", ensureErr: errors.New("rig gastown has no bare repo"), tool: "hm"},
		{name: "a pins file that does not parse", body: []byte("not a pin line\n"), tool: "hm"},
		{name: "a tool the file does not name", body: pinsReadFixture(pinsReadPinURL), tool: "gt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := skewPinnedDaemon(t, tc.body, tc.ensureErr)
			got, err := d.skewPinned(context.Background(), tc.tool)
			if err == nil {
				t.Errorf("skewPinned(%q) = (%q, nil), want an error", tc.tool, got)
			}
			if got != "" {
				t.Errorf("skewPinned(%q) commit = %q, want empty on error", tc.tool, got)
			}
		})
	}
}
