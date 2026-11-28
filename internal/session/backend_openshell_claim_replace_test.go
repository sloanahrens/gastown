package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

const freeClaim = `{"session":"gt-gastown-sandbox-ace","gateway":""}`

// TestOpenshellHalfMadeReplace: a recordless sandbox whose claim is free and
// names this spawn's session and gateway is what a spawn killed between its
// create and its record leaves behind, so the spawn deletes it, drops the claim
// and creates once more, copying no transcript and ending no token (gt-kp3uz1).
// A missing, held or foreign claim keeps the sandbox and today's error; an
// unreadable claim, a failed delete and a failed claim removal fail the spawn
// with no second create, and the failed delete leaves the claim.
func TestOpenshellHalfMadeReplace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, claim   string // the claim file's content; "" writes none
		deleteErr     error
		removeFails   bool
		secondRefused bool
		wantErr       string
		wantDeletes   int
		wantCreates   int
		wantClaim     bool
	}{
		{name: "free matching claim", claim: freeClaim, wantDeletes: 1, wantCreates: 2},
		{name: "no claim", wantErr: "no record of it, so its seat is unknown", wantCreates: 1},
		{name: "claim of another gateway", claim: `{"session":"gt-gastown-sandbox-ace","gateway":"elsewhere"}`, wantErr: "no record of it, so its seat is unknown", wantCreates: 1, wantClaim: true},
		{name: "claim cannot be decoded", claim: "{", wantErr: "taking the claim of the recordless sandbox", wantCreates: 1, wantClaim: true},
		{name: "delete fails", claim: freeClaim, deleteErr: errors.New("gateway unreachable"), wantErr: "deleting the recordless sandbox", wantDeletes: 1, wantCreates: 1, wantClaim: true},
		{name: "claim removal fails", claim: freeClaim, removeFails: true, wantErr: "removing the claim of the recordless sandbox", wantDeletes: 1, wantCreates: 1, wantClaim: true},
		{name: "the create after the delete is refused too", claim: freeClaim, secondRefused: true, wantErr: "creating sandbox", wantDeletes: 1, wantCreates: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			// The registry exists empty in every row, so the claim probe can
			// read the lock path when no writer made it.
			must(t, os.MkdirAll(SandboxRegistryDir(town), 0o755))
			if tc.claim != "" {
				writeClaim(t, town, openshellTestSession, tc.claim)
			}
			gw := &replacedSeatGateway{held: true, deleteErr: tc.deleteErr, secondRefused: tc.secondRefused}
			b, _ := openshellTestBackend(town, openshellTestProfile, &sandbox.Fake{})
			probe := &claimProbeRevoker{t: t, town: town}
			b.revoker = probe
			run, swapped := gw.run, false
			b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
				if tc.removeFails && !swapped && openshellTestVerb(argv) == "delete" {
					// A directory at the claim's path fails its removal.
					swapped = true
					p := sandboxClaimPath(town, openshellTestSession)
					must(t, os.Remove(p))
					must(t, os.MkdirAll(filepath.Join(p, "held"), 0o755))
				}
				return run(ctx, argv, stdin, env)
			}

			_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Prepare = %v, want it to succeed", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			verbs := verbsOf(gw.calls)
			if got := countOf(verbs, "delete"); got != tc.wantDeletes {
				t.Errorf("deletes = %d (%q), want %d", got, verbs, tc.wantDeletes)
			}
			if gw.creates != tc.wantCreates {
				t.Errorf("creates = %d, want %d", gw.creates, tc.wantCreates)
			}
			if present, locked := claimState(t, town); present != tc.wantClaim || locked {
				t.Errorf("after the spawn: claim present=%v locked=%v, want present=%v unlocked", present, locked, tc.wantClaim)
			}
			if tc.wantErr != "" {
				return
			}
			// Nothing of the recordless sandbox is copied or revoked.
			if len(verbs) < 4 || !slices.Equal(verbs[:4], []string{"create", "get", "delete", "create"}) {
				t.Errorf("calls = %q, want create, get, delete, create", verbs)
			}
			if got := countOf(verbs, "download"); got != 0 {
				t.Errorf("downloads = %d, want none: a recordless sandbox has no transcript", got)
			}
			if probe.revokes != 0 {
				t.Errorf("revokes = %d, want none: a recordless sandbox names no seat", probe.revokes)
			}
			if _, ok := record(t, town); !ok {
				t.Error("a replaced recordless seat left no record")
			}
		})
	}
}
