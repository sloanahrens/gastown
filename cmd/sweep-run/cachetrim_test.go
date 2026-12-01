package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/testutil"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// sweepTrimNow is the clock the trim tests judge file ages by: two days after
// the cache files cacheClaim plants, so every planted file is past the
// build-cache floor and no test reads the host's clock.
func sweepTrimNow() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }

// TestCacheTrimCapIsTenGiB: the trim a run ends with brings the shared cache
// claim under 10 GiB, read from the constructor the runner calls, so deleting
// that wiring or the constant turns it red (gt-qly8js).
func TestCacheTrimCapIsTenGiB(t *testing.T) {
	trim := diskCacheTrim(t.TempDir())
	if want := int64(10 << 30); trim.CapBytes != want {
		t.Errorf("the runner's trim cap is %d bytes, want %d (10 GiB)", trim.CapBytes, want)
	}
}

// TestTrimSweepCacheKeepsTheCap: a claim over the cap loses its least recently
// used build-cache files until it is at or under the cap and keeps its module
// cache, a claim under the cap loses nothing, and a cap of zero or less is
// refused before anything is listed.
func TestTrimSweepCacheKeepsTheCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cap     int64
		want    []string
		wantErr string
	}{
		{
			// 260 bytes in all: the oldest of the four 40-byte build entries
			// goes and the claim sits at 220, so one removal is enough.
			name: "over the cap removes the least recently used",
			cap:  220,
			want: []string{"gocache/mid", "gocache/new", "gocache/newest", "gomodcache/mod"},
		},
		{
			name: "under the cap removes nothing",
			cap:  1 << 20,
			want: []string{"gocache/mid", "gocache/new", "gocache/newest", "gocache/old", "gomodcache/mod"},
		},
		{
			// Every build entry goes and the 100-byte module cache is left
			// alone while another run may be building against it, so the cap
			// cannot be met and the trim says so.
			name:    "a module cache alone over the cap is reported",
			cap:     50,
			want:    []string{"gomodcache/mod"},
			wantErr: "still 50 bytes over its 50-byte cap",
		},
		{
			// Zero is not a default: a trim asked for no cap is refused, and the
			// claim keeps every file.
			name:    "a cap of zero is refused",
			cap:     0,
			want:    []string{"gocache/mid", "gocache/new", "gocache/newest", "gocache/old", "gomodcache/mod"},
			wantErr: "want a cap above zero",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := cacheClaim(t)
			trim := &CacheTrim{Root: root, CapBytes: tc.cap, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}
			_, err := trimSweepCache(trim)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("trimSweepCache: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("trimSweepCache = %v, want %q", err, tc.wantErr)
			}
			if got := filesUnder(t, root); !equal(got, tc.want) {
				t.Errorf("cache files = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestTrimSweepCacheRefusesAnUnwiredTrim: a trim that was never wired, or that
// is missing one of its seams or its cap, is reported rather than read as a
// claim with nothing to remove.
func TestTrimSweepCacheRefusesAnUnwiredTrim(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cases := []struct {
		name string
		trim *CacheTrim
		want string
	}{
		{"no trim", nil, "not wired"},
		{"no root", &CacheTrim{CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}, "no claim root"},
		{"a relative root", &CacheTrim{Root: "cache", CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}, "absolute path"},
		{"a negative cap", &CacheTrim{Root: root, CapBytes: -1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}, "CapBytes is -1"},
		{"no claim", &CacheTrim{Root: root, CapBytes: 1, Remove: removeSweepCacheFile, Now: sweepTrimNow}, "has no claim"},
		{"no removal", &CacheTrim{Root: root, CapBytes: 1, Claim: diskClaim, Now: sweepTrimNow}, "no removal"},
		{"no clock", &CacheTrim{Root: root, CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile}, "has no clock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := trimSweepCache(tc.trim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("trimSweepCache(%s) = %v, want a refusal naming %q", tc.name, err, tc.want)
			}
		})
	}
}

// TestTrimSweepCacheDoesNothingWithoutAMountedClaim: a runner started outside
// the sweep Job has no claim mount, and the trim is a no-op rather than an
// error for a claim that was never there.
func TestTrimSweepCacheDoesNothingWithoutAMountedClaim(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "not-mounted")
	trim := &CacheTrim{Root: root, CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}
	if _, err := trimSweepCache(trim); err != nil {
		t.Fatalf("trimSweepCache without a claim root: %v", err)
	}
}

// TestTrimSweepCacheRefusesAZeroClock: a clock seam that answers the zero time
// plans no removal, so the trim is reported rather than read as a claim with
// nothing to remove.
func TestTrimSweepCacheRefusesAZeroClock(t *testing.T) {
	t.Parallel()
	root := cacheClaim(t)
	trim := &CacheTrim{
		Root: root, CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile,
		Now: func() time.Time { return time.Time{} },
	}
	_, err := trimSweepCache(trim)
	if err == nil || !strings.Contains(err.Error(), "is not planned") {
		t.Fatalf("trimSweepCache with the zero time = %v, want a refusal naming the plan", err)
	}
	if got, want := filesUnder(t, root), 5; len(got) != want {
		t.Errorf("the claim holds %d files after the refusal, want the %d it started with: %q", len(got), want, got)
	}
}

// TestTrimSweepCacheRefusesAClaimItCannotRead: a root or a cache tree that is a
// symbolic link, a root that is not a directory, and a root that cannot be
// measured are reported, never walked as an empty claim.
func TestTrimSweepCacheRefusesAClaimItCannotRead(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	linkRoot := filepath.Join(t.TempDir(), "claim")
	if err := os.Symlink(t.TempDir(), linkRoot); err != nil {
		t.Fatalf("planting the claim link: %v", err)
	}
	fileRoot := filepath.Join(t.TempDir(), "claim")
	writeFile(t, fileRoot, 10, base)
	treeRoot := emptyClaimRoot(t)
	if err := os.RemoveAll(filepath.Join(treeRoot, cachevol.SeedBuildCacheDir)); err != nil {
		t.Fatalf("clearing the build cache: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(treeRoot, cachevol.SeedBuildCacheDir)); err != nil {
		t.Fatalf("planting the tree link: %v", err)
	}
	cases := []struct {
		name string
		root string
		want string
	}{
		{"a symbolic link", linkRoot, "symbolic link"},
		{"a file", fileRoot, "not a directory"},
		{"a symbolic link for a cache tree", treeRoot, "symbolic link, not a cache tree"},
		// A path whose parent is a file cannot be measured, and that failure is
		// not a claim that is simply not mounted.
		{"a path through a file", filepath.Join(fileRoot, "claim"), "opening the cache claim"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trim := &CacheTrim{Root: tc.root, CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}
			_, err := trimSweepCache(trim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("trimSweepCache = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// TestTrimSweepCacheAcceptsAFileAnotherRunRemoved: a planned file that is
// already gone is the goal, not a failure.
func TestTrimSweepCacheAcceptsAFileAnotherRunRemoved(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	trim := &CacheTrim{
		Root: t.TempDir(), CapBytes: 1,
		Claim:  fakeClaimOf(fakeClaim(map[string]*fstest.MapFile{"gocache/gone": fakeFile(1000, base)})),
		Remove: removeSweepCacheFile,
		Now:    sweepTrimNow,
	}
	if _, err := trimSweepCache(trim); err != nil {
		t.Fatalf("trimSweepCache of a file another run removed: %v", err)
	}
}

// TestTrimSweepCacheSkipsAFileThatVanishedMidWalk: a file another Job removes
// between the directory read and its stat is not in the listing, so it is not
// planned, and the trim still reaches the cap from the files that remain.
func TestTrimSweepCacheSkipsAFileThatVanishedMidWalk(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// The vanished file is the least recently used, so a listing that kept it
	// would plan it first.
	claim := faultyClaim{
		MapFS: fakeClaim(map[string]*fstest.MapFile{
			"gocache/vanished": fakeFile(40, base.Add(-time.Hour)),
			"gocache/old":      fakeFile(40, base),
			"gocache/mid":      fakeFile(40, base.Add(time.Hour)),
			"gocache/new":      fakeFile(40, base.Add(2*time.Hour)),
			"gocache/newest":   fakeFile(40, base.Add(3*time.Hour)),
			"gomodcache/mod":   fakeFile(100, base.Add(-2*time.Hour)),
		}),
		stats: map[string]error{"gocache/vanished": fs.ErrNotExist},
	}
	var removed []string
	trim := &CacheTrim{
		Root: t.TempDir(), CapBytes: 220,
		Claim:  fakeClaimOf(claim),
		Remove: recordRemovals(&removed),
		Now:    sweepTrimNow,
	}
	if _, err := trimSweepCache(trim); err != nil {
		t.Fatalf("trimSweepCache with a file that vanished mid-walk: %v", err)
	}
	if want := []string{"gocache/old"}; !equal(removed, want) {
		t.Errorf("removed = %q, want %q: the vanished file must not be planned", removed, want)
	}
}

// TestTrimSweepCacheFailsClosedOnAPartialWalk: a missing cache tree, an
// unreadable directory and a file whose stat fails for another reason each make
// the listing partial. Nothing is removed, the cap is reported unverified, and
// the error names the directory. The fake filesystem makes the unreadable
// directory fail as root as well, so no case is skipped.
func TestTrimSweepCacheFailsClosedOnAPartialWalk(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	claimFiles := func() fstest.MapFS {
		return fakeClaim(map[string]*fstest.MapFile{
			"gocache/old":    fakeFile(40, base),
			"gocache/new":    fakeFile(40, base.Add(time.Hour)),
			"gomodcache/mod": fakeFile(100, base.Add(-time.Hour)),
		})
	}
	cases := []struct {
		name  string
		claim faultyClaim
		want  string
	}{
		{
			name:  "a missing build cache",
			claim: faultyClaim{MapFS: fstest.MapFS{"gomodcache/mod": fakeFile(100, base)}},
			want:  "listing gocache:",
		},
		{
			name:  "a missing module cache",
			claim: faultyClaim{MapFS: fstest.MapFS{"gocache/old": fakeFile(40, base)}},
			want:  "listing gomodcache:",
		},
		{
			name:  "an unreadable build cache",
			claim: faultyClaim{MapFS: claimFiles(), dirs: map[string]error{"gocache": fs.ErrPermission}},
			want:  "listing gocache:",
		},
		{
			name:  "an unreadable module cache",
			claim: faultyClaim{MapFS: claimFiles(), dirs: map[string]error{"gomodcache": fs.ErrPermission}},
			want:  "listing gomodcache:",
		},
		{
			name:  "a file whose stat fails for another reason",
			claim: faultyClaim{MapFS: claimFiles(), stats: map[string]error{"gocache/old": fs.ErrPermission}},
			want:  "listing gocache/old:",
		},
		{
			name:  "an unreadable claim root",
			claim: faultyClaim{MapFS: claimFiles(), dirs: map[string]error{".": fs.ErrPermission}},
			want:  "listing the claim root:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var removed []string
			trim := &CacheTrim{
				Root: t.TempDir(), CapBytes: 1,
				Claim:  fakeClaimOf(tc.claim),
				Remove: recordRemovals(&removed),
				Now:    sweepTrimNow,
			}
			_, err := trimSweepCache(trim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("trimSweepCache = %v, want a refusal naming %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "not verified") {
				t.Errorf("trimSweepCache = %v, want the cap reported as not verified", err)
			}
			if len(removed) != 0 {
				t.Errorf("removed %q from a partial listing, want nothing", removed)
			}
		})
	}
}

// TestTrimSweepCacheRefusesPathsOutsideTheCaches: a symbolic link in a cache
// tree and a planned path that leaves the two trees are each refused with the
// named refusal, and the files they name are still there.
func TestTrimSweepCacheRefusesPathsOutsideTheCaches(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("a symbolic link in the cache", func(t *testing.T) {
		t.Parallel()
		outside := filepath.Join(t.TempDir(), "keep")
		writeFile(t, outside, 10, base)
		root := emptyClaimRoot(t)
		link := filepath.Join(root, cachevol.SeedBuildCacheDir, "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("planting the link: %v", err)
		}
		trim := &CacheTrim{Root: root, CapBytes: 1, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}
		_, err := trimSweepCache(trim)
		if err == nil || !strings.Contains(err.Error(), "is a symbolic link, not a cache file") {
			t.Fatalf("trimSweepCache = %v, want a refusal naming the symbolic link", err)
		}
		assertPresent(t, outside)
		assertPresent(t, link)
	})

	cases := []struct {
		name string
		// path is the entry a plan names, target the file that must survive the
		// refusal, and want a phrase of the refusal the removal gives.
		path    func(outsideDir string) string
		target  func(outsideDir, root string) string
		linkOut bool
		want    string
	}{
		{
			name:   "a parent segment",
			path:   func(outsideDir string) string { return "../" + filepath.Base(outsideDir) + "/keep" },
			target: func(outsideDir, _ string) string { return filepath.Join(outsideDir, "keep") },
			want:   "want a path a walk of the claim root gives",
		},
		{
			name:   "an absolute path",
			path:   func(outsideDir string) string { return filepath.Join(outsideDir, "keep") },
			target: func(outsideDir, _ string) string { return filepath.Join(outsideDir, "keep") },
			want:   "want a path a walk of the claim root gives",
		},
		{
			name:   "a clean path under no cache tree",
			path:   func(string) string { return "other/keep" },
			target: func(_, root string) string { return filepath.Join(root, "other", "keep") },
			want:   "want a file under",
		},
		{
			name:   "the cache tree itself",
			path:   func(string) string { return cachevol.SeedBuildCacheDir },
			target: func(_, root string) string { return filepath.Join(root, cachevol.SeedBuildCacheDir) },
			want:   "want a file under",
		},
		{
			// The string is cache-relative and clean, but its parent is a link
			// out of the claim: the removal's os.Root is what refuses it.
			name:    "a path through a link out of the claim",
			path:    func(string) string { return "gocache/escape/keep" },
			target:  func(outsideDir, _ string) string { return filepath.Join(outsideDir, "keep") },
			linkOut: true,
			want:    "path escapes from parent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outsideDir := t.TempDir()
			writeFile(t, filepath.Join(outsideDir, "keep"), 10, base)
			root := emptyClaimRoot(t)
			writeFile(t, filepath.Join(root, "other", "keep"), 10, base)
			if tc.linkOut {
				if err := os.Symlink(outsideDir, filepath.Join(root, cachevol.SeedBuildCacheDir, "escape")); err != nil {
					t.Fatalf("planting the link: %v", err)
				}
			}
			path := tc.path(outsideDir)
			err := removeSweepCacheFile(root, path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("removeSweepCacheFile(%q) = %v, want a refusal naming %q", path, err, tc.want)
			}
			assertPresent(t, tc.target(outsideDir, root))
		})
	}
}

// TestTrimSweepCacheErrorDoesNotChangeTheVerdict: a planned removal that fails
// leaves the run's tier result as the sweep reported it, the run still exits 0,
// and the trim's failure is written to the run's log directory.
func TestTrimSweepCacheErrorDoesNotChangeTheVerdict(t *testing.T) {
	t.Parallel()
	removeErr := errors.New("the claim is read-only")
	cases := []struct {
		name string
		trim func(root string) *CacheTrim
		// logged is the failure the trim log must name.
		logged string
	}{
		{
			name:   "a failing remove",
			trim:   failingRemoveTrim(removeErr),
			logged: removeErr.Error(),
		},
		{
			// A directory the claim cannot list makes the listing partial, so the
			// trim fails before it removes anything.
			name: "a failing walk",
			trim: func(root string) *CacheTrim {
				claim := faultyClaim{
					MapFS: fakeClaim(map[string]*fstest.MapFile{"gocache/entry": fakeFile(10, sweepTrimNow().Add(-time.Hour))}),
					dirs:  map[string]error{cachevol.SeedBuildCacheDir: fs.ErrPermission},
				}
				return &CacheTrim{Root: root, CapBytes: 1, Claim: fakeClaimOf(claim), Remove: removeSweepCacheFile, Now: sweepTrimNow}
			},
			logged: "listing " + cachevol.SeedBuildCacheDir + ":",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := failingTrimHarness(t, tc.trim)

			code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git")
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 with the result written (stderr %q)", code, h.stderr.String())
			}
			r, err := sweeprunner.Read(h.out, "gastown", testSHA)
			if err != nil {
				t.Fatalf("read the result: %v", err)
			}
			verdicts, err := sweeprunner.ToTierResults(r)
			if err != nil {
				t.Fatalf("convert the result: %v", err)
			}
			if v := verdicts[tiersweep.TierIntegration]; v.Verdict != "GREEN" {
				t.Errorf("integration = %+v, want the sweep's GREEN verdict", v)
			}
			logData, err := os.ReadFile(filepath.Join(h.out, "logs", cacheTrimLogName))
			if err != nil {
				t.Fatalf("read the trim log: %v", err)
			}
			if !strings.Contains(string(logData), tc.logged) {
				t.Errorf("trim log %q does not name the failure %q", logData, tc.logged)
			}
		})
	}
}

// TestTrimSweepCacheFailureFallsBackToStderr: a trim failure whose log cannot
// be written is still readable on stderr, and the result stands.
func TestTrimSweepCacheFailureFallsBackToStderr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T, out string)
	}{
		{
			name: "the log directory is a file",
			setup: func(t *testing.T, out string) {
				writeFile(t, filepath.Join(out, "logs"), 10, time.Now())
			},
		},
		{
			name: "the log file is a directory",
			setup: func(t *testing.T, out string) {
				if err := os.MkdirAll(filepath.Join(out, "logs", cacheTrimLogName), 0o755); err != nil {
					t.Fatalf("making the log path a directory: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			removeErr := errors.New("the claim is read-only")
			h := failingTrimHarness(t, failingRemoveTrim(removeErr))
			tc.setup(t, h.out)
			code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git")
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 with the result written (stderr %q)", code, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), removeErr.Error()) {
				t.Errorf("stderr %q does not name the trim failure %q", h.stderr.String(), removeErr)
			}
			if !h.resultFileExists(t) {
				t.Error("the result was not written")
			}
		})
	}
}

// failingTrimHarness is a run whose sweep passes and whose claim trim is the one
// trim builds on the claim root.
func failingTrimHarness(t *testing.T, trim func(root string) *CacheTrim) *harness {
	t.Helper()
	h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
		return 0
	})
	h.deps.Trim = trim(emptyClaimRoot(t))
	return h
}

// failingRemoveTrim is a trim with one planned removal, which fails with err.
func failingRemoveTrim(err error) func(root string) *CacheTrim {
	return func(root string) *CacheTrim {
		claim := fakeClaim(map[string]*fstest.MapFile{"gocache/entry": fakeFile(10, sweepTrimNow().Add(-76*time.Minute))})
		return &CacheTrim{
			Root: root, CapBytes: 1,
			Claim:  fakeClaimOf(claim),
			Remove: func(string, string) error { return err },
			Now:    sweepTrimNow,
		}
	}
}

// TestTrimSweepCacheRefusesAClaimItCannotOpen: a planned removal whose claim
// root cannot be opened is reported as a missing root rather than skipped.
func TestTrimSweepCacheRefusesAClaimItCannotOpen(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "gone")
	trim := &CacheTrim{
		Root: root, CapBytes: 1,
		Claim:  fakeClaimOf(fakeClaim(map[string]*fstest.MapFile{"gocache/entry": fakeFile(1000, sweepTrimNow().Add(-76*time.Minute))})),
		Remove: removeSweepCacheFile,
		Now:    sweepTrimNow,
	}
	_, err := trimSweepCache(trim)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("trimSweepCache of a claim root that cannot be opened = %v, want a missing-root refusal", err)
	}
}

// faultyClaim is a fake claim whose listing fails where it names: a directory
// in dirs fails its read, and a file in stats fails its stat after the directory
// read, as a file another Job removes mid-walk does.
type faultyClaim struct {
	fstest.MapFS
	dirs  map[string]error
	stats map[string]error
}

// ReadDir is the fake's directory read, failing where dirs names the directory
// and returning the entries whose stat fails where stats names the file.
func (c faultyClaim) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := c.dirs[name]; err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(c.MapFS, name)
	if err != nil {
		return nil, err
	}
	for i, e := range entries {
		if err := c.stats[path.Join(name, e.Name())]; err != nil {
			entries[i] = statFailure{DirEntry: e, err: err}
		}
	}
	return entries, nil
}

// statFailure is a directory entry whose stat fails.
type statFailure struct {
	fs.DirEntry
	err error
}

// Info is the stat of the entry, which fails.
func (s statFailure) Info() (fs.FileInfo, error) { return nil, s.err }

// fakeClaim is a claim of files with both cache trees present, empty or not:
// MapFS makes a directory only of the files under it, so a tree with none would
// otherwise read as missing.
func fakeClaim(files map[string]*fstest.MapFile) fstest.MapFS {
	claim := fstest.MapFS(files)
	for _, dir := range []string{cachevol.SeedBuildCacheDir, cachevol.SeedModuleCacheDir} {
		if _, ok := claim[dir]; !ok {
			claim[dir] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		}
	}
	return claim
}

// fakeClaimOf is the Claim seam that hands out fsys for any root.
func fakeClaimOf(fsys fs.FS) func(string) (fs.FS, error) {
	return func(string) (fs.FS, error) { return fsys, nil }
}

// fakeFile is a fake claim file of size bytes, last used at mtime.
func fakeFile(size int, mtime time.Time) *fstest.MapFile {
	return &fstest.MapFile{Data: make([]byte, size), ModTime: mtime}
}

// recordRemovals is the Remove seam that records each planned path and removes
// nothing, so a fake claim is never touched on disk.
func recordRemovals(removed *[]string) func(string, string) error {
	return func(_, name string) error {
		*removed = append(*removed, name)
		return nil
	}
}

// cacheClaim builds a claim under t.TempDir(): four 40-byte build-cache files,
// oldest first, and a 100-byte module-cache file. Its entries span 260 bytes.
func cacheClaim(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, name := range []string{"old", "mid", "new", "newest"} {
		writeFile(t, filepath.Join(root, cachevol.SeedBuildCacheDir, name), 40, base.Add(time.Duration(i)*time.Hour))
	}
	writeFile(t, filepath.Join(root, cachevol.SeedModuleCacheDir, "mod"), 100, base.Add(-time.Hour))
	return root
}

// trimClaimFS is a claim whose Open of one name fails with err, so a test
// drives what the listing does with an action file it cannot read.
type trimClaimFS struct {
	fs.FS
	failOn string
	err    error
}

func (f trimClaimFS) Open(name string) (fs.File, error) {
	if name == f.failOn {
		return nil, f.err
	}
	return f.FS.Open(name)
}

// TestTrimSweepCacheRemovesAnActionFileWithItsOutput: the sweep's plan reads
// the output id out of an -a file's header, so a trim that takes the index
// takes the -d file it names in the same run (gt-udrvfw).
func TestTrimSweepCacheRemovesAnActionFileWithItsOutput(t *testing.T) {
	t.Parallel()
	root := emptyClaimRoot(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	actionID, outputID := strings.Repeat("1", 64), strings.Repeat("2", 64)
	action := path.Join(cachevol.SeedBuildCacheDir, "11", actionID+"-a")
	output := path.Join(cachevol.SeedBuildCacheDir, "22", outputID+"-d")
	writeFile(t, filepath.Join(root, output), 90, base.Add(time.Hour))
	header := fmt.Sprintf("v1 %s %s %20d %20d\n", actionID, outputID, 90, base.UnixNano())
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, action)), 0o755); err != nil {
		t.Fatalf("making the directory of %s: %v", action, err)
	}
	if err := os.WriteFile(filepath.Join(root, action), []byte(header), 0o644); err != nil {
		t.Fatalf("writing %s: %v", action, err)
	}
	if err := os.Chtimes(filepath.Join(root, action), base, base); err != nil {
		t.Fatalf("setting the times of %s: %v", action, err)
	}

	// The header file is 175 bytes, so the 100-byte cap is reached by removing
	// it alone: a plan that did not pair would stop there and leave the -d file.
	trim := &CacheTrim{Root: root, CapBytes: 100, Claim: diskClaim, Remove: removeSweepCacheFile, Now: sweepTrimNow}
	if _, err := trimSweepCache(trim); err != nil {
		t.Fatalf("trimSweepCache: %v", err)
	}
	if got := filesUnder(t, root); len(got) != 0 {
		t.Errorf("cache files = %q, want the -a file and the -d file it names both removed", got)
	}
}

// TestTrimSweepCacheReadsAnActionFilesHeader: a header the listing cannot read
// refuses the plan, since the -d file it names would be removed without it,
// while a file another run removed is planned as the lone entry it is.
func TestTrimSweepCacheReadsAnActionFilesHeader(t *testing.T) {
	t.Parallel()
	actionID, outputID := strings.Repeat("1", 64), strings.Repeat("2", 64)
	action := path.Join(cachevol.SeedBuildCacheDir, "11", actionID+"-a")
	header := fmt.Sprintf("v1 %s %s %20d %20d\n", actionID, outputID, 1, 1)
	claim := fstest.MapFS{
		action: &fstest.MapFile{Data: []byte(header), ModTime: sweepTrimNow().Add(-48 * time.Hour)},
		// Both trees have to be there: a tree the claim lacks makes the
		// listing partial and is refused.
		cachevol.SeedModuleCacheDir: &fstest.MapFile{Mode: fs.ModeDir},
	}
	tests := []struct {
		name    string
		err     error
		wantErr string
		// wantRemoved is the paths the Remove seam is asked for. A nil slice
		// checks nothing, for the row whose plan is refused before any removal.
		wantRemoved []string
	}{
		{"a header the listing cannot read", errors.New("open failed"), "reading the build-cache header", nil},
		{"a file another run removed", fs.ErrNotExist, "", []string{action}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var removed []string
			trim := &CacheTrim{
				Root: t.TempDir(), CapBytes: 1, Now: sweepTrimNow,
				Claim: func(string) (fs.FS, error) { return trimClaimFS{FS: claim, failOn: action, err: tc.err}, nil },
				Remove: func(_, name string) error {
					removed = append(removed, name)
					return nil
				},
			}
			_, err := trimSweepCache(trim)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("trimSweepCache: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("trimSweepCache = %v, want a refusal naming %q", err, tc.wantErr)
			}
			if tc.wantRemoved != nil && !slices.Equal(removed, tc.wantRemoved) {
				t.Fatalf("removals = %q, want the lone action file %q planned", removed, tc.wantRemoved)
			}
		})
	}
}

// emptyClaimRoot is a claim mount under t.TempDir() with both cache trees
// present and holding nothing.
func emptyClaimRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{cachevol.SeedBuildCacheDir, cachevol.SeedModuleCacheDir} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatalf("making the %s cache: %v", dir, err)
		}
	}
	return root
}

// writeFile writes a file of size bytes with the given times, making its
// directories.
func writeFile(t *testing.T, name string, size int, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("making %s: %v", filepath.Dir(name), err)
	}
	if err := os.WriteFile(name, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}
	if err := os.Chtimes(name, mtime, mtime); err != nil {
		t.Fatalf("setting the times of %s: %v", name, err)
	}
}

// filesUnder is every file under root in sorted order, relative to root.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	sort.Strings(files)
	return files
}

// assertPresent reports a file the trim must have left where it was.
func assertPresent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); err != nil {
		t.Errorf("%s is gone, want it kept: %v", name, err)
	}
}

// trimOfModuleCache is a trim whose claim holds one 100-byte module-cache file,
// which the plan keeps, so a cap of 50 is over by 50 bytes and a cap of 1<<20 is
// met with nothing removed.
func trimOfModuleCache(capBytes int64) func(root string) *CacheTrim {
	return func(root string) *CacheTrim {
		claim := fakeClaim(map[string]*fstest.MapFile{"gomodcache/mod": fakeFile(100, sweepTrimNow().Add(-time.Hour))})
		return &CacheTrim{Root: root, CapBytes: capBytes, Claim: fakeClaimOf(claim), Remove: removeSweepCacheFile, Now: sweepTrimNow}
	}
}

// cacheTrimRun runs one passing sweep whose claim trim is trim, after setup has
// prepared the output directory, and fails the test unless the run exits 0 with
// its result written.
func cacheTrimRun(t *testing.T, trim func(root string) *CacheTrim, setup func(out string)) *harness {
	t.Helper()
	h := failingTrimHarness(t, trim)
	if setup != nil {
		setup(h.out)
	}
	code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 with the result written (stderr %q)", code, h.stderr.String())
	}
	if !h.resultFileExists(t) {
		t.Fatal("the result was not written")
	}
	return h
}

// TestCacheTrimRecord: a run that ends over its cap writes cache-trim.json with
// the cap and the bytes it is over by, a run that ends at or under the cap
// removes a record an earlier run left, and a record that cannot be written or
// removed is logged without changing the run's result.
func TestCacheTrimRecord(t *testing.T) {
	t.Parallel()
	t.Run("an over-cap plan writes the record with its two figures", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, trimOfModuleCache(50), nil)
		got, found, err := sweeprunner.ReadCacheTrim(h.out)
		if err != nil {
			t.Fatalf("read the cache trim: %v", err)
		}
		if want := (sweeprunner.CacheTrimRecord{CapBytes: 50, OverBytes: 50}); !found || got != want {
			t.Errorf("cache trim = %+v (found %v), want %+v", got, found, want)
		}
	})
	t.Run("an under-cap run removes a stale record", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, trimOfModuleCache(1<<20), func(out string) {
			if err := os.MkdirAll(out, 0o755); err != nil {
				t.Fatalf("making the output directory: %v", err)
			}
			if err := sweeprunner.WriteCacheTrim(out, sweeprunner.CacheTrimRecord{CapBytes: 50, OverBytes: 50}); err != nil {
				t.Fatalf("writing the stale record: %v", err)
			}
		})
		if _, found, err := sweeprunner.ReadCacheTrim(h.out); err != nil || found {
			t.Errorf("the stale record survived an under-cap run: found %v, err %v", found, err)
		}
	})
	t.Run("an under-cap run with no stale record writes none", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, trimOfModuleCache(1<<20), nil)
		if _, found, err := sweeprunner.ReadCacheTrim(h.out); err != nil || found {
			t.Errorf("an under-cap run left a record: found %v, err %v", found, err)
		}
	})
	t.Run("a record that cannot be written is logged and the result stands", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, trimOfModuleCache(50), func(out string) {
			// A directory at the record's path makes the rename fail.
			if err := os.MkdirAll(filepath.Join(out, sweeprunner.CacheTrimFileName), 0o755); err != nil {
				t.Fatalf("making the record path a directory: %v", err)
			}
		})
		logData, err := os.ReadFile(filepath.Join(h.out, "logs", cacheTrimLogName))
		if err != nil {
			t.Fatalf("read the trim log: %v", err)
		}
		if !strings.Contains(string(logData), sweeprunner.CacheTrimFileName) {
			t.Errorf("trim log %q does not name the record that failed to write", logData)
		}
	})
	t.Run("a stale record that cannot be removed is logged and the result stands", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, trimOfModuleCache(1<<20), func(out string) {
			// A non-empty directory at the record's path cannot be removed.
			stale := filepath.Join(out, sweeprunner.CacheTrimFileName)
			if err := os.MkdirAll(stale, 0o755); err != nil {
				t.Fatalf("making the record path a directory: %v", err)
			}
			writeFile(t, filepath.Join(stale, "kept"), 1, time.Now())
		})
		logData, err := os.ReadFile(filepath.Join(h.out, "logs", cacheTrimLogName))
		if err != nil {
			t.Fatalf("read the trim log: %v", err)
		}
		if !strings.Contains(string(logData), sweeprunner.CacheTrimFileName) {
			t.Errorf("trim log %q does not name the stale record that failed to clear", logData)
		}
	})
}

// advancingClock answers start, then start+step: the trim's two clock reads, with no sleep.
func advancingClock(start time.Time, step time.Duration) func() time.Time {
	read := false
	return func() time.Time {
		if read {
			return start.Add(step)
		}
		read = true
		return start
	}
}

func statsTrim(capBytes int64, files map[string]*fstest.MapFile, remove func(string, string) error, now func() time.Time) func(string) *CacheTrim {
	return func(root string) *CacheTrim {
		return &CacheTrim{Root: root, CapBytes: capBytes, Claim: fakeClaimOf(fakeClaim(files)), Remove: remove, Now: now}
	}
}

// TestCacheTrimWritesItsStats: a trim that listed and planned the claim writes one line with its
// figures, a file already gone is absent rather than removed, a trim that cannot list writes no
// line, and an unwritable stats file goes to stderr without changing the run.
func TestCacheTrimWritesItsStats(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	readOnly := errors.New("the claim is read-only")
	failing := func(_, name string) error {
		if name == "gocache/mid" {
			return readOnly
		}
		return nil
	}
	nilRemove := func(string, string) error { return nil }
	cases := []struct {
		name string
		trim func(string) *CacheTrim
		want string
	}{
		{"under the cap", statsTrim(1<<20, map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base), "gomodcache/mod": fakeFile(100, base)}, nilRemove, sweepTrimNow),
			"stats total_bytes=140 planned_files=0 planned_bytes=0 removed_files=0 removed_bytes=0 absent_files=0 failed_removals=0 young_bytes=0 protected_bytes=0 over_bytes=0 cap_bytes=1048576 elapsed_ms=0\n"},
		{"trimmed to the cap with one failed removal", statsTrim(100, map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base), "gocache/mid": fakeFile(40, base.Add(time.Hour)), "gomodcache/mod": fakeFile(100, base)}, failing, advancingClock(sweepTrimNow(), 2*time.Second)),
			"stats total_bytes=180 planned_files=2 planned_bytes=80 removed_files=1 removed_bytes=40 absent_files=0 failed_removals=1 young_bytes=0 protected_bytes=0 over_bytes=0 cap_bytes=100 elapsed_ms=2000\n"},
		{"over the cap with a young file kept", statsTrim(50, map[string]*fstest.MapFile{"gocache/fresh": fakeFile(40, sweepTrimNow().Add(-time.Minute)), "gomodcache/mod": fakeFile(100, base)}, nilRemove, sweepTrimNow),
			"stats total_bytes=140 planned_files=0 planned_bytes=0 removed_files=0 removed_bytes=0 absent_files=0 failed_removals=0 young_bytes=40 protected_bytes=40 over_bytes=90 cap_bytes=50 elapsed_ms=0\n"},
		{"a file already gone is absent, not removed", statsTrim(1, map[string]*fstest.MapFile{"gocache/gone": fakeFile(40, base)}, removeSweepCacheFile, sweepTrimNow),
			"stats total_bytes=40 planned_files=1 planned_bytes=40 removed_files=0 removed_bytes=0 absent_files=1 failed_removals=0 young_bytes=0 protected_bytes=0 over_bytes=0 cap_bytes=1 elapsed_ms=0\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := cacheTrimRun(t, tc.trim, nil)
			data, err := os.ReadFile(filepath.Join(h.out, "logs", cacheTrimStatsName))
			if err != nil {
				t.Fatalf("read the stats: %v", err)
			}
			if got := string(data); got != tc.want {
				t.Errorf("stats = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("no line when the claim cannot be listed", func(t *testing.T) {
		t.Parallel()
		claim := faultyClaim{MapFS: fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base)}), dirs: map[string]error{cachevol.SeedBuildCacheDir: fs.ErrPermission}}
		h := cacheTrimRun(t, func(root string) *CacheTrim {
			return &CacheTrim{Root: root, CapBytes: 1 << 20, Claim: fakeClaimOf(claim), Remove: nilRemove, Now: sweepTrimNow}
		}, nil)
		if _, err := os.Stat(filepath.Join(h.out, "logs", cacheTrimStatsName)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a trim that could not list left a stats file: %v", err)
		}
	})
	t.Run("an unwritable stats file goes to stderr", func(t *testing.T) {
		t.Parallel()
		h := cacheTrimRun(t, statsTrim(1<<20, map[string]*fstest.MapFile{"gomodcache/mod": fakeFile(100, base)}, nilRemove, sweepTrimNow), func(out string) {
			if err := os.MkdirAll(filepath.Join(out, "logs", cacheTrimStatsName), 0o755); err != nil {
				t.Fatalf("making the stats path a directory: %v", err)
			}
		})
		if !strings.Contains(h.stderr.String(), "stats total_bytes=100 ") {
			t.Errorf("stderr %q does not carry the stats line", h.stderr.String())
		}
	})
}

// TestCacheTrimWorkBytes: the work directory's bytes reduce the cap the caches
// are trimmed to and are never removed; without a work directory it is unchanged.
// A fake-claim row asserts on the removals its recorder saw and the error; a
// disk row asserts on the files left under its root. A row whose wantOver is
// above zero must return the over-cap error carrying that figure and report it
// as the stats Over.
func TestCacheTrimWorkBytes(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		files    map[string]int
		claim    fs.FS
		cap      int64
		left     []string
		removed  []string
		wantOver int64
		wantErr  string
	}{
		{"the work bytes are counted against the cap", map[string]int{"gocache/old": 40, "gocache/new": 40, "gomodcache/mod": 100, "work/gastown-integration/clone": 200}, nil, 300, []string{"gomodcache/mod", "work/gastown-integration/clone"}, nil, 0, ""},
		{"a claim with no work directory is unchanged", map[string]int{"gocache/old": 40, "gocache/new": 40, "gomodcache/mod": 100}, nil, 300, []string{"gocache/new", "gocache/old", "gomodcache/mod"}, nil, 0, ""},
		{"a work directory larger than the cap leaves the caches no share", map[string]int{"gocache/old": 40, "gocache/new": 40, "gomodcache/mod": 100, "work/gastown-integration/clone": 400}, nil, 300, []string{"gomodcache/mod", "work/gastown-integration/clone"}, nil, 200, "still 200 bytes over its 300-byte cap"},
		{"a work directory that cannot be walked removes nothing", nil, faultyClaim{MapFS: fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base), "work/sub/file": fakeFile(10, base)}), dirs: map[string]error{"work/sub": fs.ErrPermission}}, 1, nil, nil, 0, "measuring work:"},
		{"a work file whose stat fails removes nothing", nil, faultyClaim{MapFS: fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base), "work/sub/file": fakeFile(10, base)}), stats: map[string]error{"work/sub/file": fs.ErrPermission}}, 1, nil, nil, 0, "measuring work:"},
		{"a regular file named work removes nothing", map[string]int{"gocache/old": 40, "gomodcache/mod": 100, "work": 40}, nil, 1, []string{"gocache/old", "gomodcache/mod", "work"}, nil, 0, "work is not a directory"},
		{"a symlink named work removes nothing", nil, fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base), "work": {Mode: fs.ModeSymlink, Data: []byte("target")}}), 1, nil, nil, 0, "work is not a directory"},
		{"a work directory over the cap with empty caches reports over", nil, fakeClaim(map[string]*fstest.MapFile{"work/gastown-integration/clone": fakeFile(400, base)}), 300, nil, nil, 100, "still 100 bytes over its 300-byte cap"},
		{"a work directory over the cap still lets an old cache file go", nil, fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base.Add(-time.Hour)), "work/gastown-integration/clone": fakeFile(400, base)}), 300, nil, []string{"gocache/old"}, 100, "still 100 bytes over its 300-byte cap"},
		{"a claim root that cannot be listed removes nothing", nil, faultyClaim{MapFS: fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base.Add(-time.Hour))}), dirs: map[string]error{".": fs.ErrPermission}}, 300, nil, nil, 0, "listing the claim root"},
		{"a symlink inside work counts at the link length", nil, fakeClaim(map[string]*fstest.MapFile{"gocache/old": fakeFile(40, base.Add(-time.Hour)), "work/link": {Mode: fs.ModeSymlink, Data: []byte("0123456789")}}), 45, nil, []string{"gocache/old"}, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := testutil.PrivateTempDir(t)
			for name, size := range tc.files {
				writeFile(t, filepath.Join(root, name), size, base.Add(-time.Hour))
			}
			var removed []string
			claim, remove := diskClaim, removeSweepCacheFile
			if tc.claim != nil {
				claim, remove = fakeClaimOf(tc.claim), recordRemovals(&removed)
			}
			trim := &CacheTrim{Root: root, CapBytes: tc.cap, Claim: claim, Remove: remove, Now: sweepTrimNow}
			stats, err := trimSweepCache(trim)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("trimSweepCache: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("trimSweepCache = %v, want %q", err, tc.wantErr)
			}
			if tc.wantOver > 0 {
				var overErr *cacheOverCapError
				if !errors.As(err, &overErr) {
					t.Fatalf("trimSweepCache = %v, want a cacheOverCapError", err)
				}
				if overErr.OverBytes != tc.wantOver {
					t.Errorf("the error names %d bytes over, want %d", overErr.OverBytes, tc.wantOver)
				}
				if stats == nil || stats.Over != tc.wantOver {
					t.Errorf("stats = %+v, want Over %d", stats, tc.wantOver)
				}
			}
			if tc.claim != nil {
				if !equal(removed, tc.removed) {
					t.Errorf("removed %q, want %q", removed, tc.removed)
				}
				return
			}
			if got := filesUnder(t, root); !equal(got, tc.left) {
				t.Errorf("cache files = %q, want %q", got, tc.left)
			}
		})
	}
}
