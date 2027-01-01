package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

const (
	hmSkewTestPath      = "/fake/bin/hm"
	hmSkewTestInstalled = "1111111111111111111111111111111111111111"
	hmSkewTestRemote    = "2222222222222222222222222222222222222222"
	hmSkewTestURL       = "https://example.invalid/hm.git"
)

// TestHMVersionVarIsHMsOwnStampTarget pins the -X target to the symbol hm's own
// Makefile stamps (LDFLAGS in hm/Makefile): hm's module path plus
// internal/cli.Version. cmd/hm prints cli.Version, so any other symbol,
// main.Version included, builds a binary that reports "dev". A scratch build of
// hm with each target showed the cli.Version stamp printing the sha and
// main.Version printing dev.
func TestHMVersionVarIsHMsOwnStampTarget(t *testing.T) {
	t.Parallel()
	const want = "github.com/sloanahrens/history-man/internal/cli.Version"
	if got := HMVersionVar(); got != want {
		t.Fatalf("HMVersionVar() = %q, want hm's stamp target %q", got, want)
	}
}

// hmSkewAnswers is what the fake hm and git answer. The zero value answers
// nothing useful; hmSkewBehindAnswers is the town the tests start from.
type hmSkewAnswers struct {
	version      string            // stdout of `hm version`
	versionErr   bool              // `hm version` fails to run
	originErr    bool              // the rig's origin url cannot be read
	noOrigin     bool              // the rig's origin url is empty
	originURL    string            // the origin url the rig prints, when set
	lsRemoteErr  bool              // the ls-remote call fails
	lsRemote     string            // stdout of ls-remote
	lsRemoteArgs *[]string         // when set, receives the ls-remote call's argv
	diffErr      bool              // the clone's diff fails
	changed      []string          // the paths the clone's diff names
	lacksInstall bool              // the clone has no commit for the installed sha
	probeErr     bool              // the clone cannot answer whether it has the installed sha
	noClone      bool              // the job-owned clone does not exist yet, so the monitor clones it
	cloneErr     bool              // the clone fails, leaving a partial directory behind
	fetchErr     bool              // the fetch of origin's main into the clone fails
	cloneIsFile  bool              // the clone's path is a regular file, not a directory
	embedGrep    string            // stdout of the clone's git grep for //go:embed directives
	lagCount     string            // stdout of rev-list --count
	lagTimes     map[string]string // stdout of show --format=%ct, by revision
	lagErr       string            // the git call named here fails: "rev-list" or "show"
	grepErr      bool              // that grep fails
	calls        *[]string         // when set, receives each call's argv
}

// hmSkewBehindAnswers is an hm at installed sha A, origin's main at B, and a diff
// naming one code path: a skew that must alarm.
func hmSkewBehindAnswers() hmSkewAnswers {
	return hmSkewAnswers{
		version:  "hm " + hmSkewTestInstalled + "\n",
		lsRemote: hmSkewTestRemote + "\trefs/heads/main\n",
		changed:  []string{"internal/cli/cmd_query.go"},
		// Behind by exactly the planner's commit threshold, no time: a skew it files at.
		lagCount: fmt.Sprintf("%d\n", imagePinsFileBehind),
		lagTimes: map[string]string{hmSkewTestInstalled: "100\n", hmSkewTestRemote: "100\n"},
	}
}

// hmSkewInStepAnswers is an hm at origin's main: nothing to alarm about.
func hmSkewInStepAnswers() hmSkewAnswers {
	a := hmSkewBehindAnswers()
	a.version = "hm " + hmSkewTestRemote + "\n"
	a.changed = nil
	return a
}

// hmSkewExit is an error carrying an exit status, as a git call that exits
// non-zero returns.
type hmSkewExit int

func (e hmSkewExit) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e hmSkewExit) ExitCode() int { return int(e) }

// hmSkewRunner answers the daemon's hm and git calls from a. An unexpected call
// fails the test, so a check that reads more than the design says is caught.
func hmSkewRunner(t *testing.T, a hmSkewAnswers) cmdRunFunc {
	t.Helper()
	return func(cmd *exec.Cmd) ([]byte, []byte, error) {
		joined := strings.Join(cmd.Args, " ")
		if a.calls != nil {
			*a.calls = append(*a.calls, joined)
		}
		var out string
		var err error
		switch {
		case cmd.Args[0] == hmSkewTestPath:
			out = a.version
			if a.versionErr {
				err = errors.New("exec: hm: not found")
			}
		case strings.Contains(joined, " remote get-url origin"):
			out = hmSkewTestURL
			if a.originURL != "" {
				out = a.originURL
			}
			if a.noOrigin {
				out = ""
			}
			if a.originErr {
				err = errors.New("fatal: not a git repository")
			}
		case strings.Contains(joined, " ls-remote "):
			if a.lsRemoteArgs != nil {
				*a.lsRemoteArgs = slices.Clone(cmd.Args)
			}
			out = a.lsRemote
			if a.lsRemoteErr {
				err = errors.New("fatal: unable to access remote")
			}
		case strings.Contains(joined, " clone "):
			// The last argument is the clone's directory. A clone that succeeds
			// leaves a repository there; one that fails leaves a partial one.
			dst := cmd.Args[len(cmd.Args)-1]
			if a.cloneErr {
				mkdirs(t, filepath.Join(dst, ".git"))
				err = errors.New("fatal: unable to access remote")
				break
			}
			mkdirs(t, filepath.Join(dst, ".git"))
		case strings.Contains(joined, " fetch "):
			// The clone is the call's -C directory: git fetches into a repository
			// only, so a fetch before the clone exists fails as it would for real.
			_, statErr := os.Stat(filepath.Join(cmd.Args[2], ".git"))
			switch {
			case a.fetchErr:
				err = errors.New("fatal: unable to access remote")
			case statErr != nil:
				err = errors.New("fatal: not a git repository")
			}
		case strings.Contains(joined, " diff --name-only "):
			if a.diffErr {
				err = errors.New("fatal: bad revision")
			}
			for _, p := range a.changed {
				out += p + "\x00"
			}
		case strings.Contains(joined, " grep -n -F -e //go:embed "):
			if a.grepErr {
				err = errors.New("fatal: bad revision")
			}
			out = a.embedGrep
		case strings.Contains(joined, " rev-list --count "):
			if a.lagErr == "rev-list" {
				err = errors.New("fatal: bad revision range")
			}
			out = a.lagCount
		case strings.Contains(joined, " show -s --format=%ct "):
			if a.lagErr == "show" {
				err = errors.New("fatal: bad object")
			}
			for rev, ct := range a.lagTimes {
				if strings.Contains(joined, " "+rev+" ") {
					out = ct
				}
			}
		case strings.Contains(joined, " rev-parse --verify -q "):
			switch {
			case a.probeErr:
				err = hmSkewExit(128)
			case a.lacksInstall:
				err = hmSkewExit(1)
			default:
				out = hmSkewTestInstalled
			}
		default:
			t.Errorf("unexpected call: %s", joined)
			err = errors.New("unexpected call")
		}
		if _, werr := io.WriteString(cmd.Stdout, out); werr != nil {
			t.Errorf("writing the fake output of %s: %v", joined, werr)
		}
		return nil, nil, err
	}
}

// hmSkewDaemon is a Daemon whose hm and git answers come from a, with its log
// and everything it escalates or clears recorded. Nothing starts a process or
// reaches a remote, and the clone lives under the test's own town.
func hmSkewDaemon(t *testing.T, a hmSkewAnswers) (*Daemon, *notifyfake.Recorder, *bytes.Buffer) {
	t.Helper()
	rec := notifyfake.New()
	var logs bytes.Buffer
	town := t.TempDir()
	switch {
	case a.cloneIsFile:
		mkdirs(t, filepath.Dir(filepath.Join(town, hmSkewCloneDir)))
		if err := os.WriteFile(filepath.Join(town, hmSkewCloneDir), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	case !a.noClone:
		mkdirs(t, filepath.Join(town, hmSkewCloneDir, ".git"))
	}
	checkout := t.TempDir()
	writeHMPins(t, checkout, hmSkewTestInstalled)
	d := &Daemon{
		logger:   log.New(&logs, "", 0),
		config:   &Config{TownRoot: town},
		notifier: rec,
		clock:    newFixedClock(),
		ctx:      t.Context(),
		execCmd:  hmSkewRunner(t, a),
	}
	d.hmSkew.pathFn = func() string { return hmSkewTestPath }
	// An unfiled skew already seen once, so a behind reading keeps its escalation.
	d.hmSkew.unfiled = true
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		return checkout, nil
	}
	// The refresh-bead list answers empty, so no check runs a real bd.
	d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
		return []byte("[]"), nil, nil
	}
	return d, rec, &logs
}

// hmSkewPinsWithHM is the fixture pins file with hm pinned at sha.
func hmSkewPinsWithHM(sha string) []byte {
	return []byte(strings.Replace(string(pinsReadFixture(pinsReadPinURL)), pinsReadHMCommit, sha, 1))
}

// writeHMPins writes the fixture pins file in checkout with hm pinned at sha.
func writeHMPins(t *testing.T, checkout, sha string) {
	t.Helper()
	path := filepath.Join(checkout, filepath.FromSlash(daemonimage.PinsPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, hmSkewPinsWithHM(sha), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestHMSkewLandedPinWaitingForARollIsInHand: with the pin on main naming
// another commit than the installed hm on a skew past the thresholds, a check
// raises no escalation and clears an open hm-skew alert, logging the pin.
func TestHMSkewLandedPinWaitingForARollIsInHand(t *testing.T) {
	t.Parallel()
	d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
	d.hmSkewOnce()
	if len(rec.Escalations()) != 1 {
		t.Fatalf("escalations before the pin landed = %+v, want 1", rec.Escalations())
	}

	checkout := t.TempDir()
	writeHMPins(t, checkout, pinsReadHMCommit)
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		return checkout, nil
	}
	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 1 {
		t.Errorf("escalations after the pin landed = %+v, want no new escalation", esc)
	}
	clears := rec.Clears()
	if len(clears) != 1 || !slices.Contains(clears[0].Fingerprints, hmSkewAlertKey) {
		t.Errorf("clears = %+v, want exactly one under %s once the pin waits for a roll", clears, hmSkewAlertKey)
	}
	if !strings.Contains(logs.String(), pinsReadHMCommit[:8]) {
		t.Errorf("log = %q, want the in-hand line naming the landed pin %s", logs.String(), pinsReadHMCommit[:8])
	}
}

// TestHMSkewUnreadablePinLeavesTheAlert: a check whose pins file cannot be
// read gives no escalation and no clear.
func TestHMSkewUnreadablePinLeavesTheAlert(t *testing.T) {
	t.Parallel()
	d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
	empty := t.TempDir()
	d.imagePinsEnsureFn = func(context.Context, string, string, string) (string, error) {
		return empty, nil
	}

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none when the pins file cannot be read", esc)
	}
	if clears := rec.Clears(); len(clears) != 0 {
		t.Errorf("clears = %+v, want none when the pins file cannot be read", clears)
	}
	if !strings.Contains(logs.String(), "leaving the alert state as it is") {
		t.Errorf("log = %q, want the unreadable pin leaving the alert state", logs.String())
	}
}

// TestHMSkewOpenRefreshBeadIsInHand: with the pin on main naming the installed
// hm and an open image-pins-refresh bead, a check raises no escalation and
// clears hm-skew, logging the bead id; a bead list that fails gives no
// escalation and no clear.
func TestHMSkewOpenRefreshBeadIsInHand(t *testing.T) {
	t.Parallel()
	t.Run("an open refresh bead clears hm-skew", func(t *testing.T) {
		t.Parallel()
		d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
		d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
			return []byte(`[{"id":"gt-r2","status":"open","created_at":"2026-12-25T10:00:00Z"}]`), nil, nil
		}
		d.hmSkewOnce()
		if esc := rec.Escalations(); len(esc) != 0 {
			t.Errorf("escalations = %+v, want none with a refresh bead in hand", esc)
		}
		clears := rec.Clears()
		if len(clears) != 1 || !slices.Contains(clears[0].Fingerprints, hmSkewAlertKey) {
			t.Errorf("clears = %+v, want exactly one under %s with a refresh bead in hand", clears, hmSkewAlertKey)
		}
		if !strings.Contains(logs.String(), "gt-r2") {
			t.Errorf("log = %q, want the open refresh bead gt-r2 named", logs.String())
		}
	})
	t.Run("a failed bead list leaves the alert state", func(t *testing.T) {
		t.Parallel()
		d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
		d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
			return nil, nil, errors.New("bd unreachable")
		}
		d.hmSkewOnce()
		if esc := rec.Escalations(); len(esc) != 0 {
			t.Errorf("escalations = %+v, want none when the bead list fails", esc)
		}
		if clears := rec.Clears(); len(clears) != 0 {
			t.Errorf("clears = %+v, want none when the bead list fails", clears)
		}
		if !strings.Contains(logs.String(), "leaving the alert state as it is") {
			t.Errorf("log = %q, want the failed bead list leaving the alert state", logs.String())
		}
	})
}

// TestHMSkewLSPassesTheURLAfterADoubleDash: the hm probe's ls-remote passes the
// url the bare repo printed after "--", so a url beginning with "-" is read as
// a url, not an option.
func TestHMSkewLSPassesTheURLAfterADoubleDash(t *testing.T) {
	t.Parallel()
	var argv []string
	a := hmSkewBehindAnswers()
	a.originURL = "-oops"
	a.lsRemoteArgs = &argv
	d, _, _ := hmSkewDaemon(t, a)

	if _, _, err := d.hmSkewRemote(d.config.TownRoot); err != nil {
		t.Fatalf("hmSkewRemote with a url beginning with a dash: %v", err)
	}
	want := []string{"git", "ls-remote", "--", "-oops", omSkewRemoteRef}
	if !slices.Equal(argv, want) {
		t.Fatalf("ls-remote argv = %q, want %q", argv, want)
	}
}

// TestHMSkewEscalatesWhenBehindOnACodePath: an installed hm behind origin's main
// on a code path escalates once under hm-skew, and the alert names both shas
// and the command that clears it (acceptance 1).
func TestHMSkewEscalatesWhenBehindOnACodePath(t *testing.T) {
	t.Parallel()
	d, rec, _ := hmSkewDaemon(t, hmSkewBehindAnswers())

	d.hmSkewOnce()

	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want exactly one for a skew on a code path", esc)
	}
	got := esc[0].Escalation
	if got.Fingerprint != hmSkewAlertKey {
		t.Errorf("fingerprint = %q, want %q", got.Fingerprint, hmSkewAlertKey)
	}
	if got.Severity != "MEDIUM" {
		t.Errorf("severity = %q, want MEDIUM as the om-skew alert", got.Severity)
	}
	for _, want := range []string{hmSkewTestInstalled[:8], hmSkewTestRemote[:8], "image-pins-refresh", hmSkewSource} {
		if !strings.Contains(got.Reason+" "+got.Description, want) {
			t.Errorf("alert %q / %q does not name %q", got.Description, got.Reason, want)
		}
	}
}

// TestHMSkewEscalatesOnlyAnUnfiledSkewSeenTwice: with no landed pin and no
// open refresh bead, the first check neither escalates nor clears, and the
// second raises one MEDIUM hm-skew escalation.
func TestHMSkewEscalatesOnlyAnUnfiledSkewSeenTwice(t *testing.T) {
	t.Parallel()
	d, rec, _ := hmSkewDaemon(t, hmSkewBehindAnswers())
	d.hmSkew.unfiled = false

	d.hmSkewOnce()
	if esc := rec.Escalations(); len(esc) != 0 {
		t.Fatalf("first check escalations = %+v, want none before a second sighting", esc)
	}
	if clears := rec.Clears(); len(clears) != 0 {
		t.Fatalf("first check clears = %+v, want none", clears)
	}

	d.hmSkewOnce()
	esc := rec.Escalations()
	if len(esc) != 1 {
		t.Fatalf("second check escalations = %+v, want one", esc)
	}
	if got := esc[0].Escalation; got.Fingerprint != hmSkewAlertKey || got.Severity != "MEDIUM" {
		t.Errorf("escalation = %+v, want %s at MEDIUM", got, hmSkewAlertKey)
	}
}

// TestHMSkewInHandReadingRestartsTheCount: a current reading and an in-hand open
// refresh bead clear the unfiled sighting, so the skew after either escalates on
// its second check; an error reading keeps it, so the next skew escalates at
// once.
func TestHMSkewInHandReadingRestartsTheCount(t *testing.T) {
	t.Parallel()
	const openBead = `[{"id":"gt-r2","status":"open","created_at":"2026-12-25T10:00:00Z"}]`
	beads := func(listJSON string) func(context.Context, string, []string, []string) ([]byte, []byte, error) {
		return func(context.Context, string, []string, []string) ([]byte, []byte, error) {
			return []byte(listJSON), nil, nil
		}
	}
	for _, tc := range []struct {
		name   string
		middle func(t *testing.T, d *Daemon)
		want   int // escalations on the third check
	}{
		{
			name:   "a current reading starts the count again",
			middle: func(t *testing.T, d *Daemon) { d.execCmd = hmSkewRunner(t, hmSkewInStepAnswers()) },
		},
		{
			name:   "an in-hand refresh bead starts the count again",
			middle: func(_ *testing.T, d *Daemon) { d.imagePinsBeadRunner = beads(openBead) },
		},
		{
			name: "an error reading keeps the count",
			middle: func(t *testing.T, d *Daemon) {
				a := hmSkewBehindAnswers()
				a.versionErr = true
				d.execCmd = hmSkewRunner(t, a)
			},
			want: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, rec, _ := hmSkewDaemon(t, hmSkewBehindAnswers())
			d.hmSkew.unfiled = false
			d.hmSkewOnce() // first unfiled check: no escalation
			if n := len(rec.Escalations()); n != 0 {
				t.Fatalf("first check escalations = %d, want none", n)
			}
			tc.middle(t, d)
			d.hmSkewOnce()
			if n := len(rec.Escalations()); n != 0 {
				t.Fatalf("middle check escalations = %d, want none", n)
			}
			d.execCmd = hmSkewRunner(t, hmSkewBehindAnswers())
			d.imagePinsBeadRunner = beads("[]")
			d.hmSkewOnce()
			if n := len(rec.Escalations()); n != tc.want {
				t.Fatalf("third check escalations = %d, want %d", n, tc.want)
			}
			if tc.want != 0 {
				return
			}
			d.hmSkewOnce()
			if n := len(rec.Escalations()); n != 1 {
				t.Fatalf("fourth check escalations = %d, want one", n)
			}
		})
	}
}

// TestHMSkewMessageNamesThePinRefresh: the skew message names the image pin and
// the planner's refresh bead, not `make install`, which does nothing for a pod's
// hm. Both short shas stay in it.
func TestHMSkewMessageNamesThePinRefresh(t *testing.T) {
	t.Parallel()
	msg := hmSkewMessage(hmSkewTestInstalled, hmSkewTestRemote)

	for _, want := range []string{hmSkewTestInstalled[:8], hmSkewTestRemote[:8], "image pin", "deploy/daemon/image-pins", "image-pins-refresh"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not name %q", msg, want)
		}
	}
	for _, gone := range []string{"make install", "mayor/rig"} {
		if strings.Contains(msg, gone) {
			t.Errorf("message %q names %q, which does not clear a pod's hm", msg, gone)
		}
	}
}

// TestHMSkewBinaryPathTable: a test file, a testdata path and markdown cannot reach
// the hm binary and are not binary paths; every other path is, including the
// migrations and the compose file the hm rig embeds.
func TestHMSkewBinaryPathTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"internal/foo/bar_test.go", false},
		{"internal/foo/testdata/x.json", false},
		{"internal/foo/testdata/deep/dir/y.go", false},
		{"README.md", false},
		{"docs/x.go", false},
		{"internal/foo/bar.go", true},
		{"internal/store/migrations/0001.sql", true},
		{"internal/compose/compose.go", true},
		{"internal/foo/testdata.go", true},
		{"internal/foo/mytestdata/x.go", true},
		{"internal/foo/bar_test.go.orig", true},
		{"internal/x/testdata", true}, // a file named testdata is no testdata directory
	} {
		if got := hmSkewBinaryPath(tc.path); got != tc.want {
			t.Errorf("hmSkewBinaryPath(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}

// TestHMSkewBinaryPathTestOnlyDiffIsNotASkew: a reading whose only changed files
// are a test file and a testdata file is not a skew, through hmSkewBehind and the
// git fake: nothing escalates.
func TestHMSkewBinaryPathTestOnlyDiffIsNotASkew(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.changed = []string{"internal/foo/bar_test.go", "internal/foo/testdata/x.json"}
	d, rec, _ := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none for a diff over a test file and a testdata file", esc)
	}
}

// TestHMSkewEscalatesOnlyAtThePlannersThresholds: a code-path diff escalates only
// when the installed hm is imagePinsFileBehind commits or imagePinsFileAge behind,
// the two measures the image-pins planner files its refresh at, so one landing in
// the hm rig raises no second alarm for a state the planner already owns.
// A commit the clone lacks stays a skew by itself.
func TestHMSkewEscalatesOnlyAtThePlannersThresholds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		commits int
		age     time.Duration
		lacks   bool
		want    bool
	}{
		{"one commit behind and a day", 1, 24 * time.Hour, false, false},
		{"one commit under the threshold and four days", imagePinsFileBehind - 1, 4 * 24 * time.Hour, false, false},
		{"one commit under the threshold, one second under the age", imagePinsFileBehind - 1, imagePinsFileAge - time.Second, false, false},
		{"the commit threshold", imagePinsFileBehind, 0, false, true},
		{"the age threshold at three commits", 3, imagePinsFileAge, false, true},
		{"a commit the clone lacks, with no lag at all", 0, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := hmSkewBehindAnswers()
			a.lagCount = fmt.Sprintf("%d\n", tc.commits)
			a.lagTimes = map[string]string{hmSkewTestInstalled: "100\n", hmSkewTestRemote: fmt.Sprintf("%d\n", 100+int64(tc.age.Seconds()))}
			a.lacksInstall = tc.lacks
			d, rec, _ := hmSkewDaemon(t, a)

			d.hmSkewOnce()

			if got := len(rec.Escalations()) == 1; got != tc.want {
				t.Errorf("escalated = %t, want %t at %d commits and %s (escalations %+v)", got, tc.want, tc.commits, tc.age, rec.Escalations())
			}
		})
	}
}

// TestHMSkewLagFailureRaisesNoEscalation: a skewLag that fails makes the reading an
// error and raises no escalation: a reading that cannot be taken is a log line, not
// an alarm.
func TestHMSkewLagFailureRaisesNoEscalation(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"rev-list", "show"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			a := hmSkewBehindAnswers()
			a.lagErr = call
			d, rec, logs := hmSkewDaemon(t, a)

			d.hmSkewOnce()

			if len(rec.Escalations()) != 0 {
				t.Errorf("escalations = %+v, want none when the lag cannot be measured", rec.Escalations())
			}
			if !strings.Contains(logs.String(), "how far behind") {
				t.Errorf("log = %q, want a line saying the lag could not be measured", logs.String())
			}
		})
	}
}

// TestHMSkewUnderThresholdLogNamesTheLag: a code-path diff 14 commits and 96 hours behind logs one line naming both once; a docs-only diff logs none.
func TestHMSkewUnderThresholdLogNamesTheLag(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.lagCount = "14\n"
	a.lagTimes = map[string]string{hmSkewTestInstalled: "100\n", hmSkewTestRemote: fmt.Sprintf("%d\n", 100+4*24*3600)}
	d, rec, logs := hmSkewDaemon(t, a)

	d.hmSkewOnce()
	d.hmSkewOnce()
	if got := strings.Count(logs.String(), "planner's thresholds"); got != 1 || !strings.Contains(logs.String(), "14 commits") || !strings.Contains(logs.String(), "96 whole hours") || len(rec.Escalations()) != 0 {
		t.Fatalf("log lines = %d, log = %q, escalations = %+v; want one naming 14 commits and 96 whole hours and no escalation", got, logs.String(), rec.Escalations())
	}

	a.lagCount, a.changed = "1\n", []string{"README.md"}
	d.execCmd = hmSkewRunner(t, a)
	d.hmSkewOnce()
	if got := strings.Count(logs.String(), "planner's thresholds"); got != 1 {
		t.Errorf("under-threshold log lines = %d after a docs-only diff, want one", got)
	}
}

// TestSkewLagFailureAndMissingCommitEscalates: a commit the clone lacks is a skew
// by itself, judged before any lag, so it escalates even at a one-commit,
// one-hour lag that is under the planner's thresholds.
func TestSkewLagFailureAndMissingCommitEscalates(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.lacksInstall = true
	a.lagCount = "1\n"
	a.lagTimes = map[string]string{hmSkewTestInstalled: "100\n", hmSkewTestRemote: "3700\n"} // one hour apart
	d, rec, _ := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 1 {
		t.Errorf("escalations = %+v, want one for a commit the clone lacks under the thresholds", esc)
	}
}

// TestSkewLagFailureAndMissingCommitLogsFailure: a lag reading that fails is one
// log line, not a skew: one check logs once and escalates nothing.
func TestSkewLagFailureAndMissingCommitLogsFailure(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.lagErr = "rev-list"
	d, rec, logs := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if n := strings.Count(logs.String(), "hm_skew:"); n != 1 {
		t.Errorf("log lines = %d, want one for a failed lag reading: %q", n, logs.String())
	}
	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none for a failed lag reading", esc)
	}
}

// TestHMSkewEmbedDirectivesKeepATestPathASkew: a test file or testdata path is out of
// the binary by its shape, so it is a skew only when a //go:embed directive of the hm
// source at origin's main names it; a clone that cannot answer is a log line, not a
// skew; and a diff with no such path asks the clone nothing about directives
// (gt-pcixw3, om finding 0a2026384627).
func TestHMSkewEmbedDirectivesKeepATestPathASkew(t *testing.T) {
	t.Parallel()
	embed := func(file, directive string) string { return hmSkewTestRemote + ":" + file + ":7:" + directive + "\n" }
	for _, tc := range []struct {
		name    string
		changed []string
		grep    string
		grepErr bool
		skew    bool
		logged  bool
	}{
		{"a directive naming the changed testdata file", []string{"internal/foo/testdata/x.json"}, embed("internal/foo/embed.go", "//go:embed testdata/x.json"), false, true, false},
		{"a directive naming a changed test file", []string{"internal/foo/bar_test.go"}, embed("internal/foo/embed.go", "//go:embed bar_test.go"), false, true, false},
		{"a directive naming a directory above the changed testdata file", []string{"internal/foo/testdata/x.json"}, embed("internal/foo/embed.go", "//go:embed testdata"), false, true, false},
		{"a directive naming other files", []string{"internal/foo/testdata/x.json"}, embed("internal/compose/embed.go", "//go:embed docker-compose.yml"), false, false, false},
		{"no directive at all", []string{"internal/foo/bar_test.go", "internal/foo/testdata/x.json"}, "", false, false, false},
		{"a clone that cannot answer the directive search", []string{"internal/foo/bar_test.go"}, "", true, false, true},
		{"output the directive parse cannot read", []string{"internal/foo/bar_test.go"}, "not the shape git grep prints\n", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := hmSkewBehindAnswers()
			a.changed, a.embedGrep, a.grepErr = tc.changed, tc.grep, tc.grepErr
			d, rec, logs := hmSkewDaemon(t, a)

			d.hmSkewOnce()

			if got := len(rec.Escalations()) == 1; got != tc.skew {
				t.Errorf("escalated = %t, want %t (escalations %+v)", got, tc.skew, rec.Escalations())
			}
			if got := strings.Contains(logs.String(), "embed directives"); got != tc.logged {
				t.Errorf("log names the embed directives = %t, want %t: %q", got, tc.logged, logs.String())
			}
		})
	}

	t.Run("a diff with only docs and markdown asks the clone nothing about directives", func(t *testing.T) {
		t.Parallel()
		a := hmSkewBehindAnswers()
		a.changed = []string{"docs/x.md", "README.md"}
		a.grepErr = true // an ask would be an error and a log line
		d, rec, logs := hmSkewDaemon(t, a)

		d.hmSkewOnce()

		if len(rec.Escalations()) != 0 || strings.Contains(logs.String(), "embed directives") {
			t.Errorf("escalations %+v, log %q: want none and no directive search", rec.Escalations(), logs.String())
		}
	})
}

// TestHMSkewIgnoresDocsOnlyAndEqual: a diff over markdown and docs alone is not a
// skew, and an hm at origin's tip, in full or as the short sha hm prints, raises
// nothing (acceptance 2).
func TestHMSkewIgnoresDocsOnlyAndEqual(t *testing.T) {
	t.Parallel()

	t.Run("a diff naming only docs and markdown", func(t *testing.T) {
		t.Parallel()
		a := hmSkewBehindAnswers()
		a.changed = []string{"docs/x.md", "README.md"}
		d, rec, _ := hmSkewDaemon(t, a)

		d.hmSkewOnce()

		if esc := rec.Escalations(); len(esc) != 0 {
			t.Errorf("escalations = %+v, want none for a diff over docs and markdown", esc)
		}
	})

	t.Run("an installed hm equal to origin main", func(t *testing.T) {
		t.Parallel()
		// The clone would name a code path if it were asked, so the alarm only
		// stays quiet because the equal sha is read as no skew before any diff.
		a := hmSkewInStepAnswers()
		a.changed = []string{"internal/cli/cmd_query.go"}
		d, rec, _ := hmSkewDaemon(t, a)

		d.hmSkewOnce()

		if esc := rec.Escalations(); len(esc) != 0 {
			t.Errorf("escalations = %+v, want none for an hm at origin/main", esc)
		}
	})

	t.Run("an installed short sha that prefixes origin main", func(t *testing.T) {
		t.Parallel()
		a := hmSkewInStepAnswers()
		a.version = "hm " + hmSkewTestRemote[:7] + "\n"
		d, rec, _ := hmSkewDaemon(t, a)

		d.hmSkewOnce()

		if esc := rec.Escalations(); len(esc) != 0 {
			t.Errorf("escalations = %+v, want none for a short sha of origin/main", esc)
		}
	})
}

// TestHMSkewUnreadableIsALogLine: a reading that cannot be taken logs a line and
// escalates nothing, whether the version carries no sha, the remote cannot be
// read, or the clone cannot answer (acceptance 3).
func TestHMSkewUnreadableIsALogLine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		a    func() hmSkewAnswers
	}{
		{"a version with no sha", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.version = "hm: unknown\n"
			return a
		}},
		{"an hm that fails to run", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.versionErr = true
			return a
		}},
		{"a rig whose origin cannot be read", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.originErr = true
			return a
		}},
		{"a rig with no origin url", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.noOrigin = true
			return a
		}},
		{"a failed ls-remote", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.lsRemoteErr = true
			return a
		}},
		{"an ls-remote with no main tip", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.lsRemote = ""
			return a
		}},
		{"a clone that cannot answer whether it has the installed commit", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.probeErr = true
			return a
		}},
		{"a clone that cannot be made on first use", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.noClone = true
			a.cloneErr = true
			return a
		}},
		{"a fetch of origin's main that fails", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.fetchErr = true
			return a
		}},
		{"a clone path that is a file", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.cloneIsFile = true
			return a
		}},
		{"a clone whose diff fails and that has the installed commit", func() hmSkewAnswers {
			a := hmSkewBehindAnswers()
			a.diffErr = true
			return a
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, rec, logs := hmSkewDaemon(t, tc.a())

			d.hmSkewOnce()

			if !strings.Contains(logs.String(), "hm_skew:") {
				t.Errorf("log = %q, want a line naming the unreadable reading", logs.String())
			}
			if esc := rec.Escalations(); len(esc) != 0 {
				t.Errorf("escalations = %+v, want none for a reading that could not be taken", esc)
			}
			if clears := rec.Clears(); len(clears) != 0 {
				t.Errorf("clears = %+v, want none for a reading that could not be taken", clears)
			}
		})
	}
}

// TestHMSkewClonesTheCloneWhenItIsAbsent: with no clone yet, the monitor clones
// the hm origin itself and judges the skew from it, so a fresh town alarms with
// no producer in front of the check.
func TestHMSkewClonesTheCloneWhenItIsAbsent(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.noClone = true
	d, rec, _ := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 1 {
		t.Fatalf("escalations = %+v, want one from a skew judged on the clone the monitor made", esc)
	}
}

// TestHMSkewFailedCloneLeavesNoPartialDirectory: a clone that fails leaves no
// directory behind, so the next reading clones again rather than failing on a
// partial clone for good.
func TestHMSkewFailedCloneLeavesNoPartialDirectory(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.noClone = true
	a.cloneErr = true
	d, _, _ := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	clone := filepath.Join(d.config.TownRoot, hmSkewCloneDir)
	if _, err := os.Stat(clone); !os.IsNotExist(err) {
		t.Errorf("stat %s = %v, want the partial clone removed", clone, err)
	}
}

// TestHMSkewCloneThatIsNotADirectoryIsNamed: a clone path that is a file is named
// as the clone that could not be read, not as a failed fetch, so the log says
// which thing is wrong.
func TestHMSkewCloneThatIsNotADirectoryIsNamed(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.cloneIsFile = true
	d, _, logs := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if !strings.Contains(logs.String(), "the hm clone at") {
		t.Errorf("log = %q, want the clone path named as the unreadable clone", logs.String())
	}
}

// TestHMSkewPartialCloneThatCannotBeRemovedIsALogLine: a clone that fails and
// whose partial directory cannot be removed is a logged reading that names both
// failures, and escalates nothing.
func TestHMSkewPartialCloneThatCannotBeRemovedIsALogLine(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.noClone = true
	a.cloneErr = true
	d, rec, logs := hmSkewDaemon(t, a)
	d.hmSkew.removeAll = func(string) error { return errors.New("permission denied") }

	d.hmSkewOnce()

	if !strings.Contains(logs.String(), "removing the partial clone") {
		t.Errorf("log = %q, want the partial clone that could not be removed named", logs.String())
	}
	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none for a reading that could not be taken", esc)
	}
}

// TestSkewRefreshCloneNamesItsTool: the refresh clones a tool's origin into the
// directory it is given and fetches it there, naming the tool in a failure. No
// error carries the url, which can hold a credential.
func TestSkewRefreshCloneNamesItsTool(t *testing.T) {
	t.Parallel()
	const url = "https://user:secret@example.invalid/om.git"
	var calls []string
	src := filepath.Join(t.TempDir(), "om-src")
	d := &Daemon{execCmd: hmSkewRunner(t, hmSkewAnswers{calls: &calls})}

	if err := d.skewRefreshClone("om", src, url); err != nil {
		t.Fatalf("skewRefreshClone: %v", err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], " clone ") || !strings.Contains(calls[0], " "+src) ||
		!strings.Contains(calls[1], " fetch ") || !strings.Contains(calls[1], " -C "+src+" ") {
		t.Errorf("calls = %q, want a clone into %s then a fetch there", calls, src)
	}

	d = &Daemon{execCmd: hmSkewRunner(t, hmSkewAnswers{cloneErr: true})}
	err := d.skewRefreshClone("om", filepath.Join(t.TempDir(), "om-src"), url)
	if err == nil || !strings.Contains(err.Error(), "om") ||
		strings.Contains(err.Error(), url) || strings.Contains(err.Error(), "secret") {
		t.Errorf("error = %v, want the failed clone's error naming om and no url", err)
	}
}

// TestHMSkewRepeatsUnderOneKey: two consecutive skewed readings each escalate,
// both under the one key, so gt escalate records a persisting skew as a repeat
// on one bead rather than a new key an hour (acceptance 4).
func TestHMSkewRepeatsUnderOneKey(t *testing.T) {
	t.Parallel()
	d, rec, _ := hmSkewDaemon(t, hmSkewBehindAnswers())

	d.hmSkewOnce()
	d.hmSkewOnce()

	esc := rec.Escalations()
	if len(esc) != 2 {
		t.Fatalf("escalations = %+v, want one per skewed reading", esc)
	}
	for i, e := range esc {
		if e.Escalation.Fingerprint != hmSkewAlertKey {
			t.Errorf("escalation %d fingerprint = %q, want %q", i, e.Escalation.Fingerprint, hmSkewAlertKey)
		}
	}
	if clears := rec.Clears(); len(clears) != 0 {
		t.Errorf("clears = %+v, want none while the skew persists", clears)
	}
}

// TestHMSkewAlarmsWhenTheCloneLacksTheInstalledCommit: an installed commit the
// clone does not have is not main's history, so it is a skew even though the
// diff cannot be listed.
func TestHMSkewAlarmsWhenTheCloneLacksTheInstalledCommit(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.diffErr = true
	a.lacksInstall = true
	d, rec, _ := hmSkewDaemon(t, a)

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 1 {
		t.Errorf("escalations = %+v, want one for an installed commit the clone lacks", esc)
	}
}

// TestHMSkewClearsWhenTheSkewEnds: once the installed hm reaches origin's main,
// the alert closes, and only once for a process that had nothing open.
func TestHMSkewClearsWhenTheSkewEnds(t *testing.T) {
	t.Parallel()
	d, rec, _ := hmSkewDaemon(t, hmSkewBehindAnswers())
	d.hmSkewOnce()

	d.execCmd = hmSkewRunner(t, hmSkewInStepAnswers())
	d.hmSkewOnce()
	d.hmSkewOnce()

	clears := rec.Clears()
	if len(clears) != 1 || !slices.Contains(clears[0].Fingerprints, hmSkewAlertKey) {
		t.Errorf("clears = %+v, want exactly one under %s once the skew ends", clears, hmSkewAlertKey)
	}
}

// TestHMSkewMonitorChecksAtStartAndThenHourly: the monitor reads at start and
// then once an hour, and not in between.
func TestHMSkewMonitorChecksAtStartAndThenHourly(t *testing.T) {
	t.Parallel()
	d, _, _ := hmSkewDaemon(t, hmSkewInStepAnswers())
	clk := newFixedClock()
	d.clock = clk
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.ctx = ctx

	// One signal per check, sent as the check reads the installed hm: the clock
	// moves only after a reading, so one tick buys exactly one check.
	reads := make(chan struct{}, 8)
	inner := hmSkewRunner(t, hmSkewInStepAnswers())
	d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		if cmd.Args[0] == hmSkewTestPath {
			reads <- struct{}{}
		}
		return inner(cmd)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runHMSkewMonitor()
	}()
	nextCheck := func(what string) {
		t.Helper()
		waitForSignal(t, reads, "the monitor took no reading "+what)
	}

	nextCheck("at start")
	clk.BlockUntil(1) // the ticker is armed before the clock moves
	clk.Advance(hmSkewInterval)
	nextCheck("an hour in")
	cancel()
	<-done

	select {
	case <-reads:
		t.Error("the monitor checked without an hour having passed")
	default:
	}
}

// TestHMSkewRefusesRevisionsThatAreNotCommitIDs: a revision that is not a commit
// id is refused before it reaches git's argv, so a value shaped like an option
// is never read as one. The runner answers nothing, so a call that got past the
// guard would also fail the test as an unexpected call.
func TestHMSkewRefusesRevisionsThatAreNotCommitIDs(t *testing.T) {
	t.Parallel()
	d, _, _ := hmSkewDaemon(t, hmSkewBehindAnswers())

	for _, bad := range []string{"--output=/x", "1111111;rm"} {
		if _, err := d.hmSkewBehind(d.config.TownRoot, hmSkewTestURL, bad, hmSkewTestRemote, 0, 0); err == nil {
			t.Errorf("hmSkewBehind(%q, ...) = nil error, want a refusal before git runs", bad)
		}
	}
}

// TestHMSkewDroppedEscalationIsLoggedAndRetried: an escalation that never reached
// the town is logged, and the next reading escalates again, so a skew the town
// never received is not treated as delivered.
func TestHMSkewDroppedEscalationIsLoggedAndRetried(t *testing.T) {
	t.Parallel()
	d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
	clk := newFixedClock()
	d.clock = clk
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: Dolt is unreachable"))

	// Each failed attempt backs off on the daemon's clock, so the drop is driven
	// rather than waited out.
	runOnClock(t, clk, time.Second, d.hmSkewOnce)

	if !strings.Contains(logs.String(), "did not reach the town") {
		t.Errorf("log = %q, want the dropped escalation named", logs.String())
	}

	rec.Fail(notifyfake.KindEscalate, nil)
	d.hmSkewOnce()

	esc := rec.Escalations()
	if len(esc) != 2 {
		t.Fatalf("escalations = %d, want the 1 failed attempt and the retry on the next reading", len(esc))
	}
	if last := esc[len(esc)-1]; last.Err != nil {
		t.Errorf("the retry on the next reading failed too: %v", last.Err)
	}
}

// TestHMSkewUnclearedAlertRetriesOnTheNextCleanReading: a clear that never
// reached the town leaves the alert open in the process, so the next clean
// reading clears it again rather than forgetting it.
func TestHMSkewUnclearedAlertRetriesOnTheNextCleanReading(t *testing.T) {
	t.Parallel()
	d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
	d.hmSkewOnce()

	d.execCmd = hmSkewRunner(t, hmSkewInStepAnswers())
	rec.Fail(notifyfake.KindClear, errors.New("gt escalate: Dolt is unreachable"))
	d.hmSkewOnce()

	if !strings.Contains(logs.String(), "did not reach the town") {
		t.Errorf("log = %q, want the undelivered clear named", logs.String())
	}

	rec.Fail(notifyfake.KindClear, nil)
	d.hmSkewOnce()

	clears := rec.Clears()
	if len(clears) != 2 {
		t.Fatalf("clears = %+v, want the failed clear and the retry on the next clean reading", clears)
	}
	if last := clears[len(clears)-1]; last.Err != nil || !slices.Contains(last.Fingerprints, hmSkewAlertKey) {
		t.Errorf("the retry = %+v, want a delivered clear under %s", last, hmSkewAlertKey)
	}
}

// TestHMSkewUnreadableLogsOncePerChange: an unchanged unreadable reading logs one
// line, however many checks repeat it, and a different failure is logged anew.
func TestHMSkewUnreadableLogsOncePerChange(t *testing.T) {
	t.Parallel()
	a := hmSkewBehindAnswers()
	a.lsRemoteErr = true
	d, _, logs := hmSkewDaemon(t, a)

	d.hmSkewOnce()
	d.hmSkewOnce()
	if n := strings.Count(logs.String(), "hm_skew:"); n != 1 {
		t.Errorf("log lines = %d, want one for an unreadable reading that did not change", n)
	}

	b := hmSkewBehindAnswers()
	b.versionErr = true
	d.execCmd = hmSkewRunner(t, b)
	d.hmSkewOnce()
	if n := strings.Count(logs.String(), "hm_skew:"); n != 2 {
		t.Errorf("log lines = %d, want the new failure logged once more", n)
	}
}

// TestHMSkewIsNotReadWithoutAConfig: with no daemon config there is no town to
// read, so a check reads nothing and alerts on nothing.
func TestHMSkewIsNotReadWithoutAConfig(t *testing.T) {
	t.Parallel()
	d, rec, logs := hmSkewDaemon(t, hmSkewBehindAnswers())
	d.config = nil

	d.hmSkewOnce()

	if esc := rec.Escalations(); len(esc) != 0 {
		t.Errorf("escalations = %+v, want none without a config", esc)
	}
	if logs.Len() != 0 {
		t.Errorf("log = %q, want nothing without a config", logs.String())
	}
}

// TestHMSkewMonitorNeedsAContext: a start without a daemon context starts
// nothing, so a later start with one still takes its reading at start.
func TestHMSkewMonitorNeedsAContext(t *testing.T) {
	t.Parallel()
	d, _, _ := hmSkewDaemon(t, hmSkewInStepAnswers())
	reads := make(chan struct{}, 8)
	inner := hmSkewRunner(t, hmSkewInStepAnswers())
	d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		if cmd.Args[0] == hmSkewTestPath {
			reads <- struct{}{}
		}
		return inner(cmd)
	}

	d.ctx = nil
	d.startHMSkewMonitor() // refused: there is no context to stop the monitor on

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.ctx = ctx
	d.startHMSkewMonitor()
	waitForSignal(t, reads, "the monitor took no reading once it had a context")
}

// TestHMSkewPathOrder: hm is read from the PATH first, then from the go install
// location under home, and by name when neither exists.
func TestHMSkewPathOrder(t *testing.T) {
	t.Parallel()
	onPath := func(string) (string, error) { return "/usr/bin/hm", nil }
	notOnPath := func(string) (string, error) { return "", errors.New("not found") }
	cases := []struct {
		name     string
		lookPath func(string) (string, error)
		home     string
		want     string
	}{
		{"hm on the PATH wins", onPath, "/home/x", "/usr/bin/hm"},
		{"the go install location when PATH has no hm", notOnPath, "/home/x", "/home/x/go/bin/hm"},
		{"hm by name with no home", notOnPath, "", "hm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := hmSkewPathOf(tc.lookPath, tc.home); got != tc.want {
				t.Errorf("hmSkewPathOf(...) = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParseHMVersion: the sha is the first field of hm's "hm <sha>" line, in
// lower case, and output without one is no reading.
func TestParseHMVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, out, want string
		wantErr         bool
	}{
		{"a full sha", "hm 0123456789abcdef0123456789abcdef01234567\n", "0123456789abcdef0123456789abcdef01234567", false},
		{"a short sha with trailing text", "hm 0123abc (dirty)\n", "0123abc", false},
		{"an upper-case sha", "hm 0123ABC\n", "0123abc", false},
		{"a version line with no sha", "hm unknown\n", "", true},
		{"an om line", "om version 0123abc\n", "", true},
		{"no output", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseHMVersion(tc.out)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseHMVersion(%q) error = %v, want error %v", tc.out, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("parseHMVersion(%q) = %q, want %q", tc.out, got, tc.want)
			}
		})
	}
}
