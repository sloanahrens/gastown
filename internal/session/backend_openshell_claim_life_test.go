package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// failCloneWith fails the clone step, so populate fails after the create.
func failCloneWith(b *openshellBackend) {
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript }) {
			return nil, []byte("fatal: unable to access the repository"), errors.New("exit status 128")
		}
		return run(ctx, argv, stdin, env)
	}
}

// deletesOwnSandbox reports whether the spawn's last gateway call deletes its sandbox.
func deletesOwnSandbox(calls [][]string) bool {
	return len(calls) > 0 && slices.Equal(calls[len(calls)-1], []string{"openshell", "sandbox", "delete", openshellTestSession})
}

// record reads the spawn's record; a failed read fails the test.
func record(t *testing.T, town string) (SandboxRecord, bool) {
	t.Helper()
	rec, ok, err := ReadSandboxRecord(town, openshellTestSession)
	must(t, err)
	return rec, ok
}

// TestOpenshellHalfMadeClaimLifeSpawnHoldsThenReleases: the clone runs with the
// claim file on disk and its lock held; a successful spawn leaves no claim behind.
func TestOpenshellHalfMadeClaimLifeSpawnHoldsThenReleases(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	b, _ := openshellTestBackend(town, openshellTestProfile, openshellPrepareFake(map[string]string{"get": openshellReadyReply}))
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript }) {
			if present, locked := claimState(t, town); !present || !locked {
				t.Errorf("during the clone: claim present=%v locked=%v, want both", present, locked)
			}
		}
		return run(ctx, argv, stdin, env)
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if present, locked := claimState(t, town); present || locked {
		t.Fatalf("after the record: claim present=%v locked=%v, want neither", present, locked)
	}
	if _, ok := record(t, town); !ok {
		t.Fatal("a successful Prepare wrote no record")
	}
}

// TestOpenshellHalfMadeClaimLifeRollback: a failed populate revokes the seat token
// while the claim lock is held, then removes the claim; a failed delete unlocks it
// and revokes nothing (gt-5j8bcy).
func TestOpenshellHalfMadeClaimLifeRollback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		deleteErr   error
		wantPresent bool
		wantRevokes int
	}{
		{"delete succeeds", nil, false, 1},
		{"delete fails", errors.New("gateway unreachable"), true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			fake.Err = map[string]error{"delete": tc.deleteErr}
			b, _ := openshellTestBackend(town, openshellTestProfile, fake)
			writeTrackerRoute(t, town, openshellTestRig)
			trackerSeatToken(t, b, town)
			probe := &claimProbeRevoker{t: t, town: town}
			b.revoker = probe
			failCloneWith(b)

			_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
			if err == nil || !strings.Contains(err.Error(), "cloning "+openshellTestBranch) {
				t.Fatalf("err = %v, want the clone failure", err)
			}
			if got, want := strings.Contains(err.Error(), "rolling back sandbox"), tc.deleteErr != nil; got != want {
				t.Fatalf("err = %v, want the failed delete named = %v", err, want)
			}
			if present, locked := claimState(t, town); present != tc.wantPresent || locked {
				t.Fatalf("after the rollback: claim present=%v locked=%v, want present=%v unlocked", present, locked, tc.wantPresent)
			}
			if _, ok := record(t, town); ok {
				t.Fatal("a rolled-back spawn left a record")
			}
			if probe.revokes != tc.wantRevokes || tc.wantRevokes == 1 && !probe.lock {
				t.Fatalf("revokes = %d with the claim lock held = %v, want %d revokes with the lock held", probe.revokes, probe.lock, tc.wantRevokes)
			}
		})
	}
}

// TestOpenshellHalfMadeClaimLifeRemovalFailureIsNamed: a claim whose removal fails
// after the record is a warning, and its lock is free (gt-5j8bcy).
func TestOpenshellHalfMadeClaimLifeRemovalFailureIsNamed(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	b, _ := openshellTestBackend(town, openshellTestProfile, openshellPrepareFake(map[string]string{"get": openshellReadyReply}))
	var warnings []string
	b.warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript }) {
			claim := sandboxClaimPath(town, openshellTestSession)
			must(t, os.Remove(claim))
			must(t, os.MkdirAll(filepath.Join(claim, "held"), 0o755))
		}
		return run(ctx, argv, stdin, env)
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare = %v, want it to survive the unremovable claim", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "removing its claim after the record") {
		t.Fatalf("warnings = %q, want one about the claim after the record", warnings)
	}
	if _, locked := claimState(t, town); locked {
		t.Error("the claim lock is still held after its removal failed")
	}
}

// TestOpenshellHalfMadeClaimLifeUnwritableClaimRollsBack: a claim write that fails
// under the lock rolls back with the claim held, so the seat token is revoked before
// the lock is released and no record is written (gt-5j8bcy).
func TestOpenshellHalfMadeClaimLifeUnwritableClaimRollsBack(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(nil)
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	writeTrackerRoute(t, town, openshellTestRig)
	trackerSeatToken(t, b, town)
	probe := &claimProbeRevoker{t: t, town: town}
	b.revoker = probe
	// An empty directory at the claim path makes the write fail under the lock.
	must(t, os.MkdirAll(sandboxClaimPath(town, openshellTestSession), 0o755))

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "writing the sandbox claim") || strings.Contains(err.Error(), "rolling back") {
		t.Fatalf("err = %v, want the claim write failure with a clean rollback", err)
	}
	if !deletesOwnSandbox(fake.Calls()) {
		t.Errorf("calls = %q, want the spawn's sandbox deleted", fake.Calls())
	}
	if _, ok := record(t, town); ok {
		t.Fatal("a rolled-back spawn left a record")
	}
	if probe.revokes != 1 || !probe.lock {
		t.Fatalf("revokes = %d, claim lock held during the revoke = %v; want one revoke while the claim was held", probe.revokes, probe.lock)
	}
	if _, locked := claimState(t, town); locked {
		t.Fatal("after the rollback: the claim lock is still held")
	}
}

// TestOpenshellHalfMadeClaimLifeRefusedClaim: a claim refused before its lock is
// taken may be another writer's, so the spawn deletes only the sandbox it created,
// revokes no seat token, and leaves the record and the other writer's claim alone
// (gt-5j8bcy).
func TestOpenshellHalfMadeClaimLifeRefusedClaim(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, wantErr string
		deleteErr     error
		seated, held  bool
		breakRegistry bool
	}{
		{name: "held by another writer", wantErr: "held by another writer", seated: true, held: true},
		{name: "held, delete fails", wantErr: "held by another writer", deleteErr: errors.New("gateway unreachable"), seated: true, held: true},
		{name: "registry cannot be made", wantErr: "creating the sandbox registry", breakRegistry: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			fake := openshellPrepareFake(nil)
			fake.Err = map[string]error{"delete": tc.deleteErr}
			b, _ := openshellTestBackend(town, openshellTestProfile, fake)
			writeTrackerRoute(t, town, openshellTestRig)
			trackerSeatToken(t, b, town)
			revoker := &revokeFake{}
			b.revoker = revoker
			var before SandboxRecord
			if tc.seated {
				must(t, WriteSandboxRecord(town, SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}))
				before, _ = record(t, town)
			}
			if tc.held {
				held, err := writeSandboxClaim(town, openshellTestSession, "other-gateway")
				must(t, err)
				defer held.Unlock()
			}
			if tc.breakRegistry {
				must(t, os.MkdirAll(filepath.Dir(SandboxRegistryDir(town)), 0o755))
				must(t, os.WriteFile(SandboxRegistryDir(town), []byte("not a directory\n"), 0o600))
			}

			_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to name %q", err, tc.wantErr)
			}
			if tc.deleteErr != nil && !strings.Contains(err.Error(), tc.deleteErr.Error()) {
				t.Errorf("err = %v, want the failed delete named", err)
			}
			if !deletesOwnSandbox(fake.Calls()) {
				t.Errorf("calls = %q, want the spawn's sandbox deleted", fake.Calls())
			}
			if len(revoker.actors) != 0 {
				t.Errorf("revoked %v for a refused claim, want none", revoker.actors)
			}
			if tc.seated {
				if after, ok := record(t, town); !ok || !reflect.DeepEqual(after, before) {
					t.Errorf("the refused spawn removed or changed the seat's record: %+v", after)
				}
			}
			if tc.held {
				if _, locked := claimState(t, town); !locked {
					t.Error("the other writer's claim lock was released")
				}
				data, readErr := os.ReadFile(sandboxClaimPath(town, openshellTestSession))
				if readErr != nil || !strings.Contains(string(data), "other-gateway") {
					t.Errorf("the other writer's claim changed or is gone: %q (%v)", data, readErr)
				}
			}
		})
	}
}
