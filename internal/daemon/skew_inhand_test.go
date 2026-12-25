package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

// skewPinnedDaemon is a daemon over a temp checkout that place prepares at the
// pins path, or over an ensure seam that fails with ensureErr when it is set. A
// nil place leaves the checkout with no pins file.
func skewPinnedDaemon(t *testing.T, place func(t *testing.T, path string), ensureErr error) *Daemon {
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
	if place != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		place(t, path)
	}
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		return checkout, nil
	}
	// The refresh-bead list answers empty, so a pin at the installed commit
	// never runs a real bd.
	d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
		return []byte("[]"), nil, nil
	}
	return d
}

// writePinsFile returns a place that writes body at the pins path.
func writePinsFile(body []byte) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSkewPinnedReadsTheNamedLine: skewPinned returns the commit the pins file
// pins for hm and for om, each its own fixture commit.
func TestSkewPinnedReadsTheNamedLine(t *testing.T) {
	t.Parallel()
	d := skewPinnedDaemon(t, writePinsFile(pinsReadFixture(pinsReadPinURL)), nil)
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

// TestSkewPinnedFailures: each failure returns an error with no commit, and the
// error names its cause. Every row but the unresolved checkout also names the
// pins path, so an operator can find the file the error is about.
func TestSkewPinnedFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		place     func(*testing.T, string)
		ensureErr error
		tool      string
		wantIs    error    // the sentinel the error wraps, when there is one
		wantText  []string // substrings the error must carry
	}{
		{
			name:      "a checkout that cannot be resolved",
			ensureErr: errors.New("rig gastown has no bare repo"),
			tool:      "hm",
			wantText:  []string{"rig gastown has no bare repo"},
		},
		{
			name:     "a checkout with no pins file",
			tool:     "hm",
			wantIs:   fs.ErrNotExist,
			wantText: []string{daemonimage.PinsPath},
		},
		{
			name: "a pins path that is a directory",
			place: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			tool:     "hm",
			wantText: []string{daemonimage.PinsPath, "is a directory"},
		},
		{
			name:     "a pins file that does not parse",
			place:    writePinsFile([]byte("not a pin line\n")),
			tool:     "hm",
			wantText: []string{daemonimage.PinsPath, "want \"<name> <url> <commit>\""},
		},
		{
			name:     "a tool the file does not name",
			place:    writePinsFile(pinsReadFixture(pinsReadPinURL)),
			tool:     "gt",
			wantText: []string{daemonimage.PinsPath, "does not name that tool"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := skewPinnedDaemon(t, tc.place, tc.ensureErr)
			got, err := d.skewPinned(context.Background(), tc.tool)
			if err == nil {
				t.Fatalf("skewPinned(%q) = (%q, nil), want an error", tc.tool, got)
			}
			if got != "" {
				t.Errorf("skewPinned(%q) commit = %q, want empty on error", tc.tool, got)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("skewPinned(%q) error = %v, want it to wrap %v", tc.tool, err, tc.wantIs)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("skewPinned(%q) error = %q, want it to contain %q", tc.tool, err, want)
				}
			}
		})
	}
}

// TestSkewInHandByPin: a pin that does not begin with the installed sha is in
// hand, one line naming the tool and the pin's short sha; a pin that begins
// with it is an empty string, for hm and for om.
func TestSkewInHandByPin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, installed string }{
		{"hm", strings.Repeat("a", 40)},
		{"hm", pinsReadHMCommit[:8]},
		{"om", strings.Repeat("a", 40)},
		{"om", pinsReadOMCommit[:12]},
	} {
		t.Run(tc.tool+"/"+tc.installed, func(t *testing.T) {
			t.Parallel()
			d := skewPinnedDaemon(t, writePinsFile(pinsReadFixture(pinsReadPinURL)), nil)
			got, err := d.skewInHand(context.Background(), tc.tool, tc.installed)
			if err != nil {
				t.Fatalf("skewInHand(%q, %q): %v", tc.tool, tc.installed, err)
			}
			pin := map[string]string{"hm": pinsReadHMCommit, "om": pinsReadOMCommit}[tc.tool]
			short := shortOMSHA(pin)
			if strings.HasPrefix(pin, tc.installed) {
				if got != "" {
					t.Errorf("skewInHand(%q, %q) = %q, want empty", tc.tool, tc.installed, got)
				}
				return
			}
			if !strings.Contains(got, tc.tool) || !strings.Contains(got, short) || strings.Contains(got, "\n") {
				t.Errorf("skewInHand(%q, %q) = %q, want one line naming %q and %q", tc.tool, tc.installed, got, tc.tool, short)
			}
		})
	}
}

// TestSkewInHandUnreadablePin: a pins file that cannot be read returns the
// error and an empty line.
func TestSkewInHandUnreadablePin(t *testing.T) {
	t.Parallel()
	d := skewPinnedDaemon(t, nil, nil)
	got, err := d.skewInHand(context.Background(), "hm", strings.Repeat("a", 40))
	if err == nil {
		t.Fatalf("skewInHand = (%q, nil), want an error", got)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("skewInHand error = %v, want it to wrap %v", err, fs.ErrNotExist)
	}
	if got != "" {
		t.Errorf("skewInHand line = %q, want empty on error", got)
	}
}

// TestSkewFirstSighting: the first call sets the flag and returns an error
// saying the skew has no landed pin and no open refresh bead and escalates if
// the next check reads the same; the second call returns nil, and after the
// flag is cleared the next call returns the error again.
func TestSkewFirstSighting(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	var unfiled bool
	err := d.skewFirstSighting(&unfiled)
	if err == nil {
		t.Fatal("first skewFirstSighting = nil, want an error")
	}
	if !unfiled {
		t.Error("first skewFirstSighting left unfiled false, want true")
	}
	for _, want := range []string{"no landed pin", "no open refresh bead", "escalates if the next check reads the same"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("first skewFirstSighting error = %q, want it to contain %q", err, want)
		}
	}
	if err := d.skewFirstSighting(&unfiled); err != nil {
		t.Errorf("second skewFirstSighting = %v, want nil", err)
	}
	unfiled = false
	if err := d.skewFirstSighting(&unfiled); err == nil || !unfiled {
		t.Errorf("after clearing the flag, skewFirstSighting = (%v, unfiled=%v), want the error and the flag set", err, unfiled)
	}
}

// TestSkewFirstSightingNilFlag: a nil flag is refused, not dereferenced.
func TestSkewFirstSightingNilFlag(t *testing.T) {
	t.Parallel()
	if err := (&Daemon{}).skewFirstSighting(nil); err == nil {
		t.Error("skewFirstSighting(nil) = nil, want an error")
	}
}
