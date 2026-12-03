package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// mrlessBeads is a beads fake with no merge requests.
type mrlessBeads struct{ *beadsfake.Fake }

func (mrlessBeads) FindMRForBranchAny(string) (*beads.Issue, error) { return nil, nil }

// rigWithBareRepo is the rig at town/gastown with the shared bare repo every
// polecat git read opens, <rig>/.repo.git, as a real rig has one. No mayor/rig
// clone stands in for it.
func rigWithBareRepo(t *testing.T, town string) *rig.Rig {
	t.Helper()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	gitfake.New().InitBare(t, constants.RigBareRepoPath(r.Path))
	return r
}

// writeSeatFacts writes rigName/name's seat facts to its intent record and,
// when branch is set, the seat's branch to its session's sandbox record: the
// intent record does not hold the branch, so production reads it there
// (gt-432o05).
func writeSeatFacts(t *testing.T, town, rigName, name, branch string, f seatrecord.Fields) {
	t.Helper()
	seatrecord.Write(t, town, rigName, name, f)
	if branch == "" {
		return
	}
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: polecatSessionNameIn(rigName, name), Branch: branch}); err != nil {
		t.Fatalf("writing the sandbox record for %s/%s: %v", rigName, name, err)
	}
}

// gatewayOnlySeat passes a seat's gateway answer through as its host
// measurement, so a test that models no repository still drives the gateway
// and lost-work wiring (gt-zgoo3).
func gatewayOnlySeat(gone polecat.LiveGitState, _, _, _ string) polecat.LiveGitState {
	return gone
}

// A running sandbox's host worktree is a stale leftover, so check-recovery
// takes its git facts from the sandbox probe and never measures the host clone:
// a running sandbox or a gateway that cannot be asked reads unknown and keeps
// the seat out of reuse and nuke. A gone sandbox with nothing hooked reads
// clean, and the lost-work rule decides whether its work survived (gt-qq6rg.2);
// what survives in its host worktree is judged there (gt-zgoo3). A host seat is
// measured as before, here against a clone that does not exist.
func TestCheckRecoveryOfASandboxSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		agent       string
		probe       func(agent, session string) (polecat.LiveGitState, bool)
		wantLive    bool // the git source is "live": the seat was judged, not failed
		wantUnknown bool
	}{
		{"sandbox_gone_reads_clean", sandboxSeatAgent,
			func(string, string) (polecat.LiveGitState, bool) {
				return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
			}, true, false},
		{"sandbox_running_is_unknown", sandboxSeatAgent,
			func(string, string) (polecat.LiveGitState, bool) {
				return polecat.SandboxSeatGitState("", true, nil, "gt-ember"), true
			}, false, true},
		{"gateway_error_is_unknown", sandboxSeatAgent,
			func(string, string) (polecat.LiveGitState, bool) {
				return polecat.SandboxSeatGitState("", false, errors.New("connection refused"), "gt-ember"), true
			}, false, true},
		{"host_seat_is_measured", "deepseek-flash",
			func(string, string) (polecat.LiveGitState, bool) { return polecat.LiveGitState{}, false }, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			db := mrlessBeads{beadsfake.New()}
			writeSeatFacts(t, town, "gastown", "ember", "polecat/ember/gt-a+x", seatrecord.Fields{
				AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: tt.agent,
			})
			p := &polecat.Polecat{
				Name: "ember", State: polecat.StateDone, Branch: "polecat/ember/gt-a+x",
				// The host clone: gone, so any host measurement of it fails.
				ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown"),
			}

			status := checkRecoveryForPolecatWith(sandboxSeatEnv{probe: tt.probe, hostGitState: gatewayOnlySeat}, db, r, "gastown", "ember", p, false)

			if live := status.GitStateSource == polecat.GitStateSourceLive; live != tt.wantLive {
				t.Errorf("git state source = %q, want live=%v (verdict %s, blockers %v)", status.GitStateSource, tt.wantLive, status.Verdict, status.Blockers)
			}
			if unknown := status.GitStateSource == polecat.GitStateSourceUnknown; unknown != tt.wantUnknown {
				t.Errorf("git state source = %q, want unknown=%v (reason %q)", status.GitStateSource, tt.wantUnknown, status.GitStateReason)
			}
			if tt.wantLive && strings.Contains(strings.Join(status.Blockers, "\n"), "git_state") {
				t.Errorf("a gone sandbox seat carries a git blocker: %v", status.Blockers)
			}
			if tt.wantUnknown && (status.Reusable || status.SafeToNuke) {
				t.Errorf("a seat with unknown git state is reusable=%v safe_to_nuke=%v", status.Reusable, status.SafeToNuke)
			}
		})
	}
}

// The sandbox git state the recovery and nuke checks read: a gone sandbox is
// clean, anything the gateway did not affirm is an error every caller fails
// closed on, and the active-MR "git safe" answer needs an affirmed clean state.
func TestSandboxSeatGitStateHelpers(t *testing.T) {
	t.Parallel()
	gone := polecat.SandboxSeatGitState("", false, nil, "gt-ember")
	running := polecat.SandboxSeatGitState("", true, nil, "gt-ember")
	failed := polecat.SandboxSeatGitState("", false, errors.New("connection refused"), "gt-ember")

	if st, err := sandboxSeatGitState(gone); err != nil || !st.Clean || st.UnpushedCommits != 0 {
		t.Errorf("gone sandbox = %+v, %v; want a clean state", st, err)
	}
	for name, live := range map[string]polecat.LiveGitState{"running": running, "gateway_error": failed} {
		if st, err := sandboxSeatGitState(live); err == nil || st != nil {
			t.Errorf("%s = %+v, %v; want an error and no state", name, st, err)
		}
	}
	if !sandboxSeatGitSafe(gone) {
		t.Error("a gone sandbox is not git safe")
	}
	for name, live := range map[string]polecat.LiveGitState{
		"running":       running,
		"gateway_error": failed,
		"unpushed":      {Source: polecat.GitStateSourceLive, UnpushedCommits: 1},
		"dirty":         {Source: polecat.GitStateSourceLive, Dirty: true},
		"stash":         {Source: polecat.GitStateSourceLive, StashCount: 1},
	} {
		if sandboxSeatGitSafe(live) {
			t.Errorf("%s reads as git safe", name)
		}
	}
}

// With the sandbox gone, check-recovery tells lost work from a finished seat: a
// bead the seat left unfinished with no branch on origin and no resume_branch
// is lost work (NEEDS_RECOVERY, sandbox-work-lost, not safe to nuke); a branch on
// origin, a resume_branch, a finished bead, or no bead at all is not, and an
// origin that cannot be asked leaves the git state unknown (gt-qq6rg.3).
func TestCheckRecoveryOfAGoneSandboxSeatTellsLostWork(t *testing.T) {
	t.Parallel()
	const branch = "polecat/ember/gt-a+x"
	tests := []struct {
		name       string
		hook       string // the agent bead's hook_bead
		source     string // its last_source_issue
		workStatus string // the work bead's status
		resume     bool   // the work bead carries a resume_branch note
		onOrigin   bool
		originErr  error
		wantReason string // checked when set
		wantLost   bool
		wantSafe   bool
		wantUnk    bool
	}{
		{name: "hooked_open_nothing_pushed", hook: "gt-work", workStatus: "open", wantReason: "sandbox-work-lost", wantLost: true},
		{name: "source_open_hook_cleared_nothing_pushed", source: "gt-work", workStatus: "open", wantReason: "sandbox-work-lost", wantLost: true},
		{name: "hooked_open_branch_on_origin", hook: "gt-work", workStatus: "open", onOrigin: true, wantReason: "hook-still-set"},
		{name: "hooked_open_resume_branch", hook: "gt-work", workStatus: "open", resume: true, wantReason: "hook-still-set"},
		{name: "source_open_branch_on_origin", source: "gt-work", workStatus: "open", onOrigin: true, wantSafe: true},
		{name: "bead_closed", hook: "gt-work", workStatus: "closed", wantSafe: true},
		{name: "no_bead", wantSafe: true},
		{name: "origin_cannot_be_asked", source: "gt-work", workStatus: "open", originErr: errors.New("forgejo unreachable"), wantUnk: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			db := mrlessBeads{beadsfake.New()}
			writeSeatFacts(t, town, "gastown", "ember", branch, seatrecord.Fields{
				AgentState: "done", HookBead: tt.hook, CleanupStatus: string(polecat.CleanupClean),
				Agent: sandboxSeatAgent, LastSourceIssue: tt.source,
			})
			if tt.workStatus != "" {
				if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
					t.Fatal(err)
				}
				status := tt.workStatus
				upd := beads.UpdateOptions{Status: &status}
				if tt.resume {
					upd.AppendNotes = "resume_branch: " + branch
				}
				if err := db.Update("gt-work", upd); err != nil {
					t.Fatal(err)
				}
			}
			p := &polecat.Polecat{Name: "ember", State: polecat.StateIdle, Branch: branch, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(_, b string) (bool, error) {
					if b != branch {
						t.Errorf("origin asked about %q, want the branch the agent bead recorded", b)
					}
					return tt.onOrigin, tt.originErr
				},
			}

			status := checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, false)

			if lost := status.Reason == "sandbox-work-lost"; lost != tt.wantLost {
				t.Errorf("lost work = %v, want %v (verdict %s reason %s blockers %v)", lost, tt.wantLost, status.Verdict, status.Reason, status.Blockers)
			}
			if tt.wantLost && (status.SafeToNuke || status.Reusable || !status.NeedsRecovery) {
				t.Errorf("lost work is safe_to_nuke=%v reusable=%v needs_recovery=%v", status.SafeToNuke, status.Reusable, status.NeedsRecovery)
			}
			if tt.wantReason != "" && status.Reason != tt.wantReason {
				t.Errorf("reason = %q, want %q (blockers %v)", status.Reason, tt.wantReason, status.Blockers)
			}
			if tt.wantSafe && !status.SafeToNuke {
				t.Errorf("verdict %s reason %s blockers %v, want safe to nuke", status.Verdict, status.Reason, status.Blockers)
			}
			if tt.wantUnk && status.GitStateSource != polecat.GitStateSourceUnknown {
				t.Errorf("git state source = %q, want unknown when origin cannot be asked", status.GitStateSource)
			}
		})
	}
}

// An agent bead that recorded no branch names nothing to look for on origin, so
// check-recovery asks origin nothing, then reaches the manager's answer for the
// same seat — the "records no branch" failure, which the status reports as an
// unknown git state that clears nothing — instead of borrowing the host
// polecat's branch and clearing a seat the manager holds (gt-cu66c).
func TestSandboxLostWorkFactsAgreeWithManagerWhenAgentBeadRecordsNoBranch(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	db := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{
		AgentState: "done", CleanupStatus: string(polecat.CleanupClean),
		Agent: sandboxSeatAgent, LastSourceIssue: "gt-work",
	})
	if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	// The host polecat's branch is on origin; it must not stand in for the
	// branch the sandbox never recorded.
	hostBranch := "polecat/toast/gt-a+x"
	p := &polecat.Polecat{Name: "ember", State: polecat.StateIdle, Branch: hostBranch, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}
	askedOrigin := ""
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: gatewayOnlySeat,
		remoteBranch: func(_, branch string) (bool, error) {
			askedOrigin = branch
			return true, nil
		},
	}

	status := checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, false)

	if askedOrigin != "" {
		t.Errorf("origin was asked about %q; an agent bead that records no branch names none to ask", askedOrigin)
	}
	// The manager's copy of this check reaches the same answer for the same
	// bead, pinned there by TestSandboxLostWorkFactsFailClosedWhenTheAnswerIsUnknown.
	if status.GitStateSource != polecat.GitStateSourceUnknown {
		t.Errorf("git state source = %q, want unknown as the manager reports it (verdict %s, blockers %v)", status.GitStateSource, status.Verdict, status.Blockers)
	}
	if !strings.Contains(status.GitStateReason, "records no branch") {
		t.Errorf("git state reason = %q, want the manager's \"records no branch\"", status.GitStateReason)
	}
	if status.Reusable || status.SafeToNuke || status.Reason == "sandbox-work-lost" {
		t.Errorf("seat = usable:%v safe:%v reason:%q; an unknown answer decides none of them", status.Reusable, status.SafeToNuke, status.Reason)
	}
}

// goneSeatRecoveryCheck runs check-recovery for a gone sandbox seat that recorded no branch (gt-pemnyi).
func goneSeatRecoveryCheck(t *testing.T, judged polecat.LiveGitState, onOrigin bool) (RecoveryStatus, string) {
	t.Helper()
	town := t.TempDir()
	r := rigWithBareRepo(t, town)
	db := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: sandboxSeatAgent, LastSourceIssue: "gt-work"})
	if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	p := &polecat.Polecat{Name: "ember", State: polecat.StateIdle, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}
	asked := ""
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: func(_ polecat.LiveGitState, _, _, _ string) polecat.LiveGitState { return judged },
		remoteBranch: func(_, branch string) (bool, error) { asked = branch; return onOrigin, nil },
	}
	return checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, false), asked
}

// A judged branch on origin clears a gone sandbox seat that recorded no branch.
func TestRecoveryGoneSeatBranchOnOrigin(t *testing.T) {
	t.Parallel()
	const judgedBranch = "polecat/ember/gt-work+j2"
	status, asked := goneSeatRecoveryCheck(t, polecat.LiveGitState{Branch: judgedBranch, Source: polecat.GitStateSourceLive}, true)
	if asked != judgedBranch {
		t.Fatalf("origin was asked about %q, want the judged branch %q", asked, judgedBranch)
	}
	if status.Reason == "sandbox-work-lost" || !status.SafeToNuke || status.NeedsRecovery {
		t.Fatalf("verdict=%s safe=%v needs_recovery=%v blockers=%v, want safe to nuke", status.Verdict, status.SafeToNuke, status.NeedsRecovery, status.Blockers)
	}
}

// A judged branch absent from origin is lost work; a blank one keeps the unknown answer.
func TestRecoveryGoneSeatBranchOtherRows(t *testing.T) {
	t.Parallel()
	const judgedBranch = "polecat/ember/gt-work+j2"
	tests := []struct {
		name      string
		judged    polecat.LiveGitState
		wantAsked string
		wantLost  bool
		wantUnk   bool
	}{
		{"judged_branch_absent_from_origin", polecat.LiveGitState{Branch: judgedBranch, Source: polecat.GitStateSourceLive}, judgedBranch, true, false},
		{"blank_judged_branch", polecat.LiveGitState{Source: polecat.GitStateSourceLive}, "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, asked := goneSeatRecoveryCheck(t, tt.judged, false)
			if asked != tt.wantAsked {
				t.Fatalf("origin asked about %q, want %q", asked, tt.wantAsked)
			}
			if lost := status.Reason == "sandbox-work-lost"; lost != tt.wantLost {
				t.Fatalf("reason = %q, want lost=%v (blockers %v)", status.Reason, tt.wantLost, status.Blockers)
			}
			if tt.wantUnk && (status.GitStateSource != polecat.GitStateSourceUnknown || !strings.Contains(status.GitStateReason, "records no branch")) {
				t.Fatalf("git state = %q %q, want unknown naming the blank record", status.GitStateSource, status.GitStateReason)
			}
		})
	}
}

// workShowFailsBeads is a beads fake whose Show fails for one bead.
type workShowFailsBeads struct {
	mrlessBeads
	id string
}

func (f workShowFailsBeads) Show(id string) (*beads.Issue, error) {
	if id == f.id {
		return nil, errors.New("dolt unreachable")
	}
	return f.mrlessBeads.Show(id)
}

// workMissingBeads reports one bead as absent with no error, the nil answer
// that is a gone bead rather than an unreadable one.
type workMissingBeads struct {
	mrlessBeads
	id string
}

func (f workMissingBeads) Show(id string) (*beads.Issue, error) {
	if id == f.id {
		return nil, nil
	}
	return f.mrlessBeads.Show(id)
}

// The nuke safety check is the gate that deletes a seat, so it asks the same
// lost-work question check-recovery does: a sandbox the gateway says is gone
// reads clean, which is not finished. Unfinished work with no branch on origin
// and no resume_branch refuses the nuke; a branch on origin, a resume_branch, a
// finished bead or a host seat does not; an origin or a bead that cannot be read
// refuses it and says so, as does a bead that recorded no branch to ask about
// (gt-qq6rg.3, gt-cu66c).
func TestCheckPolecatSafetyOfAGoneSandboxSeat(t *testing.T) {
	t.Parallel()
	const branch = "polecat/ember/gt-a+x"
	tests := []struct {
		name       string
		host       bool // the seat is a host seat, not a sandbox seat
		noBranch   bool // the agent bead recorded no branch
		source     string
		workStatus string
		resume     bool
		onOrigin   bool
		originErr  error
		showFails  bool
		want       string // substring of a refusal reason; "" for a safe nuke
	}{
		{name: "unfinished_nothing_pushed", source: "gt-work", workStatus: "open", want: "work lost: sandbox gone with gt-work unfinished"},
		{name: "branch_on_origin", source: "gt-work", workStatus: "open", onOrigin: true},
		{name: "resume_branch", source: "gt-work", workStatus: "open", resume: true},
		{name: "bead_finished", source: "gt-work", workStatus: "closed"},
		{name: "no_bead"},
		{name: "host_seat_is_not_checked", host: true, source: "gt-work", workStatus: "open"},
		{name: "origin_cannot_be_asked", source: "gt-work", workStatus: "open", originErr: errors.New("forgejo unreachable"), want: "cannot check whether the sandbox's work survived"},
		{name: "work_bead_cannot_be_read", source: "gt-work", workStatus: "open", showFails: true, want: "could not read gt-work for a resume_branch"},
		{name: "no_branch_recorded", source: "gt-work", workStatus: "open", noBranch: true, onOrigin: true, want: "records no branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			var db recoveryBeads = fake
			if tt.showFails {
				db = workShowFailsBeads{fake, "gt-work"}
			}
			agent := sandboxSeatAgent
			if tt.host {
				agent = "deepseek-flash"
			}
			recorded := branch
			if tt.noBranch {
				recorded = ""
			}
			writeSeatFacts(t, town, "gastown", "ember", recorded, seatrecord.Fields{
				AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: agent, LastSourceIssue: tt.source,
			})
			if tt.workStatus != "" {
				if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
					t.Fatal(err)
				}
				status := tt.workStatus
				upd := beads.UpdateOptions{Status: &status}
				if tt.resume {
					upd.AppendNotes = "resume_branch: " + branch
				}
				if err := fake.Update("gt-work", upd); err != nil {
					t.Fatal(err)
				}
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					if tt.host {
						return polecat.LiveGitState{}, false
					}
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(_, b string) (bool, error) {
					if tt.noBranch {
						t.Errorf("origin was asked about %q; an agent bead that records no branch names none to ask", b)
					}
					return tt.onOrigin, tt.originErr
				},
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", Branch: branch, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, db, env)

			joined := strings.Join(result.Reasons, " | ")
			if tt.want == "" && len(result.Reasons) != 0 {
				t.Errorf("nuke refused: %s", joined)
			}
			if tt.want != "" && !strings.Contains(joined, tt.want) {
				t.Errorf("reasons = %q, want one containing %q", joined, tt.want)
			}
		})
	}
}

// goneSeatNukeCheck runs the nuke safety check for a done gone sandbox seat
// whose agent bead recorded no branch, returning the branch origin was asked
// about, "" when it was not (gt-r7bhxl).
func goneSeatNukeCheck(t *testing.T, judged polecat.LiveGitState, onOrigin bool) (result *SafetyCheckResult, asked string) {
	t.Helper()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{
		AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: sandboxSeatAgent,
		LastSourceIssue: "gt-work",
	})
	if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
		t.Fatal(err)
	}
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
		},
		hostGitState: func(_ polecat.LiveGitState, _, _, recorded string) polecat.LiveGitState {
			if recorded != "" {
				t.Errorf("host judgement was given recorded branch %q; the bead recorded none", recorded)
			}
			return judged
		},
		remoteBranch: func(_, branch string) (bool, error) {
			asked = branch
			return onOrigin, nil
		},
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
	}
	return checkPolecatSafetyWith("gastown", "ember", r, get, fake, env), asked
}

// A gone sandbox seat whose judged branch is on origin is not refused (gt-r7bhxl).
func TestNukeGateGoneSeatBranchOnOrigin(t *testing.T) {
	t.Parallel()
	const judgedBranch = "polecat/ember/gt-work+j2"
	result, asked := goneSeatNukeCheck(t, polecat.LiveGitState{Branch: judgedBranch, Source: polecat.GitStateSourceLive}, true)
	if joined := strings.Join(result.Reasons, " | "); len(result.Reasons) != 0 {
		t.Fatalf("nuke refused a gone seat whose judged branch is on origin: %s", joined)
	}
	if asked != judgedBranch {
		t.Fatalf("origin was asked about %q, want the judged branch %q", asked, judgedBranch)
	}
}

// A gone sandbox seat keeps the fail-closed answers when the judged branch
// cannot clear it: absent from origin is work lost, blank is unknown (gt-r7bhxl).
func TestNukeGateGoneSeatBranchNotOnOrigin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		judged polecat.LiveGitState
		want   string
	}{
		{"judged_branch_absent_from_origin", polecat.LiveGitState{Branch: "polecat/ember/gt-work+j2", Source: polecat.GitStateSourceLive}, "work lost: sandbox gone with gt-work unfinished"},
		{"blank_judged_branch", polecat.LiveGitState{Source: polecat.GitStateSourceLive}, "cannot check whether the sandbox's work survived"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, _ := goneSeatNukeCheck(t, tt.judged, false)
			if joined := strings.Join(result.Reasons, " | "); !strings.Contains(joined, tt.want) {
				t.Fatalf("reasons = %q, want one containing %q", joined, tt.want)
			}
		})
	}
}

// A sandbox seat the patrol calls dead is never nuked with its work at risk.
// While the gateway still lists the sandbox its git state cannot be measured, so
// the gate refuses on the work the seat holds against the bead; once the gateway
// affirms the sandbox gone, the work reads as lost and the same verdict
// (sandbox-work-lost) refuses the nuke and sends the bead back for rework
// (gt-tj446, gt-qq6rg.3).
func TestCheckPolecatSafetyOfADeadSandboxSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		live polecat.LiveGitState // the gateway's answer for the seat
		want string               // substring of a refusal reason
	}{
		{
			name: "listed in a terminal failure phase",
			live: polecat.SandboxSeatGitState("", true, nil, "gt-ember"),
			want: "gt-work",
		},
		{
			name: "gone after the death",
			live: polecat.SandboxSeatGitState("", false, nil, "gt-ember"),
			want: "work lost: sandbox gone with gt-work unfinished",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			writeSeatFacts(t, town, "gastown", "ember", "polecat/ember/gt-a+x", seatrecord.Fields{
				AgentState: "working", HookBead: "gt-work", CleanupStatus: string(polecat.CleanupClean),
				Agent: sandboxSeatAgent,
			})
			if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			env := sandboxSeatEnv{
				probe:        func(string, string) (polecat.LiveGitState, bool) { return tt.live, true },
				hostGitState: gatewayOnlySeat,
				remoteBranch: func(_, _ string) (bool, error) { return false, nil },
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x"}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, fake, env)

			joined := strings.Join(result.Reasons, " | ")
			if !result.Blocked {
				t.Fatalf("a dead sandbox seat holding gt-work is nukable; want refused (reasons %q)", joined)
			}
			if !strings.Contains(joined, tt.want) {
				t.Fatalf("reasons = %q, want one containing %q", joined, tt.want)
			}
		})
	}
}

// The nuke gate accepts an idle, clean sandbox seat when neither --force nor
// --dry-run is set: the seat has a gone sandbox, a clean cleanup_status and no
// hook, which is every fact the gate reads (gt-xlazq).
func TestNukeOfAnIdleCleanSandboxSeatNeedsNoForce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
	fake := mrlessBeads{beadsfake.New()}
	writeSeatFacts(t, town, "gastown", "ember", "polecat/ember/gt-a+x", seatrecord.Fields{
		AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: sandboxSeatAgent,
	})
	env := sandboxSeatEnv{
		probe: func(string, string) (polecat.LiveGitState, bool) {
			return polecat.SandboxSeatGitState("", false, nil, "gt-gastown-p-ember"), true
		},
		hostGitState: gatewayOnlySeat,
		remoteBranch: func(_, _ string) (bool, error) { return true, nil },
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", Branch: "polecat/ember/gt-a+x"}, nil
	}

	var out strings.Builder
	err := nukeSafetyRefusal(&out, []polecatTarget{{rigName: "gastown", polecatName: "ember"}}, false, false,
		func(p polecatTarget) *SafetyCheckResult {
			return checkPolecatSafetyWith(p.rigName, p.polecatName, r, get, fake, env)
		})

	if err != nil {
		t.Fatalf("the nuke gate refused an idle clean sandbox seat: %v\n%s", err, out.String())
	}
}

// Both lost-work checks now ask origin about the branch one shared rule names,
// and that rule trims: a record that is only whitespace names nothing to ask
// about, so the checks fail closed rather than query origin for " ". A parsed
// agent bead cannot carry the case — parsing a description trims the value — so
// the rule is pinned directly where the checks delegate to it (gt-cu66c).
func TestSandboxSeatOriginBranchTrimsWhitespace(t *testing.T) {
	t.Parallel()
	for name, fields := range map[string]*beads.AgentFields{
		"no_fields":    nil,
		"empty_fields": {},
		"empty_branch": {Branch: ""},
		"space_branch": {Branch: " \t"},
	} {
		branch, reason := polecat.SandboxSeatOriginBranch(fields)
		if branch != "" || !strings.Contains(reason, "records no branch") {
			t.Errorf("%s: SandboxSeatOriginBranch = (%q, %q), want no branch and a records-no-branch reason", name, branch, reason)
		}
	}
	if branch, reason := polecat.SandboxSeatOriginBranch(&beads.AgentFields{Branch: "  polecat/ember/gt-a+x\t"}); branch != "polecat/ember/gt-a+x" || reason != "" {
		t.Errorf("branch surrounded by space = (%q, %q), want the trimmed branch and no reason", branch, reason)
	}
}

// landingNote is a work bead's landing record: the block land.Land appends to a
// bead it landed, which a no-changes close never carries.
const landingNote = "LANDING RECORD\nlanded_commit: 0123456789abcdef\npatch_id: p1\n"

// A sandbox seat whose agent bead recorded no branch is judged by its issue:
// check-recovery calls it safe when the issue landed — closed with a landing
// record and no branch for it left on origin — and keeps today's unknown git
// state for an open issue, a no-changes close, a surviving branch, an
// unreadable issue and an origin that cannot be asked (gt-xhnn3).
func TestCheckRecoveryOfASandboxSeatWithNoRecordedBranchTellsItsLanding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    string // the work bead's status
		notes     string // appended to the work bead
		seatOnRef string // seat a generated polecat branch for the issue on origin names
		showFails bool   // the work bead cannot be read
		missing   bool   // the work bead no longer exists, reported as nil, nil
		originErr error  // origin cannot be asked
		wantUnk   string // substring of the unknown reason; "" wants the safe case
	}{
		{name: "landed_no_branch_on_origin", status: string(beads.StatusClosed), notes: landingNote},
		{name: "no_changes_close_is_not_a_landing", status: string(beads.StatusClosed), wantUnk: "closed with no landing record"},
		{name: "open_issue_that_landed", status: string(beads.StatusOpen), notes: landingNote, wantUnk: "is open"},
		{name: "branch_for_the_seat_and_issue_on_origin", status: string(beads.StatusClosed), notes: landingNote, seatOnRef: "ember", wantUnk: "still exists on origin"},
		{name: "another_seats_branch_for_the_issue_on_origin", status: string(beads.StatusClosed), notes: landingNote, seatOnRef: "furiosa"},
		{name: "issue_no_longer_exists", status: string(beads.StatusClosed), missing: true},
		{name: "origin_cannot_be_asked", status: string(beads.StatusClosed), notes: landingNote, originErr: errors.New("forgejo unreachable"), wantUnk: "could not ask origin whether a branch for gt-work survived"},
		{name: "issue_cannot_be_read", status: string(beads.StatusOpen), showFails: true, wantUnk: "could not read gt-work for a resume_branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			fake := mrlessBeads{beadsfake.New()}
			var db recoveryBeads = fake
			switch {
			case tt.showFails:
				db = workShowFailsBeads{fake, "gt-work"}
			case tt.missing:
				db = workMissingBeads{fake, "gt-work"}
			}
			// The stale self-report a reaped sandbox seat carries.
			writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{
				AgentState: "done", CleanupStatus: string(polecat.CleanupUnpushed), Agent: sandboxSeatAgent,
				LastSourceIssue: "gt-work",
			})
			if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			if !tt.showFails && !tt.missing {
				status := tt.status
				if err := fake.Update("gt-work", beads.UpdateOptions{Status: &status, AppendNotes: tt.notes}); err != nil {
					t.Fatal(err)
				}
			}
			asked := ""
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				survivingBranches: func(_, issueID string) ([]string, error) {
					asked = issueID
					if tt.originErr != nil {
						return nil, tt.originErr
					}
					if tt.seatOnRef != "" {
						return []string{"polecat/" + tt.seatOnRef + "/gt-work+zzz"}, nil
					}
					return nil, nil
				},
			}
			p := &polecat.Polecat{Name: "ember", State: polecat.StateIdle, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}

			status := checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, false)

			if tt.wantUnk == "" {
				wantAsked := "gt-work"
				if tt.missing {
					wantAsked = "" // a bead that is gone never reaches origin
				}
				if asked != wantAsked {
					t.Errorf("origin asked about %q, want %q", asked, wantAsked)
				}
				if status.GitStateSource != polecat.GitStateSourceLive {
					t.Errorf("git state = %q %q, want live", status.GitStateSource, status.GitStateReason)
				}
				if !status.SafeToNuke || !status.Reusable {
					t.Errorf("landed seat safe=%v reusable=%v (verdict %s reason %s blockers %v), want safe and reusable", status.SafeToNuke, status.Reusable, status.Verdict, status.Reason, status.Blockers)
				}
				return
			}
			if status.GitStateSource != polecat.GitStateSourceUnknown || !strings.Contains(status.GitStateReason, tt.wantUnk) {
				t.Errorf("git state = %q %q, want unknown naming %q", status.GitStateSource, status.GitStateReason, tt.wantUnk)
			}
			if status.Reusable || status.SafeToNuke || status.Reason == "sandbox-work-lost" {
				t.Errorf("an unknown answer decided reusable=%v safe=%v reason=%q", status.Reusable, status.SafeToNuke, status.Reason)
			}
		})
	}
}

// The nuke gate gives a sandbox seat that recorded no branch the same verdict
// check-recovery does: the landed seat is nukable, and an open issue, a
// no-changes close, a surviving branch, an unreadable issue or an origin that
// cannot be asked each refuses the nuke (gt-xhnn3, gt-cu66c).
func TestCheckPolecatSafetyOfASandboxSeatWithNoRecordedBranchTellsItsLanding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    string
		notes     string
		seatOnRef string // seat a generated polecat branch for the issue on origin names
		showFails bool
		originErr error
		want      string // substring of a refusal reason; "" for a safe nuke
	}{
		{name: "landed_no_branch_on_origin", status: string(beads.StatusClosed), notes: landingNote},
		{name: "no_changes_close_is_not_a_landing", status: string(beads.StatusClosed), want: "closed with no landing record"},
		{name: "open_issue_that_landed", status: string(beads.StatusOpen), notes: landingNote, want: "is open"},
		{name: "branch_for_the_seat_and_issue_on_origin", status: string(beads.StatusClosed), notes: landingNote, seatOnRef: "ember", want: "still exists on origin"},
		{name: "another_seats_branch_for_the_issue_on_origin", status: string(beads.StatusClosed), notes: landingNote, seatOnRef: "furiosa"},
		{name: "origin_cannot_be_asked", status: string(beads.StatusClosed), notes: landingNote, originErr: errors.New("forgejo unreachable"), want: "could not ask origin whether a branch for gt-work survived"},
		{name: "issue_cannot_be_read", status: string(beads.StatusOpen), showFails: true, want: "could not read gt-work for a resume_branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			fake := mrlessBeads{beadsfake.New()}
			var db recoveryBeads = fake
			if tt.showFails {
				db = workShowFailsBeads{fake, "gt-work"}
			}
			writeSeatFacts(t, town, "gastown", "ember", "", seatrecord.Fields{
				AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: sandboxSeatAgent,
				LastSourceIssue: "gt-work",
			})
			if _, err := fake.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			if !tt.showFails {
				status := tt.status
				if err := fake.Update("gt-work", beads.UpdateOptions{Status: &status, AppendNotes: tt.notes}); err != nil {
					t.Fatal(err)
				}
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState: gatewayOnlySeat,
				survivingBranches: func(_, _ string) ([]string, error) {
					if tt.originErr != nil {
						return nil, tt.originErr
					}
					if tt.seatOnRef != "" {
						return []string{"polecat/" + tt.seatOnRef + "/gt-work+zzz"}, nil
					}
					return nil, nil
				},
			}
			get := func(string) (*polecat.Polecat, error) {
				return &polecat.Polecat{Name: "ember", ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}, nil
			}

			result := checkPolecatSafetyWith("gastown", "ember", r, get, db, env)

			joined := strings.Join(result.Reasons, " | ")
			if tt.want == "" && len(result.Reasons) != 0 {
				t.Errorf("nuke refused: %s", joined)
			}
			if tt.want != "" && !strings.Contains(joined, tt.want) {
				t.Errorf("reasons = %q, want one containing %q", joined, tt.want)
			}
		})
	}
}

// TestAgentBeadRetireReconcileRecord: --reconcile-cleanup rewrites the stale
// has_unpushed a reaped sandbox seat carries once its issue is landed and no
// branch for it survives on origin, writing only the seat's intent record. It
// leaves both the record and the agent bead alone for every case that keeps
// today's refusal — here a no-changes close, which is not a landing — and the
// reconciled seat's agent bead still carries the stale status, because the
// reconcile no longer writes it (gt-xhnn3, gt-xewp5b).
func TestAgentBeadRetireReconcileRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    string
		notes     string
		wantClean bool
	}{
		{name: "landed_no_branch_on_origin", status: string(beads.StatusClosed), notes: landingNote, wantClean: true},
		{name: "no_changes_close_is_not_a_landing", status: string(beads.StatusClosed)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := rigWithBareRepo(t, town)
			db := mrlessBeads{beadsfake.New()}
			agentID := polecatBeadIDForRig(r, "gastown", "ember")
			if _, err := db.Create(beads.CreateOptions{
				ID: agentID, Title: agentID, Labels: []string{"gt:agent"}, Priority: -1,
				Description: beads.FormatAgentDescription(agentID, &beads.AgentFields{
					RoleType: "polecat", Rig: "gastown", AgentState: string(beads.AgentStateIdle),
					CleanupStatus: string(polecat.CleanupUnpushed), Agent: sandboxSeatAgent,
					LastSourceIssue: "gt-work",
				}),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Create(beads.CreateOptions{ID: "gt-work", Title: "work", Priority: 2}); err != nil {
				t.Fatal(err)
			}
			status := tt.status
			if err := db.Update("gt-work", beads.UpdateOptions{Status: &status, AppendNotes: tt.notes}); err != nil {
				t.Fatal(err)
			}
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				hostGitState:      gatewayOnlySeat,
				survivingBranches: func(string, string) ([]string, error) { return nil, nil },
				// The intent record answers the seat's fields, so the check takes
				// them from the record, not the agent bead (which is still seeded
				// and reread below). It carries the stale status and the idle
				// state the reconcile acts on, or no candidate is formed.
				seatFields: func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
					return &beads.AgentFields{
						RoleType: "polecat", Rig: "gastown", AgentState: string(beads.AgentStateIdle),
						CleanupStatus: string(polecat.CleanupUnpushed), Agent: sandboxSeatAgent,
						LastSourceIssue: "gt-work",
					}, nil
				},
			}
			p := &polecat.Polecat{Name: "ember", State: polecat.StateIdle, ClonePath: filepath.Join(town, "gastown", "polecats", "ember", "gastown")}

			got := checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, true)

			if got.Reconciled != tt.wantClean {
				t.Errorf("reconciled = %v, want %v (verdict %s reason %s blockers %v)", got.Reconciled, tt.wantClean, got.Verdict, got.Reason, got.Blockers)
			}
			rec, err := intent.Read(town, polecatIntentSeat("gastown", "ember"))
			if err != nil {
				t.Fatalf("read the intent record: %v", err)
			}
			want := ""
			if tt.wantClean {
				want = string(polecat.CleanupClean)
			}
			if rec.CleanupStatus != want {
				t.Errorf("intent record cleanup_status = %q, want %q", rec.CleanupStatus, want)
			}
			// No agent-bead call is made: the stale status the bead held is
			// still there whether or not the record was reconciled.
			_, fields, err := beads.GetAgentBead(db, agentID)
			if err != nil || fields == nil {
				t.Fatalf("rereading the agent bead: %v", err)
			}
			if polecat.CleanupStatus(fields.CleanupStatus) != polecat.CleanupUnpushed {
				t.Errorf("agent bead cleanup_status = %q, want the untouched %q",
					fields.CleanupStatus, polecat.CleanupUnpushed)
			}
		})
	}
}

// check-recovery judges a gone sandbox seat from its host worktree through the
// injected git seam: the recovery path runs the production measurement over a
// repository model and takes its answer from that measurement. A commit the
// pushed branch lacks reports NEEDS_RECOVERY naming its count, and a seat whose
// commits are all on the pushed branch reports safe (gt-zgoo3).
func TestCheckRecoveryGoneSandboxWithHostWorktreeThroughTheSeam(t *testing.T) {
	t.Parallel()
	const branch = "polecat/ember/gt-a+x"
	tests := []struct {
		name     string
		push     bool // the seat's commit is on the pushed branch
		wantSafe bool
		want     string // blocker substring
	}{
		{
			name: "a host worktree holding a unique commit blocks and names it",
			want: "unpushed_commits=1",
		},
		{
			name:     "every commit on the pushed branch reads safe",
			push:     true,
			wantSafe: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			r := &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}
			clonePath := filepath.Join(r.Path, "polecats", "ember", "gastown")

			// The seat's host worktree is a checkout of the rig's shared bare repo,
			// <rig>/.repo.git, as a real polecat worktree is: one commit on its
			// polecat branch, pushed or not as the case says. That bare repo is the
			// origin the push lands in and the repo the shared-ref read opens.
			fakeGit := gitfake.New()
			origin := constants.RigBareRepoPath(r.Path)
			fakeGit.InitBare(t, origin)
			base := fakeGit.Commit(t, origin, "main", "initial", map[string]string{"README.md": "# Test\n"})
			fakeGit.SetRef(t, origin, "refs/remotes/origin/main", base)
			fakeGit.SetRef(t, origin, "refs/heads/"+branch, base)
			fakeGit.Clone(t, origin, clonePath)
			if err := fakeGit.OpenBranchRepo(clonePath).CheckoutNewBranch(branch, "HEAD"); err != nil {
				t.Fatalf("check out %s: %v", branch, err)
			}
			if err := os.WriteFile(filepath.Join(clonePath, "fix.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fakeGit.CommitWorktree(t, clonePath, "the seat's fix")
			if tt.push {
				host := fakeGit.OpenBranchRepo(clonePath)
				if err := host.Push("origin", branch, false); err != nil {
					t.Fatalf("push %s: %v", branch, err)
				}
				// A worktree's remote-tracking refs live in the rig's shared repo,
				// so the push shows there as origin/<branch> at the pushed commit.
				pushed, err := host.Rev("HEAD")
				if err != nil {
					t.Fatalf("rev HEAD: %v", err)
				}
				fakeGit.SetRef(t, origin, "refs/remotes/origin/"+branch, pushed)
			}

			db := mrlessBeads{beadsfake.New()}
			writeSeatFacts(t, town, "gastown", "ember", branch, seatrecord.Fields{
				AgentState: "done", CleanupStatus: string(polecat.CleanupClean), Agent: sandboxSeatAgent,
			})
			p := &polecat.Polecat{Name: "ember", State: polecat.StateDone, Branch: branch, ClonePath: clonePath}

			var opened []string
			env := sandboxSeatEnv{
				probe: func(string, string) (polecat.LiveGitState, bool) {
					return polecat.SandboxSeatGitState("", false, nil, "gt-ember"), true
				},
				// The pushed branch is on origin, so the lost-work rule holds.
				remoteBranch: func(_, _ string) (bool, error) { return true, nil },
				gits: polecat.SandboxSeatGitOpener{
					Open: func(dir string) polecat.SandboxSeatGitRepo {
						opened = append(opened, dir)
						return fakeGit.OpenBranchRepo(dir)
					},
					OpenDir: func(gitDir, _ string) polecat.SandboxSeatGitRepo {
						return fakeGit.OpenBranchRepo(gitDir)
					},
				},
			}

			status := checkRecoveryForPolecatWith(env, db, r, "gastown", "ember", p, false)

			if len(opened) == 0 {
				t.Fatal("the seat's host worktree was never measured")
			}
			for _, dir := range opened {
				if dir != clonePath {
					t.Fatalf("repositories opened %v, want only the seat's host worktree %q", opened, clonePath)
				}
			}
			if tt.wantSafe {
				if !status.SafeToNuke || status.NeedsRecovery {
					t.Fatalf("seat with every commit on the pushed branch verdict=%s reason=%s blockers=%v, want safe to nuke",
						status.Verdict, status.Reason, status.Blockers)
				}
				return
			}
			if !status.NeedsRecovery || status.SafeToNuke || status.Reusable {
				t.Fatalf("seat holding a unique commit verdict=%s safe=%v reusable=%v, want NEEDS_RECOVERY",
					status.Verdict, status.SafeToNuke, status.Reusable)
			}
			if blockers := strings.Join(status.Blockers, "\n"); !strings.Contains(blockers, tt.want) {
				t.Fatalf("blockers = %v, want one containing %q", status.Blockers, tt.want)
			}
		})
	}
}

// A gone sandbox seat's host facts reach the recovery verdict instead of
// reading as a blind clean, and a state the probe could name no dirty files
// for still blocks (gt-zgoo3).
func TestSandboxSeatHostGitStateCarriesHostFacts(t *testing.T) {
	t.Parallel()
	const pushed = "polecat/ember/gt-a+x"

	gone := polecat.SandboxSeatGitState("", false, nil, "gt-ember")
	// A missing worktree is judged from the shared repository, so a rig that
	// cannot be located is unknown rather than a blind clean: the local branch
	// ref may still hold commits nothing pushed.
	if st := polecat.SandboxSeatHostGitState(gone, filepath.Join(t.TempDir(), "gone"), "", pushed); st.Source != polecat.GitStateSourceUnknown || !strings.Contains(st.FailedReason, "no rig root") {
		t.Errorf("a gone sandbox with no shared repository = %+v, want unknown naming the rig root", st)
	}
	running := polecat.SandboxSeatGitState("", true, nil, "gt-ember")
	if st := polecat.SandboxSeatHostGitState(running, t.TempDir(), "", pushed); st.Source != polecat.GitStateSourceUnknown || !strings.Contains(st.FailedReason, "running sandbox") {
		t.Errorf("a running sandbox = %+v, want the running-sandbox unknown", st)
	}

	host := polecat.LiveGitState{Source: polecat.GitStateSourceLive, UnpushedCommits: 2, StashCount: 1}
	st, err := sandboxSeatGitState(host)
	if err != nil || st.Clean || st.UnpushedCommits != 2 || st.StashCount != 1 {
		t.Fatalf("host facts = %+v, %v; want a not-clean state carrying the unique commits and stash", st, err)
	}
	facts := polecat.WorkstateFacts{State: polecat.StateIdle, CleanupStatus: polecat.CleanupClean, HookBeadSafe: true}
	applyGitStateToWorkstateFacts(&facts, "", st, nil)
	if d := polecat.DecideWorkstate(polecat.NewWorkstateInput(facts)); d.SafeToNuke || d.Reusable {
		t.Errorf("a host-only commit decided %+v, want a blocker", d)
	}

	// Dirt the probe could name no files for still blocks: LiveGitState carries
	// no paths, and a not-clean state must never read as clean.
	dirty, err := sandboxSeatGitState(polecat.LiveGitState{Source: polecat.GitStateSourceLive, Dirty: true})
	if err != nil || dirty.Clean {
		t.Fatalf("dirty host = %+v, %v; want a not-clean state", dirty, err)
	}
	facts = polecat.WorkstateFacts{State: polecat.StateIdle, CleanupStatus: polecat.CleanupClean, HookBeadSafe: true}
	applyGitStateToWorkstateFacts(&facts, "", dirty, nil)
	if !facts.GitDirty {
		t.Error("a dirty host worktree with no named files did not set GitDirty")
	}
}
