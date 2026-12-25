package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// stageDeferredExitResult stages a file-mode seat whose outbox result.json holds
// raw, and returns the seat's worktree and the result.json path.
func stageDeferredExitResult(t *testing.T, raw []byte) (worktree, path string) {
	t.Helper()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	dir := filepath.Join(root, outbox.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, outbox.ResultFile)
	writeDoneSeatFile(t, path, string(raw))
	return worktree, path
}

// TestFileModeDeferredKeepsTheResult: a DEFERRED exit over a result.json holding
// ticked boxes and findings keeps both and sets only the status to deferred; it
// makes no push, no fetch and no bead call.
func TestFileModeDeferredKeepsTheResult(t *testing.T) {
	t.Parallel()
	findings := []string{doneFindingMarker + "\na defect"}
	earlier := outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Ticked: []int{0, 2}, Findings: findings})
	worktree, path := stageDeferredExitResult(t, earlier)
	store := &noBeadStore{t: t}
	g := &fakeDoneSeatGit{}
	submits := 0
	doltPush := func() error { submits++; _, _ = store.Show(doneFileSeatBead); return nil }
	if err := runDoneFileModeOrPush(worktree, ExitDeferred, doltPush, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0)); err != nil {
		t.Fatalf("runDoneFileModeOrPush = %v, want the deferred exit handled", err)
	}
	if submits != 0 || store.calls != 0 || g.pushes != 0 || g.fetches != 0 {
		t.Fatalf("dolt submits %d, bead calls %d, pushes %d, fetches %d; want none", submits, store.calls, g.pushes, g.fetches)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading result.json: %v", err)
	}
	got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
	if verr != nil {
		t.Fatalf("result.json does not validate: %v", verr)
	}
	want := outbox.Result{Status: outbox.StatusDeferred, Ticked: []int{0, 2}, Findings: findings}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result = %+v, want %+v: the boxes and findings kept, only the status changed", got, want)
	}
}

// TestFileModeDeferredRefusesASubmittedResult: a DEFERRED exit over a result.json
// that carries a submission returns the composer's refusal, leaves result.json
// byte for byte as it was, and runs no dolt path.
func TestFileModeDeferredRefusesASubmittedResult(t *testing.T) {
	t.Parallel()
	sub := &outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	earlier := outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Submission: sub})
	worktree, path := stageDeferredExitResult(t, earlier)
	store := &noBeadStore{t: t}
	g := &fakeDoneSeatGit{}
	submits := 0
	doltPush := func() error { submits++; _, _ = store.Show(doneFileSeatBead); return nil }
	err := runDoneFileModeOrPush(worktree, ExitDeferred, doltPush, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0))
	if err == nil || !strings.Contains(err.Error(), "already submitted") {
		t.Fatalf("runDoneFileModeOrPush = %v, want the composer's refusal naming the submission", err)
	}
	if submits != 0 || store.calls != 0 || g.pushes != 0 || g.fetches != 0 {
		t.Fatalf("dolt submits %d, bead calls %d, pushes %d, fetches %d; want none", submits, store.calls, g.pushes, g.fetches)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(raw, earlier) {
		t.Fatalf("result.json = %q (read error %v), want it byte for byte as it was %q", raw, readErr, earlier)
	}
}

// TestFileModeDeferredRecordsFindings: a DEFERRED exit records its --finding under
// the FINDING: marker in result.json, after any finding already held.
func TestFileModeDeferredRecordsFindings(t *testing.T) {
	t.Parallel()
	const finding = doneFindingMarker + "\na defect"
	held := doneFindingMarker + "\nthe held finding"
	for name, tc := range map[string]struct {
		earlier, wantFindings []string
	}{
		"no result":                  {wantFindings: []string{finding}},
		"a held finding stays ahead": {earlier: []string{held}, wantFindings: []string{held, finding}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var raw []byte
			if tc.earlier != nil {
				raw = outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Findings: tc.earlier})
			}
			worktree, path := stageDeferredExitResult(t, raw)
			var warn strings.Builder
			handled, err := runDoneFileMode(worktree, ExitDeferred, &fakeDoneSeatGit{}, passingBranchCheck, &warn, "", []string{"a defect"}, time.Unix(1, 0).UTC())
			if !handled || err != nil {
				t.Fatalf("runDoneFileMode = (handled %v, %v), want the deferred exit handled with no error", handled, err)
			}
			got, err := readOutboxResult(path)
			if err != nil || got.Status != outbox.StatusDeferred || !slices.Equal(got.Findings, tc.wantFindings) {
				t.Errorf("result = status %q, findings %q (error %v); want deferred with findings %q", got.Status, got.Findings, err, tc.wantFindings)
			}
		})
	}
}

// TestFileModeNeedsSplitRecordsFindings: a branch past twice the limit writes the
// needs-split result with the finding recorded under the FINDING: marker.
func TestFileModeNeedsSplitRecordsFindings(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), fileModeLimitTask(60, 100))
	g := fileModeLimitGit(250, nil)
	var warn strings.Builder
	handled, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, &warn, "", []string{"the finding"}, time.Unix(1, 0).UTC())
	if !handled || err != nil || g.pushes != 1 {
		t.Fatalf("runDoneFileMode = (handled %v, %v, pushes %d), want the needs-split result after one push", handled, err, g.pushes)
	}
	got, err := readOutboxResult(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if err != nil || got.Status != outbox.StatusDeferred || got.NeedsSplit == "" || got.Submission != nil {
		t.Fatalf("result = %+v, error %v; want the deferred needs-split result", got, err)
	}
	if want := []string{doneFindingMarker + "\nthe finding"}; !slices.Equal(got.Findings, want) {
		t.Errorf("findings = %q, want %q", got.Findings, want)
	}
}

// TestFileModeEscalatedRecordsFindings: a file-mode ESCALATED exit appends its
// --finding values to result.json under the FINDING: marker and still runs the
// dolt path; an escalation already held is kept, a dolt-mode seat writes no
// result.json, and a failed read or write warns without stopping the exit.
func TestFileModeEscalatedRecordsFindings(t *testing.T) {
	t.Parallel()
	const finding = doneFindingMarker + "\na defect"
	for name, tc := range map[string]struct {
		marker, breakTask string
		lockDir           bool
		earlier           *outbox.Escalation
		wantResult        bool
		wantWarn          string
	}{
		"a file-mode seat with no result starts a deferred one": {marker: taskfile.ModeFiles, wantResult: true},
		"an escalation already in result.json is kept":          {marker: taskfile.ModeFiles, earlier: &outbox.Escalation{Text: "a blocker held"}, wantResult: true},
		"a dolt-mode seat writes no result.json":                {marker: "dolt"},
		"a missing task file warns and continues":               {marker: taskfile.ModeFiles, breakTask: "missing", wantWarn: "gt done: the escalation and the --finding values are not recorded in the outbox: reading the seat's task file"},
		"a failed outbox write warns and continues":             {marker: taskfile.ModeFiles, lockDir: true, wantWarn: "gt done: the escalation and the --finding values are not recorded in the outbox:"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, tc.marker)
			if tc.breakTask == "missing" {
				if err := os.Remove(filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lockDir {
				if err := os.MkdirAll(filepath.Join(root, outbox.Dir, "..", outboxLockFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			if tc.earlier != nil {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, path, string(outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDeferred, Escalation: tc.earlier})))
			}
			submits := 0
			var warn strings.Builder
			if err := runDoneFileModeOrPush(worktree, ExitEscalated, func() error { submits++; return nil }, &fakeDoneSeatGit{}, passingBranchCheck, &warn, "", []string{"a defect"}, time.Unix(1, 0).UTC()); err != nil || submits != 1 {
				t.Fatalf("runDoneFileModeOrPush = (submits %d, err %v), want the escalated path to run once without stopping", submits, err)
			}
			if tc.wantWarn != "" && !strings.Contains(warn.String(), tc.wantWarn) {
				t.Errorf("warnings = %q, want them naming %q", warn.String(), tc.wantWarn)
			}
			raw, err := os.ReadFile(path)
			if !tc.wantResult {
				if !os.IsNotExist(err) {
					t.Fatalf("result.json = %q (read error %v), want no result written", raw, err)
				}
				return
			}
			got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
			if err != nil || verr != nil || got.Status != outbox.StatusDeferred || !slices.Equal(got.Findings, []string{finding}) || (tc.earlier != nil && (got.Escalation == nil || got.Escalation.Text != tc.earlier.Text)) {
				t.Fatalf("result = %+v (read error %v, validate error %v), want deferred with findings %q and the escalation kept", got, err, verr, []string{finding})
			}
		})
	}
}

// TestFileModeEscalatedDropsRecordedFindings: a file-mode ESCALATED exit whose
// findings were written to result.json hands the dolt path none of them, so the
// bead-store recorder is not asked to record them again; a dolt-mode seat and a
// failed outbox write still hand the recorder the findings.
func TestFileModeEscalatedDropsRecordedFindings(t *testing.T) {
	t.Parallel()
	findings := []string{"a defect"}
	for name, tc := range map[string]struct {
		marker  string
		lockDir bool
		want    bool
	}{
		"a file-mode seat hands the recorder none":       {marker: taskfile.ModeFiles, want: false},
		"a dolt-mode seat still hands the findings":      {marker: "", want: true},
		"a failed outbox write still hands the findings": {marker: taskfile.ModeFiles, lockDir: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, tc.marker)
			if tc.lockDir {
				if err := os.MkdirAll(filepath.Join(root, outbox.Dir, "..", outboxLockFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var recorded [][]string
			submit := func(o done.Options) error {
				if len(o.Findings) > 0 && o.RecordFindings != nil {
					o.RecordFindings(worktree, doneFileSeatBead, o.Findings)
				}
				return nil
			}
			opts := done.Options{
				Status:   ExitEscalated,
				Findings: findings,
				RecordFindings: func(_, _ string, got []string) {
					recorded = append(recorded, append([]string(nil), got...))
				},
			}
			if err := runDoneWork(worktree, opts, &fakeDoneSeatGit{}, passingBranchCheck, submit, io.Discard, time.Unix(1, 0).UTC()); err != nil {
				t.Fatalf("runDoneWork = %v, want the escalated exit recorded", err)
			}
			if tc.want {
				if len(recorded) != 1 || !slices.Equal(recorded[0], findings) {
					t.Errorf("bead-store recorder got %q, want the findings %q once", recorded, findings)
				}
			} else if len(recorded) != 0 {
				t.Errorf("bead-store recorder got %q, want none: the findings are already in result.json", recorded)
			}
		})
	}
}

// TestFileModeEscalatedWritesTheEscalation: a file-mode ESCALATED exit with or
// without a --finding leaves a result.json that holds an escalation, keeping its
// ticks, so a seat that exited without gt escalate is not released as a plain
// deferral. A result that already holds an escalation keeps exactly its text, a
// failed write warns without stopping the exit, and a dolt-mode seat writes nothing.
func TestFileModeEscalatedWritesTheEscalation(t *testing.T) {
	t.Parallel()
	const finding = doneFindingMarker + "\na defect"
	const held = doneFindingMarker + "\nthe held finding"
	for name, tc := range map[string]struct {
		marker       string
		earlier      []byte
		wantFindings []string
		wantText     string
		wantTicks    []int
		wantWarn     string
		wantWarnNot  string
		wantResult   bool
		refused      bool
		noFindings   bool
		missingTask  bool
		lockDir      bool
	}{
		"no result.json starts a deferred one with the escalation": {
			marker: taskfile.ModeFiles, wantFindings: []string{finding}, wantResult: true,
		},
		"a result.json that does not validate warns and is left as it was": {
			marker: taskfile.ModeFiles, earlier: []byte("{"), refused: true,
		},
		"a result with no escalation keeps its findings and gains one": {
			marker:       taskfile.ModeFiles,
			earlier:      outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDeferred, Findings: []string{held}}),
			wantFindings: []string{held, finding},
			wantResult:   true,
		},
		"an escalation already held is kept exactly": {
			marker:       taskfile.ModeFiles,
			earlier:      outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDeferred, Escalation: &outbox.Escalation{Text: "a blocker held"}}),
			wantFindings: []string{finding},
			wantText:     "a blocker held",
			wantResult:   true,
		},
		"no --finding over a deferred result without an escalation gains one and keeps its ticks": {
			marker:     taskfile.ModeFiles,
			earlier:    outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDeferred, Ticked: []int{0, 2}}),
			noFindings: true,
			wantTicks:  []int{0, 2},
			wantResult: true,
		},
		"no --finding over an escalation already held keeps it": {
			marker:     taskfile.ModeFiles,
			earlier:    outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDeferred, Escalation: &outbox.Escalation{Text: "a blocker held"}}),
			noFindings: true,
			wantText:   "a blocker held",
			wantResult: true,
		},
		"no --finding with a failed outbox write warns and continues": {
			marker: taskfile.ModeFiles, noFindings: true, lockDir: true,
			wantWarn: "the escalation is not recorded in the outbox",
		},
		"no --finding with a missing task file warns the escalation is not recorded": {
			marker: taskfile.ModeFiles, noFindings: true, missingTask: true,
			wantWarn: "gt done: the escalation is not recorded in the outbox:", wantWarnNot: "the --finding values are not recorded",
		},
		"no --finding over a dolt-mode seat writes no result.json": {marker: "dolt", noFindings: true},
		"a dolt-mode seat writes no result.json":                   {marker: "dolt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, tc.marker)
			if tc.missingTask {
				if err := os.Remove(filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lockDir {
				if err := os.MkdirAll(filepath.Join(filepath.Dir(filepath.Join(root, outbox.Dir)), outboxLockFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			if tc.earlier != nil {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, path, string(tc.earlier))
			}
			findings := []string{"a defect"}
			if tc.noFindings {
				findings = nil
			}
			var warn strings.Builder
			handled, err := runDoneFileMode(worktree, ExitEscalated, &fakeDoneSeatGit{}, passingBranchCheck, &warn, "", findings, time.Unix(1, 0).UTC())
			if handled || err != nil {
				t.Fatalf("runDoneFileMode = (handled %v, %v), want the escalated path left to run with no error", handled, err)
			}
			if tc.wantWarn != "" && !strings.Contains(warn.String(), tc.wantWarn) {
				t.Errorf("warnings = %q, want them naming %q", warn.String(), tc.wantWarn)
			}
			if tc.wantWarnNot != "" && strings.Contains(warn.String(), tc.wantWarnNot) {
				t.Errorf("warnings = %q, want them not naming %q", warn.String(), tc.wantWarnNot)
			}
			if tc.refused {
				if !strings.Contains(warn.String(), "the escalation and the --finding values are not recorded in the outbox") {
					t.Errorf("warnings = %q, want them saying the escalation and the values are not recorded in the outbox", warn.String())
				}
				raw, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(raw, tc.earlier) {
					t.Fatalf("result.json = %q (read error %v), want it byte for byte as it was %q", raw, err, tc.earlier)
				}
				return
			}
			if !tc.wantResult {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("result.json stat error = %v, want no result written", err)
				}
				return
			}
			got, err := readOutboxResult(path)
			if err != nil || got.Status != outbox.StatusDeferred || got.Escalation == nil || !slices.Equal(got.Findings, tc.wantFindings) {
				t.Fatalf("result = %+v (read error %v), want deferred with findings %q and an escalation", got, err, tc.wantFindings)
			}
			if tc.wantTicks != nil && !slices.Equal(got.Ticked, tc.wantTicks) {
				t.Errorf("ticks = %v, want %v kept", got.Ticked, tc.wantTicks)
			}
			if tc.wantText != "" {
				if got.Escalation.Text != tc.wantText {
					t.Errorf("escalation = %q, want the text already held %q", got.Escalation.Text, tc.wantText)
				}
				return
			}
			parts := []string{"ESCALATED without gt escalate", "Severity: high"}
			if !tc.noFindings {
				parts = append(parts, "a defect")
			}
			for _, part := range parts {
				if !strings.Contains(got.Escalation.Text, part) {
					t.Errorf("escalation = %q, want it to hold %q", got.Escalation.Text, part)
				}
			}
			if tc.noFindings {
				if strings.Contains(got.Escalation.Text, "Findings:") {
					t.Errorf("escalation = %q, want no Findings: heading with no --finding", got.Escalation.Text)
				}
			} else if !strings.Contains(got.Escalation.Text, "Findings:") {
				t.Errorf("escalation = %q, want a Findings: heading before the findings", got.Escalation.Text)
			}
		})
	}
}

// TestEscalatedExitNotRecordedWarning: the warning for an escalated exit whose
// outbox write or seat read failed always names the escalation, adds the
// --finding values only when findings were given, and carries the failure's
// error.
func TestEscalatedExitNotRecordedWarning(t *testing.T) {
	t.Parallel()
	cause := errors.New("outbox lock cannot be taken")
	for name, tc := range map[string]struct {
		findings []string
		want     string
	}{
		"with findings names the escalation and the --finding values": {
			findings: []string{"a defect"},
			want:     "gt done: the escalation and the --finding values are not recorded in the outbox: " + cause.Error(),
		},
		"without findings names only the escalation": {
			want: "gt done: the escalation is not recorded in the outbox: " + cause.Error(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := escalatedExitNotRecordedWarning(tc.findings, cause); got != tc.want {
				t.Errorf("escalatedExitNotRecordedWarning(%q, %v) = %q, want %q", tc.findings, cause, got, tc.want)
			}
		})
	}
}

// readOutboxResult reads and validates the result.json at path.
func readOutboxResult(path string) (outbox.Result, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return outbox.Result{}, err
	}
	return outbox.Validate(raw, nil, doneFileSeatBead)
}
