package cmd

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/update"
)

// townValuesPair is the pair the fixture's --images file holds.
func townValuesPair() imagevalues.Values {
	return imagevalues.Values{Daemon: podSwapDigestRef, Polecat: podPairPolecatRef, Bd: podSwapBdRef, Commit: rollbackNewCommit}
}

// townValuesRecord is the writer a town-values test injects: it records each
// call and answers with err.
type townValuesRecord struct {
	calls  int
	path   string
	values imagevalues.Values
	err    error
}

func (r *townValuesRecord) write(path string, v imagevalues.Values) error {
	r.calls++
	r.path = path
	r.values = v
	return r.err
}

// townPinnedManifest is the manifest the fixture's pinned commit holds. It is not
// the binary's embedded copy, so a test tells the two apart.
const townPinnedManifest = "pinned at the images commit\n"

// pinnedManifestRead is the pinned-commit read a town-values test injects: it
// records the commit asked for and answers with data or err.
type pinnedManifestRead struct {
	commit string
	data   []byte
	err    error
}

func (r *pinnedManifestRead) read(_ string, commit string) ([]byte, error) {
	r.commit = commit
	return r.data, r.err
}

// townValuesCommand is gt update over seams a test can inspect: the town and
// the --images file are under a temporary directory, and every effect past the
// orchestrator is a fake.
type townValuesCommand struct {
	seams    updateSeams
	record   *townValuesRecord
	townRoot string
	images   string
}

// newTownValuesCommand builds the command over run, the orchestrator stand-in.
func newTownValuesCommand(t *testing.T, run func(context.Context, update.Deps, update.Options) (update.State, error)) townValuesCommand {
	t.Helper()
	townRoot := t.TempDir()
	images := filepath.Join(townRoot, "images.yaml")
	if err := imagevalues.Write(images, townValuesPair()); err != nil {
		t.Fatalf("write the --images file: %v", err)
	}
	record := &townValuesRecord{}
	clock := &rollbackTestClock{now: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	seams := updateSeams{
		FindTownRoot: func() (string, error) { return townRoot, nil },
		DepsFactory: func(string) (update.Deps, error) {
			return update.Deps{
				Store:     &update.Store{Dir: update.Dir(townRoot)},
				Clock:     clock,
				Sleep:     clock.sleep,
				Installer: &podHostInstaller{},
			}, nil
		},
		Run:       run,
		ImageSwap: func(string) (update.ImageSwap, error) { return &rollbackTestSwap{}, nil },
		PodRun: func(context.Context, string, []string, string, ...string) (string, int, error) {
			return "", 0, nil
		},
		Notifier:              func(string) notify.Notifier { return notifyfake.New() },
		Images:                podPairImages(podPairManifest),
		WriteTownValues:       record.write,
		PinnedSecretsManifest: (&pinnedManifestRead{data: []byte(townPinnedManifest)}).read,
	}
	return townValuesCommand{seams: seams, record: record, townRoot: townRoot, images: images}
}

// townValuesPath is where the town reads the pair a roll installed.
func (c townValuesCommand) townValuesPath() string {
	return filepath.Join(c.townRoot, "gastown", imagevalues.DefaultRelPath)
}

// podRunArgs names a pod target with c's values file.
func (c townValuesCommand) podRunArgs() []string {
	return []string{"--images", c.images, "--pod-context", podSwapContext, "--pod-namespace", podSwapNamespace}
}

// TestUpdateTownValuesWritesOnAnOKPodRun: a pod roll that ends ok leaves the
// town's own values file at the pair the --images file names, written through
// the injected writer, so no overseer copies it by hand.
func TestUpdateTownValuesWritesOnAnOKPodRun(t *testing.T) {
	t.Parallel()
	c := newTownValuesCommand(t, okUpdateRun)

	code, stdout, stderr := runUpdateCommand(t, context.Background(), c.seams, c.podRunArgs()...)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if c.record.calls != 1 {
		t.Fatalf("town values written %d times, want 1", c.record.calls)
	}
	if want := c.townValuesPath(); c.record.path != want {
		t.Errorf("writer path = %q, want %q", c.record.path, want)
	}
	if want := townValuesPair(); c.record.values != want {
		t.Errorf("writer values = %+v, want the loaded values %+v", c.record.values, want)
	}
	if !strings.Contains(stdout, "outcome: "+string(update.OutcomeOK)) {
		t.Errorf("report does not print the ok outcome:\n%s", stdout)
	}
}

// TestUpdateTownSecretsManifest: an ok pod roll writes the checkout's
// deploy/daemon/secrets.yaml from the commit the images pin, the copy the drift
// compare reads (gt-94auc7). The bytes are the pinned commit's, never the
// embedded copy, and replace a copy already there. A commit with no manifest and
// a path that cannot be made both refuse the command.
func TestUpdateTownSecretsManifest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		at      string // a file written under gastown before the run, when set
		seed    string
		readErr error
		refused bool
	}{
		{name: "absent"},
		{name: "present: a stale copy is replaced", at: "deploy/daemon/secrets.yaml", seed: "stale\n"},
		{name: "blocked", at: "deploy/daemon", seed: "not a directory\n", refused: true},
		{name: "the pinned commit holds no manifest", readErr: errors.New("path not in commit"), refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTownValuesCommand(t, okUpdateRun)
			pinned := &pinnedManifestRead{data: []byte(townPinnedManifest), err: tc.readErr}
			c.seams.PinnedSecretsManifest = pinned.read
			gastown := filepath.Join(c.townRoot, "gastown")
			if tc.at != "" {
				p := filepath.Join(gastown, tc.at)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(tc.seed), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := runUpdateCommand(t, context.Background(), c.seams, c.podRunArgs()...)
			if tc.refused {
				if code != 1 || !strings.Contains(stderr, "secrets manifest") || !strings.Contains(stderr, rollbackNewCommit) {
					t.Fatalf("exit = %d, want 1 naming the secrets manifest and the commit; stderr:\n%s", code, stderr)
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
			}
			if pinned.commit != rollbackNewCommit {
				t.Errorf("read the manifest at %q, want the images commit %q", pinned.commit, rollbackNewCommit)
			}
			got, err := os.ReadFile(filepath.Join(gastown, secretsManifestRelPath))
			if err != nil || string(got) != townPinnedManifest {
				t.Errorf("the drift compare reads %q, %v; want the pinned %q", got, err, townPinnedManifest)
			}
		})
	}
}

// TestUpdateTownValuesSkipsOtherOutcomes: only an ok roll writes the town's
// file; every other ending leaves it as it was.
func TestUpdateTownValuesSkipsOtherOutcomes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		outcome update.Outcome
		want    int
	}{
		{"partial", update.OutcomePartial, 3},
		{"failed", update.OutcomeFailed, 1},
		{"aborted", update.OutcomeAborted, 4},
		{"interrupted", update.OutcomeInterrupted, 130},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTownValuesCommand(t, func(context.Context, update.Deps, update.Options) (update.State, error) {
				return update.State{V: 1, RunID: "run-" + tc.name, Outcome: tc.outcome}, nil
			})

			code, _, stderr := runUpdateCommand(t, context.Background(), c.seams, c.podRunArgs()...)
			if code != tc.want {
				t.Fatalf("exit = %d for outcome %q, want %d; stderr:\n%s", code, tc.outcome, tc.want, stderr)
			}
			if c.record.calls != 0 {
				t.Errorf("town values written %d times for outcome %q, want none", c.record.calls, tc.outcome)
			}
		})
	}
}

// TestUpdateTownValuesSkipsRunsWithoutPodTargetOrImages: only a pod roll given
// --images has a pair to record, so every other run leaves the town's file
// alone. A dry run changes nothing, so it does not write it either.
func TestUpdateTownValuesSkipsRunsWithoutPodTargetOrImages(t *testing.T) {
	t.Parallel()

	t.Run("no pod target", func(t *testing.T) {
		t.Parallel()
		c := newTownValuesCommand(t, okUpdateRun)
		code, _, stderr := runUpdateCommand(t, context.Background(), c.seams, "--images", c.images)
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if c.record.calls != 0 {
			t.Errorf("town values written %d times without a pod target, want none", c.record.calls)
		}
	})

	t.Run("no --images", func(t *testing.T) {
		t.Parallel()
		c := newTownValuesCommand(t, okUpdateRun)
		code, _, stderr := runUpdateCommand(t, context.Background(), c.seams,
			"--pod-context", podSwapContext, "--pod-namespace", podSwapNamespace, "--skip", "install")
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if c.record.calls != 0 {
			t.Errorf("town values written %d times without --images, want none", c.record.calls)
		}
	})

	t.Run("dry run", func(t *testing.T) {
		t.Parallel()
		c := newTownValuesCommand(t, okUpdateRun)
		args := append(c.podRunArgs(), "--dry-run")
		code, _, stderr := runUpdateCommand(t, context.Background(), c.seams, args...)
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
		}
		if c.record.calls != 0 {
			t.Errorf("town values written %d times on a dry run, want none", c.record.calls)
		}
	})
}

// TestUpdateTownValuesFailedWriteExitsNonZero: a write that fails is reported
// with its path and fails the command, and the run's recorded outcome is still
// the ok one it reported.
func TestUpdateTownValuesFailedWriteExitsNonZero(t *testing.T) {
	t.Parallel()
	c := newTownValuesCommand(t, func(context.Context, update.Deps, update.Options) (update.State, error) {
		return update.State{V: 1, RunID: "run-write", Outcome: update.OutcomeOK}, nil
	})
	c.record.err = errors.New("disk full")

	code, stdout, stderr := runUpdateCommand(t, context.Background(), c.seams, c.podRunArgs()...)
	if code != 1 {
		t.Fatalf("exit = %d for a failed town values write, want 1; stderr:\n%s", code, stderr)
	}
	if c.record.calls != 1 {
		t.Fatalf("town values written %d times, want the one failed write", c.record.calls)
	}
	if !strings.Contains(stderr, c.townValuesPath()) {
		t.Errorf("stderr does not name the path %s:\n%s", c.townValuesPath(), stderr)
	}
	if !strings.Contains(stderr, "disk full") {
		t.Errorf("stderr does not name the write failure:\n%s", stderr)
	}
	if !strings.Contains(stdout, "outcome: "+string(update.OutcomeOK)) {
		t.Errorf("a failed write changed the recorded outcome; report:\n%s", stdout)
	}
}

// TestUpdateTownValuesUnwiredSeamIsRefused: a command built without the writer
// fails the run and writes nothing, so a missing seam cannot stand in for the
// town's copy or reach a writer the caller did not wire.
func TestUpdateTownValuesUnwiredSeamIsRefused(t *testing.T) {
	t.Parallel()
	c := newTownValuesCommand(t, okUpdateRun)
	c.seams.WriteTownValues = nil

	code, _, stderr := runUpdateCommand(t, context.Background(), c.seams, c.podRunArgs()...)
	if code != 1 {
		t.Fatalf("exit = %d for an unwired writer, want 1; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "no town values writer is wired") {
		t.Errorf("stderr does not name the unwired writer:\n%s", stderr)
	}
	if _, err := os.Stat(c.townValuesPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the town's values file exists after a refused write: %v", err)
	}
}

// TestUpdateTownValuesProductionWriterWritesTheTownCopy: the production seams'
// writer, under the command's own run, leaves the town's copy at the pair the
// --images file names, and the pinned secrets manifest read leaves the town's
// copy of deploy/daemon/secrets.yaml. Every real-world seam but the two writes
// is faked, so a production command that stops wiring either writer fails here.
// The pinned read is faked too: the production read opens the rig's bare clone,
// which this temporary town does not hold.
func TestUpdateTownValuesProductionWriterWritesTheTownCopy(t *testing.T) {
	t.Parallel()
	c := newTownValuesCommand(t, okUpdateRun)
	seams := productionUpdateSeams()
	seams.FindTownRoot = c.seams.FindTownRoot
	seams.DepsFactory = c.seams.DepsFactory
	seams.Run = c.seams.Run
	seams.Images = c.seams.Images
	seams.ImageSwap = c.seams.ImageSwap
	seams.PodRun = c.seams.PodRun
	seams.Notifier = c.seams.Notifier
	seams.InPod = func() bool { return false }
	seams.PinnedSecretsManifest = (&pinnedManifestRead{data: []byte(townPinnedManifest)}).read

	code, _, stderr := runUpdateCommand(t, context.Background(), seams, c.podRunArgs()...)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	got, err := imagevalues.Load(c.townValuesPath())
	if err != nil {
		t.Fatalf("the production writer left no file the town can read: %v", err)
	}
	if want := townValuesPair(); got != want {
		t.Errorf("town values = %+v, want %+v", got, want)
	}
	secrets, err := os.ReadFile(filepath.Join(c.townRoot, "gastown", secretsManifestRelPath))
	if err != nil || string(secrets) != townPinnedManifest {
		t.Errorf("the town's secrets manifest = %q, %v; want the pinned %q", secrets, err, townPinnedManifest)
	}
}

// TestWriteTownSecretsManifestRefusals pins the two refusals the command rows
// above cannot reach: a run with no pinned read wired, and a manifest path that
// cannot be replaced because a non-empty directory sits there. The second names
// the path and the commit, so the operator sees which roll left no manifest.
func TestWriteTownSecretsManifestRefusals(t *testing.T) {
	t.Parallel()
	t.Run("no pinned read is wired", func(t *testing.T) {
		t.Parallel()
		err := writeTownSecretsManifest(nil, t.TempDir(), rollbackNewCommit)
		if err == nil || !strings.Contains(err.Error(), "no pinned secrets manifest read is wired") {
			t.Fatalf("err = %v, want the unwired refusal", err)
		}
	})
	t.Run("a directory sits at the manifest path", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		path := filepath.Join(townRoot, "gastown", secretsManifestRelPath)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "held"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		read := func(string, string) ([]byte, error) { return []byte(townPinnedManifest), nil }
		err := writeTownSecretsManifest(read, townRoot, rollbackNewCommit)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), rollbackNewCommit) {
			t.Fatalf("err = %v, want a refusal naming %s and %s", err, path, rollbackNewCommit)
		}
		if _, statErr := os.Stat(filepath.Join(path, "held")); statErr != nil {
			t.Errorf("the directory's content was disturbed: %v", statErr)
		}
	})
}
