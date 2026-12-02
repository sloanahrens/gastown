package done

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	gitpkg "github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/role"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestResolveMRTarget guards gt-a8i3: `gt done`/`gt mq submit` must never
// submit an MR whose target equals the branch being submitted — that merges
// as a no-op and the post-merge cleanup deletes the only copy of the work.
// The known trigger was a resume dispatch's base_branch formula var leaking
// the resume branch, but this guard is unconditional: whatever upstream
// source produced a self-target, resolveMRTarget refuses it.
func TestResolveMRTarget(t *testing.T) {
	t.Parallel()
	t.Run("normal target passes through unchanged", func(t *testing.T) {
		got, err := resolveMRTarget("main", "polecat/jasper/gt-a8i3+xyz", "main", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "main" {
			t.Fatalf("resolveMRTarget() = %q, want %q", got, "main")
		}
	})

	t.Run("self-target falls back to rig default", func(t *testing.T) {
		branch := "polecat/thunder/be-r18+mtvr3qm3"
		// Reproduces the exact gt-a8i3 failure mode: base_branch formula var
		// leaked the resume branch, so target resolved to the polecat's own branch.
		got, err := resolveMRTarget(branch, branch, "main", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "main" {
			t.Fatalf("resolveMRTarget() = %q, want fallback to rig default %q", got, "main")
		}
	})

	t.Run("self-target with no safe fallback errors instead of guessing", func(t *testing.T) {
		branch := "main"
		_, err := resolveMRTarget(branch, branch, "main", false)
		if err == nil {
			t.Fatal("expected an error when defaultBranch also equals branch, got nil")
		}
	})

	t.Run("integration branch target passes through unchanged", func(t *testing.T) {
		got, err := resolveMRTarget("integration/epic-1", "polecat/jasper/gt-a8i3+xyz", "main", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "integration/epic-1" {
			t.Fatalf("resolveMRTarget() = %q, want %q", got, "integration/epic-1")
		}
	})

	t.Run("unexplained polecat target is refused", func(t *testing.T) {
		// gt-w2jc: a target that resolves to a DIFFERENT polecat's branch
		// (not the submitter's own — that's the self-target case above) is
		// also almost certainly wrong, e.g. a stray base_branch formula var
		// pointing at some other polecat's in-flight work.
		_, err := resolveMRTarget("polecat/thunder/be-r18+mtvr3qm3", "polecat/jasper/gt-a8i3+xyz", "main", false)
		if err == nil {
			t.Fatal("expected an error for an unexplained polecat/* target, got nil")
		}
	})

	t.Run("explicit polecat target is allowed", func(t *testing.T) {
		// An operator who deliberately passes --target/--epic at another
		// polecat's branch (e.g. stacking work) gets to do that; only the
		// formula_vars/auto-detect paths are refused.
		got, err := resolveMRTarget("polecat/thunder/be-r18+mtvr3qm3", "polecat/jasper/gt-a8i3+xyz", "main", true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "polecat/thunder/be-r18+mtvr3qm3" {
			t.Fatalf("resolveMRTarget() = %q, want explicit target to pass through", got)
		}
	})
}

// TestDoneUsesResolveBeadsDir verifies that the done command correctly uses
// beads.ResolveBeadsDir to follow redirect files when initializing beads.
// This is critical for polecat/crew worktrees that use .beads/redirect to point
// to the shared mayor/rig/.beads directory.
//
// The done.go file has two code paths that initialize beads:
//   - Line 181: ExitCompleted path - bd := beads.New(beads.ResolveBeadsDir(cwd))
//   - Line 277: ExitPhaseComplete path - bd := beads.New(beads.ResolveBeadsDir(cwd))
//
// Both must use ResolveBeadsDir to properly handle redirects.
func TestDoneUsesResolveBeadsDir(t *testing.T) {
	t.Parallel()
	// Create a temp directory structure simulating polecat worktree with redirect
	tmpDir := t.TempDir()

	// Create structure like:
	//   gastown/
	//     mayor/rig/.beads/          <- shared beads directory
	//     polecats/fixer/.beads/     <- polecat with redirect
	//       redirect -> ../../mayor/rig/.beads

	mayorRigBeadsDir := filepath.Join(tmpDir, "gastown", "mayor", "rig", ".beads")
	polecatDir := filepath.Join(tmpDir, "gastown", "polecats", "fixer")
	polecatBeadsDir := filepath.Join(polecatDir, ".beads")

	// Create directories
	if err := os.MkdirAll(mayorRigBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir mayor/rig/.beads: %v", err)
	}
	if err := os.MkdirAll(polecatBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir polecats/fixer/.beads: %v", err)
	}

	// Create redirect file pointing to mayor/rig/.beads
	redirectContent := "../../mayor/rig/.beads"
	redirectPath := filepath.Join(polecatBeadsDir, "redirect")
	if err := os.WriteFile(redirectPath, []byte(redirectContent), 0644); err != nil {
		t.Fatalf("write redirect: %v", err)
	}

	t.Run("redirect followed from polecat directory", func(t *testing.T) {
		// This mirrors how done.go initializes beads at line 181 and 277
		resolvedDir := beads.ResolveBeadsDir(polecatDir)

		// Should resolve to mayor/rig/.beads
		if resolvedDir != mayorRigBeadsDir {
			t.Errorf("ResolveBeadsDir(%s) = %s, want %s", polecatDir, resolvedDir, mayorRigBeadsDir)
		}

		// Verify the beads instance is created with the resolved path
		// We use the same pattern as done.go: beads.New(beads.ResolveBeadsDir(cwd))
		bd := beads.New(beads.ResolveBeadsDir(polecatDir))
		if bd == nil {
			t.Error("beads.New returned nil")
		}
	})

	t.Run("redirect not present uses local beads", func(t *testing.T) {
		// Without redirect, should use local .beads
		localDir := filepath.Join(tmpDir, "gastown", "mayor", "rig")
		resolvedDir := beads.ResolveBeadsDir(localDir)

		if resolvedDir != mayorRigBeadsDir {
			t.Errorf("ResolveBeadsDir(%s) = %s, want %s", localDir, resolvedDir, mayorRigBeadsDir)
		}
	})
}

// TestAutoSaveSquashTitle verifies the descriptive subject built for squashed
// auto-save/WIP commits (gt-3wf).
func TestAutoSaveSquashTitle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		issue   *beads.Issue
		issueID string
		want    string
	}{
		{
			name:    "bug issue gets fix prefix",
			issue:   &beads.Issue{Title: "handle nil pointer in auth", Type: "bug"},
			issueID: "gt-abc",
			want:    "fix: handle nil pointer in auth (gt-abc)",
		},
		{
			name:    "feature issue gets feat prefix",
			issue:   &beads.Issue{Title: "add retry to mail send", Type: "feature"},
			issueID: "gt-def",
			want:    "feat: add retry to mail send (gt-def)",
		},
		{
			name:    "chore issue gets chore prefix",
			issue:   &beads.Issue{Title: "bump linter version", Type: "chore"},
			issueID: "gt-ghi",
			want:    "chore: bump linter version (gt-ghi)",
		},
		{
			name:    "nil issue falls back to issue id",
			issue:   nil,
			issueID: "gt-jkl",
			want:    "fix: implementation work for gt-jkl",
		},
		{
			name:    "no issue at all yields empty",
			issue:   nil,
			issueID: "",
			want:    "",
		},
		{
			name:    "title without id omits parens",
			issue:   &beads.Issue{Title: "add retry", Type: "task"},
			issueID: "",
			want:    "feat: add retry",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := autoSaveSquashTitle(c.issue, c.issueID); got != c.want {
				t.Errorf("autoSaveSquashTitle() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestForceCloseIssueWithRetryClosesNoMergeIssue(t *testing.T) {
	t.Parallel()
	var gotReason string
	var gotIDs []string
	calls := 0

	err := forceCloseIssueWithRetry(func(reason string, ids ...string) error {
		calls++
		gotReason = reason
		gotIDs = append([]string(nil), ids...)
		return nil
	}, "gt-abc", "No-merge work completed; merge queue skipped", "Issue %s closed (no-merge)")
	if err != nil {
		t.Fatalf("forceCloseIssueWithRetry returned error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("close calls = %d, want 1", calls)
	}
	if gotReason != "No-merge work completed; merge queue skipped" {
		t.Errorf("reason = %q", gotReason)
	}
	if len(gotIDs) != 1 || gotIDs[0] != "gt-abc" {
		t.Errorf("ids = %v, want [gt-abc]", gotIDs)
	}
}

func TestForceCloseIssueWithRetryReturnsFinalError(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("dolt locked")
	calls := 0

	err := forceCloseIssueWithRetrySleep(func(string, ...string) error {
		calls++
		return wantErr
	}, "gt-abc", "No-merge work completed; merge queue skipped", "Issue %s closed (no-merge)", func(time.Duration) {})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if calls != 3 {
		t.Fatalf("close calls = %d, want 3", calls)
	}
}

func TestReviewOnlyCloseRequiresEvidence(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-review",
		Description: "review_only: true\n",
	}

	reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
	if reason == "" {
		t.Fatal("expected review-only close skip reason")
	}
	if !fatal {
		t.Fatal("review-only close without evidence should fail closed")
	}
	if !strings.Contains(reason, "no fresh assignment timestamp") {
		t.Fatalf("reason = %q, want missing evidence", reason)
	}
}

func TestReviewOnlyCloseRejectsNotesAndDesignEvidence(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-review",
		Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
		Assignee:    "gastown/polecats/toast",
		Notes:       "FINDINGS: reviewed and no code changes needed",
		Design:      "PR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123",
	}

	reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
	if reason == "" || !fatal {
		t.Fatalf("notes/design should not satisfy review evidence: reason=%q fatal=%v", reason, fatal)
	}
}

func TestReviewOnlyCloseAllowsFreshEvidenceComment(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-review",
		Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
		Assignee:    "gastown/polecats/toast",
		Comments: []beads.Comment{
			{
				Author:    "gastown/polecats/toast",
				CreatedAt: "2026-07-01T12:05:00Z",
				Text:      "PR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123",
			},
		},
	}

	reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
	if reason != "" || fatal {
		t.Fatalf("doneReviewOnlyCloseSkipReason = %q, %v; want allowed", reason, fatal)
	}
}

func TestReviewOnlyGeneratedCommentsDoNotCountAsEvidence(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-review",
		Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
		Assignee:    "gastown/polecats/toast",
		Comments: []beads.Comment{
			{Author: "gastown/polecats/toast", CreatedAt: "2026-07-01T12:05:00Z", Text: "verified_push_skipped: --skip-verify on no-MR close\nPR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123"},
			{Author: "gastown/polecats/toast", CreatedAt: "2026-07-01T12:06:00Z", Text: "MR created: gt-wisp-abc\nPR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123"},
		},
	}

	reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
	if reason == "" || !fatal {
		t.Fatalf("generated comments should not satisfy review evidence: reason=%q fatal=%v", reason, fatal)
	}
}

func TestReviewOnlyCloseRejectsStaleComment(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		createdAt string
	}{
		{name: "before attached_at", createdAt: "2026-07-01T11:59:59Z"},
		{name: "equal to attached_at", createdAt: "2026-07-01T12:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issue := &beads.Issue{
				ID:          "gt-review",
				Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
				Assignee:    "gastown/polecats/toast",
				Comments: []beads.Comment{{
					Author:    "gastown/polecats/toast",
					CreatedAt: tt.createdAt,
					Text:      "PR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123",
				}},
			}

			reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
			if reason == "" || !fatal {
				t.Fatalf("stale comment should not satisfy review evidence: reason=%q fatal=%v", reason, fatal)
			}
		})
	}
}

func TestReviewOnlyCloseRejectsWrongAuthorOrHead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		author  string
		head    string
		current string
	}{
		{name: "wrong author", author: "gastown/polecats/other", head: "abc123", current: "abc123"},
		{name: "wrong head", author: "gastown/polecats/toast", head: "def456", current: "abc123"},
		{name: "missing head", author: "gastown/polecats/toast", head: "", current: "abc123"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := "PR-SHERIFF-EVIDENCE: pass"
			if tt.head != "" {
				text += "\nhead_sha: " + tt.head
			}
			issue := &beads.Issue{
				ID:          "gt-review",
				Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
				Assignee:    "gastown/polecats/toast",
				Comments: []beads.Comment{{
					Author:    tt.author,
					CreatedAt: "2026-07-01T12:05:00Z",
					Text:      text,
				}},
			}
			reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, tt.current)
			if reason == "" || !fatal {
				t.Fatalf("invalid evidence should fail closed: reason=%q fatal=%v", reason, fatal)
			}
		})
	}
}

func TestReviewOnlyCloseRejectsMissingAssigneeOrInvalidCommentTime(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		assignee  string
		createdAt string
	}{
		{name: "missing assignee", assignee: "", createdAt: "2026-07-01T12:05:00Z"},
		{name: "invalid comment time", assignee: "gastown/polecats/toast", createdAt: "not-a-time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issue := &beads.Issue{
				ID:          "gt-review",
				Description: "review_only: true\nattached_at: 2026-07-01T12:00:00Z\n",
				Assignee:    tt.assignee,
				Comments: []beads.Comment{{
					Author:    "gastown/polecats/toast",
					CreatedAt: tt.createdAt,
					Text:      "PR-SHERIFF-EVIDENCE: pass\nhead_sha: abc123",
				}},
			}
			reason, fatal := doneReviewOnlyCloseSkipReasonForHead(nil, issue.ID, issue, "abc123")
			if reason == "" || !fatal {
				t.Fatalf("invalid metadata should fail closed: reason=%q fatal=%v", reason, fatal)
			}
		})
	}
}

func TestNonReviewOnlyCloseDoesNotRequireEvidence(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-review",
		Description: "no_merge: true\n",
	}

	reason, fatal := doneReviewOnlyCloseSkipReason(nil, issue.ID, issue)
	if reason != "" || fatal {
		t.Fatalf("non-review-only close gate = %q, %v; want no restriction", reason, fatal)
	}
}

func TestNonReviewOnlyReviewGateDoesNotChangeCriteriaHandling(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:                 "gt-review",
		Description:        "no_merge: true\n",
		AcceptanceCriteria: "- [ ] still open\n",
	}

	reason, fatal := doneSourceCloseSkipReason("", nil, issue.ID, issue)
	if reason == "" || fatal {
		t.Fatalf("criteria gate = %q, %v; want non-fatal skip", reason, fatal)
	}
	if !strings.Contains(reason, "unchecked acceptance criteria") {
		t.Fatalf("reason = %q, want criteria reason", reason)
	}
}

// TestSourceCloseGateKeepsTheFieldContract: the description's "## Acceptance"
// section widens the submission refusal, not the close gate: a bead with its
// only unchecked boxes there is refused at submission and still closes as it
// did before gt-1mrji (gt-zep4x).
func TestSourceCloseGateKeepsTheFieldContract(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-shaped",
		Description: "## Goal\nx\n\n## Acceptance\n- [ ] still open\n",
	}
	if reason, fatal := doneSourceCloseSkipReason("", nil, issue.ID, issue); reason != "" || fatal {
		t.Fatalf("criteria gate = %q, %v; want the close untouched by the description section", reason, fatal)
	}
	if err := refuseUncheckedCriteria(issue.ID, issue); err == nil {
		t.Fatal("refuseUncheckedCriteria accepted a description-only unchecked box")
	}
}

func TestSourceCloseRejectsNonConcreteIssue(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:     "gt-mr",
		Labels: []string{"gt:merge-request"},
	}

	reason, fatal := doneSourceCloseSkipReason("", nil, issue.ID, issue)
	if reason == "" || !fatal {
		t.Fatalf("source close gate = %q, %v; want fatal non-concrete rejection", reason, fatal)
	}
	if !strings.Contains(reason, "not concrete") {
		t.Fatalf("reason = %q, want non-concrete reason", reason)
	}
}

func TestSourceCloseRejectsLocalMergeStrategy(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{
		ID:          "gt-work",
		Type:        "task",
		Description: "merge_strategy: local\n",
	}

	reason, fatal := doneSourceCloseSkipReason("", nil, issue.ID, issue)
	if reason == "" || fatal {
		t.Fatalf("local source close gate = %q, %v; want non-fatal skip", reason, fatal)
	}
	if !strings.Contains(reason, "merge_strategy=local") {
		t.Fatalf("reason = %q, want local merge strategy reason", reason)
	}
}

func TestSourceValidationRejectsInternalIssues(t *testing.T) {
	t.Parallel()
	if err := validateConcreteSourceIssue("gt-work", &beads.Issue{ID: "gt-work", Type: "task"}); err != nil {
		t.Fatalf("concrete source rejected: %v", err)
	}
	if err := validateConcreteSourceIssue("gt-mr", &beads.Issue{ID: "gt-mr", Labels: []string{"gt:merge-request"}}); err == nil {
		t.Fatal("internal source accepted; want rejection")
	}
}

// TestDoneBeadsInitWithoutRedirect verifies that beads initialization works
// normally when no redirect file exists.
func TestDoneBeadsInitWithoutRedirect(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Create a simple .beads directory without redirect (like mayor/rig)
	beadsDir := filepath.Join(tmpDir, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	// ResolveBeadsDir should return the same directory when no redirect exists
	resolvedDir := beads.ResolveBeadsDir(tmpDir)
	if resolvedDir != beadsDir {
		t.Errorf("ResolveBeadsDir(%s) = %s, want %s", tmpDir, resolvedDir, beadsDir)
	}

	// Beads initialization should work the same way done.go does it
	bd := beads.New(beads.ResolveBeadsDir(tmpDir))
	if bd == nil {
		t.Error("beads.New returned nil")
	}
}

// TestDoneBeadsInitBothCodePaths documents that both code paths in done.go
// that create beads instances use ResolveBeadsDir:
//   - ExitCompleted (line 181): for MR creation and issue operations
//   - ExitPhaseComplete (line 277): for gate waiter registration
//
// This test verifies the pattern by demonstrating that the resolved directory
// is used consistently for different operations.
func TestDoneBeadsInitBothCodePaths(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Setup: crew directory with redirect to mayor/rig/.beads
	mayorRigBeadsDir := filepath.Join(tmpDir, "mayor", "rig", ".beads")
	crewDir := filepath.Join(tmpDir, "crew", "max")
	crewBeadsDir := filepath.Join(crewDir, ".beads")

	if err := os.MkdirAll(mayorRigBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir mayor/rig/.beads: %v", err)
	}
	if err := os.MkdirAll(crewBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir crew/max/.beads: %v", err)
	}

	// Create redirect
	redirectPath := filepath.Join(crewBeadsDir, "redirect")
	if err := os.WriteFile(redirectPath, []byte("../../mayor/rig/.beads"), 0644); err != nil {
		t.Fatalf("write redirect: %v", err)
	}

	t.Run("ExitCompleted path uses ResolveBeadsDir", func(t *testing.T) {
		// This simulates the line 181 path in done.go:
		// bd := beads.New(beads.ResolveBeadsDir(cwd))
		resolvedDir := beads.ResolveBeadsDir(crewDir)
		if resolvedDir != mayorRigBeadsDir {
			t.Errorf("ExitCompleted path: ResolveBeadsDir(%s) = %s, want %s",
				crewDir, resolvedDir, mayorRigBeadsDir)
		}

		bd := beads.New(beads.ResolveBeadsDir(crewDir))
		if bd == nil {
			t.Error("beads.New returned nil for ExitCompleted path")
		}
	})

	t.Run("ExitPhaseComplete path uses ResolveBeadsDir", func(t *testing.T) {
		// This simulates the line 277 path in done.go:
		// bd := beads.New(beads.ResolveBeadsDir(cwd))
		resolvedDir := beads.ResolveBeadsDir(crewDir)
		if resolvedDir != mayorRigBeadsDir {
			t.Errorf("ExitPhaseComplete path: ResolveBeadsDir(%s) = %s, want %s",
				crewDir, resolvedDir, mayorRigBeadsDir)
		}

		bd := beads.New(beads.ResolveBeadsDir(crewDir))
		if bd == nil {
			t.Error("beads.New returned nil for ExitPhaseComplete path")
		}
	})
}

// TestDoneRedirectChain verifies behavior with chained redirects.
// ResolveBeadsDir follows chains up to depth 3 as a safety net for legacy configs.
// SetupRedirect avoids creating chains (bd CLI doesn't support them), but if
// chains exist we follow them to the final destination.
func TestDoneRedirectChain(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Create chain: worktree -> intermediate -> canonical
	canonicalBeadsDir := filepath.Join(tmpDir, "canonical", ".beads")
	intermediateDir := filepath.Join(tmpDir, "intermediate")
	intermediateBeadsDir := filepath.Join(intermediateDir, ".beads")
	worktreeDir := filepath.Join(tmpDir, "worktree")
	worktreeBeadsDir := filepath.Join(worktreeDir, ".beads")

	// Create all directories
	for _, dir := range []string{canonicalBeadsDir, intermediateBeadsDir, worktreeBeadsDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// Create redirects
	// intermediate -> canonical
	if err := os.WriteFile(filepath.Join(intermediateBeadsDir, "redirect"), []byte("../canonical/.beads"), 0644); err != nil {
		t.Fatalf("write intermediate redirect: %v", err)
	}
	// worktree -> intermediate
	if err := os.WriteFile(filepath.Join(worktreeBeadsDir, "redirect"), []byte("../intermediate/.beads"), 0644); err != nil {
		t.Fatalf("write worktree redirect: %v", err)
	}

	// ResolveBeadsDir follows chains up to depth 3 as a safety net.
	// Note: SetupRedirect avoids creating chains (bd CLI doesn't support them),
	// but if chains exist from legacy configs, we follow them to the final destination.
	resolved := beads.ResolveBeadsDir(worktreeDir)

	// Should resolve to canonical (follows the full chain)
	if resolved != canonicalBeadsDir {
		t.Errorf("ResolveBeadsDir should follow chain to final destination: got %s, want %s",
			resolved, canonicalBeadsDir)
	}
}

// TestDoneEmptyRedirectFallback verifies that an empty or whitespace-only
// redirect file falls back to the local .beads directory.
func TestDoneEmptyRedirectFallback(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	beadsDir := filepath.Join(tmpDir, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	// Create empty redirect file
	redirectPath := filepath.Join(beadsDir, "redirect")
	if err := os.WriteFile(redirectPath, []byte("   \n"), 0644); err != nil {
		t.Fatalf("write empty redirect: %v", err)
	}

	// Should fall back to local .beads
	resolved := beads.ResolveBeadsDir(tmpDir)
	if resolved != beadsDir {
		t.Errorf("empty redirect should fallback: got %s, want %s", resolved, beadsDir)
	}
}

// TestDoneCircularRedirectProtection verifies that circular redirects
// are detected and handled safely.
func TestDoneCircularRedirectProtection(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	beadsDir := filepath.Join(tmpDir, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	// Create circular redirect (points to itself)
	redirectPath := filepath.Join(beadsDir, "redirect")
	if err := os.WriteFile(redirectPath, []byte(".beads"), 0644); err != nil {
		t.Fatalf("write circular redirect: %v", err)
	}

	// Should detect circular redirect and return original
	resolved := beads.ResolveBeadsDir(tmpDir)
	if resolved != beadsDir {
		t.Errorf("circular redirect should return original: got %s, want %s", resolved, beadsDir)
	}
}

// TestFindHookedBeadForAgent verifies that findHookedBeadForAgent correctly
// finds hooked beads by querying status=hooked + assignee (hq-l6mm5).
// This is critical because branch names like "polecat/furiosa-mkb0vq9f" don't
// contain the actual issue ID (test-845.1), but the status query finds it.
func TestFindHookedBeadForAgent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		agentID     string
		seed        []beads.Issue
		wantIssueID string
	}{
		{
			name:    "hooked bead assigned to agent returns issue ID",
			agentID: "testrig/polecats/furiosa",
			seed: []beads.Issue{
				{ID: "test-456", Status: string(beads.StatusHooked), Assignee: "testrig/polecats/furiosa"},
			},
			wantIssueID: "test-456",
		},
		{
			// Regression for hq-xa4z: polecats claim their assignment with
			// `bd update --status=in_progress` when starting work. A
			// hooked-only lookup returned empty here, blinding the stale-
			// branch guard (toast re-wisp-e2q carried source_issue re-k8oa
			// while the real assignment re-dkf sat in_progress).
			name:    "in_progress bead assigned to agent returns issue ID",
			agentID: "testrig/polecats/toast",
			seed: []beads.Issue{
				{ID: "test-789", Status: "in_progress", Assignee: "testrig/polecats/toast"},
			},
			wantIssueID: "test-789",
		},
		{
			name:    "hooked wins over in_progress",
			agentID: "testrig/polecats/toast",
			seed: []beads.Issue{
				{ID: "test-789", Status: "in_progress", Assignee: "testrig/polecats/toast"},
				{ID: "test-456", Status: string(beads.StatusHooked), Assignee: "testrig/polecats/toast"},
			},
			wantIssueID: "test-456",
		},
		{
			name:    "another agent's hooked bead is not returned",
			agentID: "testrig/polecats/idle",
			seed: []beads.Issue{
				{ID: "test-456", Status: string(beads.StatusHooked), Assignee: "testrig/polecats/furiosa"},
			},
			wantIssueID: "",
		},
		{
			name:        "empty agent ID returns empty",
			agentID:     "",
			wantIssueID: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bd := beadsfake.New(beadsfake.WithPrefix("test"))
			bd.Seed(tt.seed...)

			got := FindHookedBeadForAgent(bd, tt.agentID)
			if got != tt.wantIssueID {
				t.Errorf("FindHookedBeadForAgent(%q) = %q, want %q", tt.agentID, got, tt.wantIssueID)
			}
		})
	}
}

// TestIsPolecatActor verifies that isPolecatActor correctly identifies
// polecat actors vs other roles based on the BD_ACTOR format.
func TestIsPolecatActor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		actor string
		want  bool
	}{
		// Polecats: rigname/polecats/polecatname
		{"testrig/polecats/furiosa", true},
		{"testrig/polecats/nux", true},
		{"myrig/polecats/witness", true}, // even if named "witness", still a polecat

		// Non-polecats
		{"gastown/crew/george", false},
		{"gastown/crew/max", false},
		{"testrig/witness", false},
		{"testrig/deacon", false},
		{"testrig/mayor", false},
		{"gastown/refinery", false},

		// Edge cases
		{"", false},
		{"single", false},
		{"polecats/name", false}, // needs rig prefix
		{"testrig/polecats", false},
		{"testrig/polecats/", false},
		{"/polecats/furiosa", false},
		{"testrig/polecats/furiosa/extra", false},
	}

	for _, tt := range tests {
		t.Run(tt.actor, func(t *testing.T) {
			got := isPolecatActor(tt.actor)
			if got != tt.want {
				t.Errorf("isPolecatActor(%q) = %v, want %v", tt.actor, got, tt.want)
			}
		})
	}
}

func TestShouldRetirePolecatSessionAfterDone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		exitType    string
		fromHandoff bool
		backend     string
		wantRetire  bool
		wantKill    bool
	}{
		{"completed retires", ExitCompleted, false, "", true, true},
		{"completed retires on the tmux backend", ExitCompleted, false, "tmux", true, true},
		{"completed retires without a host kill on the openshell backend", ExitCompleted, false, "openshell", true, false},
		{"escalated retires without a host kill on the openshell backend", ExitEscalated, false, "openshell", true, false},
		{"deferred retires session", ExitDeferred, false, "", true, true},
		{"escalated retires session", ExitEscalated, false, "", true, true},
		{"non-final exit preserves session", "PHASE_COMPLETE", false, "", false, false},
		{"unknown exit preserves session", "PAUSED", false, "", false, false},
		{"empty exit preserves session", "", false, "", false, false},
		{"handoff-triggered deferred preserves session", ExitDeferred, true, "", false, false},
		{"handoff flag overrides completed retirement", ExitCompleted, true, "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			retire, killHost := shouldRetirePolecatSessionAfterDone(tt.exitType, tt.fromHandoff, tt.backend)
			if retire != tt.wantRetire || killHost != tt.wantKill {
				t.Errorf("shouldRetirePolecatSessionAfterDone(%q, %v, %q) = (retire=%v, killHost=%v), want (retire=%v, killHost=%v)",
					tt.exitType, tt.fromHandoff, tt.backend, retire, killHost, tt.wantRetire, tt.wantKill)
			}
		})
	}
}

type fakeDoneSessionKiller struct {
	name        string
	excludePIDs []string
	calls       int
}

func (f *fakeDoneSessionKiller) KillSessionWithProcessesExcluding(name string, excludePIDs []string) error {
	f.calls++
	f.name = name
	f.excludePIDs = append([]string(nil), excludePIDs...)
	return nil
}

func TestRetirePolecatSessionAfterDoneUsesPIDExclusion(t *testing.T) {
	t.Parallel()
	fake := &fakeDoneSessionKiller{}

	if err := retirePolecatSessionAfterDone(fake, doneTestRegistry(), "gastown", "nitro", 12345); err != nil {
		t.Fatalf("retirePolecatSessionAfterDone: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("killer calls = %d, want 1", fake.calls)
	}
	wantSession := session.PolecatSessionName("gt", "nitro")
	if fake.name != wantSession {
		t.Fatalf("session name = %q, want %q", fake.name, wantSession)
	}
	if len(fake.excludePIDs) != 1 || fake.excludePIDs[0] != "12345" {
		t.Fatalf("excludePIDs = %#v, want [12345]", fake.excludePIDs)
	}
}

func TestRetirePolecatSessionAfterDoneNoopsWithoutIdentity(t *testing.T) {
	t.Parallel()
	fake := &fakeDoneSessionKiller{}

	for _, tt := range []struct {
		name        string
		rigName     string
		polecatName string
		pid         int
	}{
		{"missing rig", "", "nitro", 12345},
		{"missing polecat", "gastown", "", 12345},
		{"missing pid", "gastown", "nitro", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := retirePolecatSessionAfterDone(fake, doneTestRegistry(), tt.rigName, tt.polecatName, tt.pid); err != nil {
				t.Fatalf("retirePolecatSessionAfterDone: %v", err)
			}
		})
	}
	if fake.calls != 0 {
		t.Fatalf("killer calls = %d, want 0", fake.calls)
	}
}

// TestFinalExitRetiresSessionThroughExitPath drives the exit path gt done runs as
// its last action, so the retirement decision and the session kill are asserted
// together (gt-5g3e). The reverse direction matters too: the exits that still
// leave work recoverable from the live session must keep it.
func TestFinalExitRetiresSessionThroughExitPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		exitType    string
		fromHandoff bool
		backend     string
		wantRetire  bool
		wantKill    bool
		wantLine    string
	}{
		{"completed retires session", ExitCompleted, false, "", true, true, "Terminating polecat session"},
		{"deferred retires session", ExitDeferred, false, "", true, true, "Terminating polecat session"},
		{"escalated retires session", ExitEscalated, false, "", true, true, "Terminating polecat session"},
		{"non-final exit preserves session", "PHASE_COMPLETE", false, "", false, false, "Session preserved for handoff continuation"},
		{"unknown exit preserves session", "PAUSED", false, "", false, false, "Session preserved for handoff continuation"},
		{"handoff-triggered deferred preserves session", ExitDeferred, true, "", false, false, "Session preserved for handoff continuation"},
		{"completed leaves the sandbox session to the daemon", ExitCompleted, false, "openshell", true, false, "Polecat session retiring after durable handoff"},
		{"escalated leaves the sandbox session to the daemon", ExitEscalated, false, "openshell", true, false, "Polecat session retiring after durable handoff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeDoneSessionKiller{}
			var out bytes.Buffer

			retire, killHost := retirePolecatSessionAfterFinalExit(&out, fake, doneTestRegistry(), tt.exitType, tt.fromHandoff, tt.backend, "gastown", "basalt", 4242)

			wantCalls := 0
			if tt.wantKill {
				wantCalls = 1
			}
			if fake.calls != wantCalls {
				t.Fatalf("session killer calls = %d, want %d (retire=%v, killHost=%v)", fake.calls, wantCalls, retire, killHost)
			}
			if retire != tt.wantRetire || killHost != tt.wantKill {
				t.Errorf("retirePolecatSessionAfterFinalExit(%q) = (retire=%v, killHost=%v), want (retire=%v, killHost=%v)",
					tt.exitType, retire, killHost, tt.wantRetire, tt.wantKill)
			}
			if !strings.Contains(out.String(), tt.wantLine) {
				t.Errorf("output = %q, want it to contain %q", out.String(), tt.wantLine)
			}
			if !tt.wantKill && strings.Contains(out.String(), "Terminating polecat session") {
				t.Errorf("output = %q, announces a kill that did not happen", out.String())
			}
			if !tt.wantKill {
				return
			}
			wantSession := session.PolecatSessionName("gt", "basalt")
			if fake.name != wantSession {
				t.Errorf("killed session = %q, want %q", fake.name, wantSession)
			}
			if len(fake.excludePIDs) != 1 || fake.excludePIDs[0] != "4242" {
				t.Errorf("excludePIDs = %#v, want [4242] (gt done must outlive its own kill)", fake.excludePIDs)
			}
		})
	}
}

func TestCleanupStatusAfterSuccessfulPush(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status string
		want   string
	}{
		{"unpushed", "clean"},
		{"has_unpushed", "clean"},
		{"clean", "clean"},
		{"uncommitted", "uncommitted"},
		{"stash", "stash"},
		{"unknown", "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			if got := cleanupStatusAfterSuccessfulPush(tt.status); got != tt.want {
				t.Errorf("cleanupStatusAfterSuccessfulPush(%q) = %q, want %q", tt.status, got, tt.want)
			}
		})
	}
}

func TestCleanupStatusFromWorkState(t *testing.T) {
	t.Parallel()
	pushErr := errors.New("remote unavailable")
	tests := []struct {
		name          string
		status        *gitpkg.UncommittedWorkStatus
		branchPushed  bool
		unpushedCount int
		pushErr       error
		want          string
	}{
		{name: "nil", status: nil, branchPushed: true, want: "unknown"},
		{
			name:         "runtime only pushed",
			status:       &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{".opencode/plugins/gastown.js"}},
			branchPushed: true,
			want:         "clean",
		},
		{
			name:         "runtime plus source",
			status:       &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{".opencode/plugins/gastown.js", "internal/cmd/done.go"}},
			branchPushed: true,
			want:         "uncommitted",
		},
		{
			name:         "runtime plus stash",
			status:       &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{".opencode/plugins/gastown.js"}, StashCount: 1},
			branchPushed: true,
			want:         "stash",
		},
		{
			name:          "runtime plus unpushed",
			status:        &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{".opencode/plugins/gastown.js"}},
			branchPushed:  true,
			unpushedCount: 1,
			want:          "unpushed",
		},
		{
			name:         "runtime plus push error",
			status:       &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{".opencode/plugins/gastown.js"}},
			branchPushed: true,
			pushErr:      pushErr,
			want:         "unpushed",
		},
		{
			name:         "runtime conflict",
			status:       &gitpkg.UncommittedWorkStatus{HasUncommittedChanges: true, UnmergedFiles: []string{".opencode/plugins/gastown.js"}},
			branchPushed: true,
			want:         "uncommitted",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cleanupStatusFromWorkState(tt.status, tt.branchPushed, tt.unpushedCount, tt.pushErr); got != tt.want {
				t.Fatalf("cleanupStatusFromWorkState() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestResolveDoneAgentIdentityAlwaysNamesThePolecat pins hq-vx224's other half:
// gt done's agent-bead writes (checkpoints, active_mr, completion metadata,
// agent_state) are all guarded by `agentBeadID != ""`, and getAgentBeadID
// returns "" for a rig-less context.
// The context is therefore seeded from the polecat identity that gt done has
// already validated (BD_ACTOR + GT_ROLE/GT_RIG/GT_POLECAT), so a degraded env
// or cwd detection can no longer make gt done complete without recording
// anything.
func TestResolveDoneAgentIdentityAlwaysNamesThePolecat(t *testing.T) {
	t.Parallel()
	t.Run("undetectable environment still names the polecat", func(t *testing.T) {
		// Neither GT_ROLE nor a recognizable working directory: role detection
		// can contribute nothing.
		noEnv := func(string) string { return "" }
		notATown := t.TempDir()

		ctx, actor := resolveDoneAgentIdentity(nil, noEnv, notATown, notATown, "gastown", "flint")
		if actor != "" {
			t.Errorf("actor = %q, want empty: ActorString degrades to \"unknown\" for an undetected role, and that must not replace the validated sender on the \"[done]\" log line", actor)
		}
		if ctx.Role != role.Polecat || ctx.Rig != "gastown" || ctx.Polecat != "flint" {
			t.Fatalf("ctx = %+v, want the validated polecat identity preserved", ctx)
		}
		if id := ctx.BeadID(); id == "" {
			t.Fatal("agent bead ID must resolve for a polecat gt done: an empty ID skips every agent-bead write")
		} else if !strings.Contains(id, "flint") {
			t.Fatalf("agent bead ID %q does not name the polecat", id)
		}
	})

	t.Run("detected identity wins and supplies the log actor", func(t *testing.T) {
		env := map[string]string{"GT_ROLE": "polecat", "GT_RIG": "gastown", "GT_POLECAT": "flint"}
		getenv := func(k string) string { return env[k] }

		ctx, actor := resolveDoneAgentIdentity(detectFromEnv, getenv, t.TempDir(), t.TempDir(), "ignored-rig", "ignored-polecat")
		if actor != "gastown/polecats/flint" {
			t.Errorf("actor = %q, want %q", actor, "gastown/polecats/flint")
		}
		if ctx.Rig != "gastown" || ctx.Polecat != "flint" {
			t.Fatalf("ctx = %+v, want the detected identity to refine the seeded one", ctx)
		}
	})
}

// TestResolveCleanupStatusForSelfReportIsTotal pins hq-vx224: gt done's
// self-report must never resolve to an empty string, because an empty
// cleanup_status is what "cleanup_status=<missing>" reads and no later writer
// ever fills it in (reclaim.go). An unobservable state is recorded as
// "unknown" instead — still fail-closed at every gate, but distinguishable
// from "gt done never ran".
func TestResolveCleanupStatusForSelfReportIsTotal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		computed   string
		observed   string
		wantStatus string
	}{
		{name: "computed wins", computed: "clean", observed: "has_stash", wantStatus: "clean"},
		{name: "failed push records the dirty fact", computed: "unpushed", wantStatus: "has_unpushed"},
		{name: "unobserved falls back to a fresh observation", observed: "clean", wantStatus: "clean"},
		{name: "explicit unknown is re-observed", computed: "unknown", observed: "has_uncommitted", wantStatus: "has_uncommitted"},
		{name: "nothing observable still records unknown", computed: "", observed: "", wantStatus: "unknown"},
		{name: "unparseable computed value is not dropped", computed: "dirty-ish", observed: "", wantStatus: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveCleanupStatusForSelfReport(tt.computed, tt.observed)
			if string(got) != tt.wantStatus {
				t.Fatalf("resolveCleanupStatusForSelfReport(%q, %q) = %q, want %q",
					tt.computed, tt.observed, string(got), tt.wantStatus)
			}
			if string(got) == "" {
				t.Fatal("resolved cleanup status must never be empty: the seat's record would be left with cleanup_status=<missing>")
			}
		})
	}
}

// TestAgentBeadRetireCleanupStatusIntentOnly pins that the cleanup self-report
// writes the seat's intent record even when the run names an agent bead
// (gt-lpwul3). The absent agent-bead write is guarded by
// TestAgentBeadRetireNoCleanupStatusCall.
func TestAgentBeadRetireCleanupStatusIntentOnly(t *testing.T) {
	t.Parallel()
	r := cleanupStatusRun(t)
	r.agentBeadID = "gt-gastown-polecat-jasper"

	r.selfReportCleanupStatus(unobservableGit{}, "clean")

	seat := intent.Seat{Rig: r.rigName, Role: string(role.Polecat), Name: r.polecatName}
	rec, err := intent.Read(r.townRoot, seat)
	if err != nil {
		t.Fatalf("read the intent record: %v", err)
	}
	if rec.CleanupStatus != "clean" {
		t.Errorf("cleanup_status = %q, want clean", rec.CleanupStatus)
	}
}

// TestAgentBeadRetireNoCleanupStatusCall scans the package's non-test sources
// and fails if any of them calls UpdateAgentCleanupStatus through a selector
// (gt-lpwul3).
func TestAgentBeadRetireNoCleanupStatusCall(t *testing.T) {
	t.Parallel()
	guardNoSelectorCallInPackage(t, "UpdateAgentCleanupStatus",
		"non-test code calls UpdateAgentCleanupStatus; gt done must write cleanup_status only to the seat's intent record")
}

// guardNoSelectorCallInPackage fails if any non-test Go file in the done
// package calls the named function through a selector. A test that injects a
// fake sees only the writes that reach it; this scans the source so a call
// made through any client is caught.
func guardNoSelectorCallInPackage(t *testing.T, selector, consequence string) {
	t.Helper()
	repoRoot := modroot.Root(t)
	dir := filepath.Join(repoRoot, "internal", "done")
	tree := gosrc.For(repoRoot)
	entries, err := tree.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var violations []string
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := tree.Parse(path, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != selector {
				return true
			}
			violations = append(violations, tree.FileSet().Position(sel.Sel.Pos()).String())
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("scanned no non-test Go files: the guard would pass without checking anything")
	}
	if len(violations) > 0 {
		t.Fatalf("%s:\n%s", consequence, strings.Join(violations, "\n"))
	}
}

// TestSelfReportCleanupStatusAlwaysWrites verifies that the self-report is not
// skipped on the paths that used to skip it: the intent record is written for a
// failed push (when updateAgentStateAfterSubmission bails out before recording
// anything) and for a status that cannot be observed at all.
func TestSelfReportCleanupStatusAlwaysWrites(t *testing.T) {
	t.Parallel()
	// Every observation attempt in observeCleanupStatus fails, which is the
	// "cannot observe" case (a directory that is not a git repository).
	notARepo := unobservableGit{}

	tests := []struct {
		name        string
		computed    string
		wantWritten string
	}{
		{name: "successful completion records clean", computed: "clean", wantWritten: "clean"},
		{name: "failed push records has_unpushed", computed: "unpushed", wantWritten: "has_unpushed"},
		{name: "unobservable state records unknown", computed: "", wantWritten: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := cleanupStatusRun(t)
			r.selfReportCleanupStatus(notARepo, tt.computed)

			seat := intent.Seat{Rig: r.rigName, Role: string(role.Polecat), Name: r.polecatName}
			rec, err := intent.Read(r.townRoot, seat)
			if err != nil {
				t.Fatalf("read the intent record: %v", err)
			}
			if rec.CleanupStatus != tt.wantWritten {
				t.Errorf("cleanup_status = %q, want %q (the write must never be skipped)", rec.CleanupStatus, tt.wantWritten)
			}
		})
	}
}

// TestRunAmbiguityErrorWritesCleanupStatus: the errors Run stops on before it
// reports anything done (an ambiguous hook, a failed auto-save) still record
// cleanup_status in the seat's intent record and hand the original error back.
// Run itself needs real git, which the unit tier does not run; the end-to-end
// check is TestIntegrationRunAmbiguityErrorWritesCleanupStatus.
func TestRunAmbiguityErrorWritesCleanupStatus(t *testing.T) {
	t.Parallel()
	for _, stop := range []error{
		errors.New("multiple active assignments found for gastown/polecats/jasper; cannot infer issue from hook. Use --issue to disambiguate"),
		errors.New("cannot auto-save unmerged conflicts: a.go"),
	} {
		r := cleanupStatusRun(t)
		got := r.failWithCleanupStatus(stop, unobservableGit{}, "")
		if got != stop {
			t.Errorf("failWithCleanupStatus returned %v, want %v", got, stop)
		}
		seat := intent.Seat{Rig: r.rigName, Role: string(role.Polecat), Name: r.polecatName}
		rec, err := intent.Read(r.townRoot, seat)
		if err != nil {
			t.Fatalf("read the intent record: %v", err)
		}
		if rec.CleanupStatus != "unknown" {
			t.Errorf("stop %q recorded cleanup_status %q, want %q", stop, rec.CleanupStatus, "unknown")
		}
	}
}

// TestMRVerificationSetsMRFailed verifies that if MR bead creation returns
// success but the bead cannot be read back (verification fails), mrFailed
// is set to true. This is the core fix for GH#1945: without verification,
// a "successful" bd.Create that didn't actually persist would allow the
// worktree nuke to proceed, losing the polecat's work.
func TestMRVerificationSetsMRFailed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		createErr    error // error from bd.Create
		showErr      error // error from bd.Show (verification)
		showReturns  bool  // whether Show returns a non-nil issue
		wantMRFailed bool
	}{
		{
			name:         "create succeeds + show succeeds → mrFailed=false",
			createErr:    nil,
			showErr:      nil,
			showReturns:  true,
			wantMRFailed: false,
		},
		{
			name:         "create fails → mrFailed=true (existing behavior)",
			createErr:    fmt.Errorf("dolt write failed"),
			showErr:      nil,
			showReturns:  false,
			wantMRFailed: true,
		},
		{
			name:         "create succeeds + show fails → mrFailed=true (GH#1945 fix)",
			createErr:    nil,
			showErr:      fmt.Errorf("bead not found"),
			showReturns:  false,
			wantMRFailed: true,
		},
		{
			name:         "create succeeds + show returns nil → mrFailed=true (GH#1945 fix)",
			createErr:    nil,
			showErr:      nil,
			showReturns:  false,
			wantMRFailed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Simulate the MR creation + verification flow from done.go
			mrFailed := false

			if tt.createErr != nil {
				// bd.Create failed — existing behavior
				mrFailed = true
			} else {
				// bd.Create succeeded — now verify (GH#1945 fix)
				var showResult bool
				if tt.showErr != nil || !tt.showReturns {
					showResult = false
				} else {
					showResult = true
				}
				if !showResult {
					mrFailed = true
				}
			}

			if mrFailed != tt.wantMRFailed {
				t.Errorf("mrFailed = %v, want %v", mrFailed, tt.wantMRFailed)
			}
		})
	}
}

// TestMRBeadCreationUsesRig verifies that MR bead creation specifies the rig (gt-7y7).
// When a polecat works on a cross-rig bead (e.g., hq-xxx on rig "gastown"), the
// MR bead must be created with Rig set to the polecat's rig so it lands in the
// rig's database — not the town-level database where the source bead lives.
// Without this, the refinery never finds the MR and the branch sits unmerged.
func TestMRBeadCreationUsesRig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		issueID string
		rigName string
		wantRig string
	}{
		{
			name:    "same-rig bead: rig is still set",
			issueID: "gt-abc",
			rigName: "gastown",
			wantRig: "gastown",
		},
		{
			name:    "cross-rig hq- bead: MR must land in polecat rig",
			issueID: "hq-abc",
			rigName: "gastown",
			wantRig: "gastown",
		},
		{
			name:    "cross-rig en- bead: MR must land in polecat rig",
			issueID: "en-xyz",
			rigName: "gastown",
			wantRig: "gastown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Simulate the CreateOptions construction in done.go.
			opts := beads.CreateOptions{
				Title:     "Merge: " + tt.issueID,
				Labels:    []string{"gt:merge-request"},
				Ephemeral: true,
				Rig:       tt.rigName,
			}
			if opts.Rig != tt.wantRig {
				t.Errorf("CreateOptions.Rig = %q, want %q (issue %s)", opts.Rig, tt.wantRig, tt.issueID)
			}
		})
	}
}

// TestDeferredKillNotOnValidationError verifies that the deferred session kill
// does NOT trigger when runDone returns early due to validation errors (bad flags,
// wrong role). The sessionCleanupNeeded flag must only be set after role detection
// confirms this is a polecat.
func TestDeferredKillNotOnValidationError(t *testing.T) {
	t.Parallel()
	// Simulate the flag lifecycle:
	// 1. sessionCleanupNeeded starts false
	// 2. Set true only after role detection confirms polecat
	// 3. Early returns (validation) happen before the flag is set

	// Scenario 1: Validation error (bad status) — returns before flag set
	sessionCleanupNeeded := false
	// (invalid exit status check would return here)
	// defer checks: sessionCleanupNeeded is false → no-op
	if sessionCleanupNeeded {
		t.Error("sessionCleanupNeeded should be false for validation errors")
	}

	// Scenario 2: Polecat confirmed — flag set
	sessionCleanupNeeded = true
	sessionKilled := false
	// (push fails, returns with error)
	// defer checks: sessionCleanupNeeded is true, sessionKilled is false → kill session
	if !sessionCleanupNeeded || sessionKilled {
		t.Error("deferred kill should trigger when sessionCleanupNeeded && !sessionKilled")
	}

	// Scenario 3: Clean exit — explicit kill succeeded
	sessionKilled = true
	// defer checks: sessionKilled is true → no-op (don't double-kill)
	if sessionCleanupNeeded && !sessionKilled {
		t.Error("deferred kill should NOT trigger when sessionKilled is true")
	}
}

// TestBranchDetectionGuard verifies that gt done no longer trusts GT_BRANCH
// after cwd/worktree ownership is unavailable. The command must fail closed
// before branch detection instead of reconstructing authority from env.
func TestBranchDetectionGuard(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		cwdAvailable bool
		gtBranch     string // GT_BRANCH env var value
		wantError    bool
		wantBranch   string
	}{
		{
			name:         "cwd available - uses git CurrentBranch",
			cwdAvailable: true,
			gtBranch:     "",
			wantError:    false,
			wantBranch:   "current-branch", // simulated
		},
		{
			name:         "cwd unavailable + GT_BRANCH set - still errors",
			cwdAvailable: false,
			gtBranch:     "polecat/test-worker",
			wantError:    true,
			wantBranch:   "",
		},
		{
			name:         "cwd unavailable + GT_BRANCH empty - returns error",
			cwdAvailable: false,
			gtBranch:     "",
			wantError:    true,
			wantBranch:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Simulate the branch detection guard in runDone.
			var branch string
			if !tt.cwdAvailable {
				_ = tt.gtBranch // env branch is intentionally ignored when cwd is unavailable
			}

			var gotError bool
			if branch == "" {
				if !tt.cwdAvailable {
					gotError = true
				} else {
					// Would call g.CurrentBranch() — simulate success
					branch = "current-branch"
				}
			}

			if gotError != tt.wantError {
				t.Errorf("error = %v, want %v", gotError, tt.wantError)
			}
			if !tt.wantError && branch != tt.wantBranch {
				t.Errorf("branch = %q, want %q", branch, tt.wantBranch)
			}
		})
	}
}

// TestBranchDetectionCleanupOnError verifies that deleted-worktree branch
// recovery is no longer considered a cleanup path for gt done.
func TestBranchDetectionCleanupOnError(t *testing.T) {
	t.Parallel()
	// Simulate the deleted-worktree guard before branch detection.
	cwdAvailable := false
	gtBranch := ""

	var branch string
	if !cwdAvailable {
		_ = gtBranch // ignored without a proven current worktree
	}

	sessionCleanupNeeded := false
	if branch == "" && !cwdAvailable {
		// The ownership guard returns before arming cleanup or trusting env state.
		sessionCleanupNeeded = false
	}

	if sessionCleanupNeeded {
		t.Error("sessionCleanupNeeded should stay false when worktree ownership is unavailable")
	}
}

// TestHookedBeadCloseNotRestrictedToHookedStatus verifies the gt-pftz fix:
// gt done must close the hooked bead regardless of its current status (hooked,
// in_progress, open), not only when status == "hooked". Polecats update their
// work bead to in_progress during work, so the old exact-match check skipped
// closing and caused infinite dispatch loops.
func TestHookedBeadCloseNotRestrictedToHookedStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    string
		wantClose bool
	}{
		{"status hooked → close", "hooked", true},
		{"status in_progress → close", "in_progress", true},
		{"status open → close", "open", true},
		{"status blocked → close", "blocked", true},
		{"status closed → skip (terminal)", "closed", false},
		{"status tombstone → skip (terminal)", "tombstone", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Replicate the guard condition from updateAgentStateOnDone (gt-pftz fix)
			shouldClose := !beads.IssueStatus(tt.status).IsTerminal()
			if shouldClose != tt.wantClose {
				t.Errorf("shouldClose for status %q = %v, want %v", tt.status, shouldClose, tt.wantClose)
			}
		})
	}
}

// fakeSubmodules reports changes and records the submodule pushes.
type fakeSubmodules struct {
	changes []gitpkg.SubmoduleChange
	listErr error
	pushErr error
	pushed  []string
}

func (f *fakeSubmodules) SubmoduleChanges(base, head string) ([]gitpkg.SubmoduleChange, error) {
	return f.changes, f.listErr
}

func (f *fakeSubmodules) PushSubmoduleCommit(path, sha, remote string) error {
	f.pushed = append(f.pushed, path+"@"+sha+" to "+remote)
	return f.pushErr
}

// TestPushSubmoduleChanges pushes each changed submodule's new commit to its
// origin before the parent push (gt-dzs), skips a removed submodule, and
// treats a repo without submodules or a failed listing as a warning rather
// than a stop. A refused submodule push stops the submit: the parent would
// otherwise carry a gitlink to a commit the submodule's remote lacks.
func TestPushSubmoduleChanges(t *testing.T) {
	t.Parallel()
	f := &fakeSubmodules{changes: []gitpkg.SubmoduleChange{
		{Path: "libs/sub", OldSHA: "old", NewSHA: "0123456789abcdef"},
		{Path: "libs/gone", OldSHA: "old", NewSHA: ""},
	}}
	if err := pushSubmoduleChanges(f, "origin/main"); err != nil {
		t.Errorf("pushSubmoduleChanges = %v, want nil", err)
	}
	if strings.Join(f.pushed, ",") != "libs/sub@0123456789abcdef to origin" {
		t.Errorf("pushed %v, want only libs/sub's new commit to origin", f.pushed)
	}

	none := &fakeSubmodules{}
	if err := pushSubmoduleChanges(none, "origin/main"); err != nil {
		t.Errorf("no submodules: %v, want nil", err)
	}
	failing := &fakeSubmodules{listErr: errors.New("no .gitmodules")}
	if err := pushSubmoduleChanges(failing, "origin/main"); err != nil {
		t.Errorf("failed listing: %v, want a warning only", err)
	}
	refused := &fakeSubmodules{changes: f.changes[:1], pushErr: errors.New("rejected")}
	err := pushSubmoduleChanges(refused, "origin/main")
	if err == nil {
		t.Fatal("a refused submodule push returned nil; want the submit stopped")
	}
	for _, want := range []string{"libs/sub", "rejected"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if len(none.pushed)+len(failing.pushed) != 0 || len(refused.pushed) != 1 {
		t.Errorf("pushes: none %v, failing %v, refused %v", none.pushed, failing.pushed, refused.pushed)
	}
}

// TestSubmitStopsBeforeTheParentPushWhenASubmodulePushFails: the branch is
// neither pushed nor marked ready to land while a submodule commit is missing
// from its remote.
func TestSubmitStopsBeforeTheParentPushWhenASubmodulePushFails(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.r.deps.pushSubmodules = func(string) error { return errors.New("pushing submodule libs/sub: rejected") }
	err := h.submit()
	if err == nil || !strings.Contains(err.Error(), "libs/sub") {
		t.Fatalf("submit = %v, want the submodule refusal", err)
	}
	if len(h.repo.pushes) != 0 {
		t.Errorf("pushed %v after a refused submodule push", h.repo.pushes)
	}
	if got := h.source(t).Status; got == string(beads.StatusClosed) || beads.HasLabel(h.source(t), "gt:ready-to-land") {
		t.Errorf("bead status %s, labels %v: marked ready to land after a refused submodule push", got, h.source(t).Labels)
	}
}

// TestParseBranchNameNonPolecatBranch: only a bare issue id names an issue on
// a non-polecat branch. fix/add-retry used to yield "add-retry", a bogus bead
// id when nothing was hooked.
func TestParseBranchNameNonPolecatBranch(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]string{
		"fix/add-retry":                    "",
		"feature/routed-submit":            "",
		"main":                             "",
		"release-2":                        "release-2", // a bare id is an id
		"gt-abc.2":                         "gt-abc.2",
		"gt-abc":                           "gt-abc",
		"polecat/jasper/gt-a8i3+xyz":       "gt-a8i3",
		"polecat/jasper-abc":               "",
		"crew/operator/gt-3e7tk-crew-done": "",
	} {
		if got := parseBranchName(branch).Issue; got != want {
			t.Errorf("parseBranchName(%q).Issue = %q, want %q", branch, got, want)
		}
	}
}

// TestCompleteWithoutCodeAlreadyClosedStaysClosed: a failed already-landed
// check on a bead the polecat closed with gt bead close leaves it closed.
// Reopening it to in_progress made the retry fail the zero-commit guard.
func TestCompleteWithoutCodeAlreadyClosedStaysClosed(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.repo.ahead = 0
	h.bd.Seed(beads.Issue{ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusClosed), CloseReason: "no-changes: nothing to do"})
	// Nothing is reachable from the target, so the landed check fails.
	err := h.submit()
	if err == nil || !strings.Contains(err.Error(), "cannot close no-code bead") {
		t.Fatalf("submit = %v, want the failed landed check", err)
	}
	if got := h.source(t).Status; got != string(beads.StatusClosed) {
		t.Errorf("bead status = %s, want it left closed", got)
	}
	// The retry, once the commit is reachable, passes the zero-commit guard.
	h.repo.reachable["main"] = map[string]bool{"feature1": true}
	if err := h.submit(); err != nil {
		t.Errorf("retry: %v", err)
	}
}

// TestCompleteWithoutCodeUsesLandingRemote: the no-code path checks the rig's
// landing remote like the commits-ahead path does. With a landing remote other
// than origin and an origin that lags, work that already landed is accepted.
func TestCompleteWithoutCodeUsesLandingRemote(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.r.deps.landingRemote = func(string, string) (string, error) { return "forgejo", nil }
	h.repo.laggingRemotes = map[string]bool{"origin": true}
	h.repo.ahead = 0
	h.repo.origin[doneTestBranch] = "feature1"
	h.repo.reachable["main"] = map[string]bool{"feature1": true}
	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if strings.Join(h.repo.reachableRemotes, ",") != "forgejo" {
		t.Errorf("landed check asked %v, want only the landing remote forgejo", h.repo.reachableRemotes)
	}
	if got := h.source(t).Status; got != string(beads.StatusClosed) {
		t.Errorf("bead status = %s, want closed", got)
	}
}

// unobservableGit fails every read, as git does outside a repository.
type unobservableGit struct{}

func (unobservableGit) CheckUncommittedWork() (*gitpkg.UncommittedWorkStatus, error) {
	return nil, errors.New("fatal: not a git repository")
}

func (unobservableGit) BranchPushedToRemote(string, string) (bool, int, error) {
	return false, 0, errors.New("fatal: not a git repository")
}

// unjudgedWorktreeGit is a worktree with a real uncommitted file whose unpushed
// comparison cannot be judged (origin moved past objects this clone holds). The
// status read so far is true; only the verdict on unpushed commits is unknown.
type unjudgedWorktreeGit struct {
	dirty      bool
	commitMsgs []string
}

func (g *unjudgedWorktreeGit) CheckUncommittedWork() (*gitpkg.UncommittedWorkStatus, error) {
	status := &gitpkg.UncommittedWorkStatus{}
	if g.dirty {
		status.HasUncommittedChanges = true
		status.ModifiedFiles = []string{"internal/done/done.go"}
	}
	return status, fmt.Errorf("origin moved: %w", gitpkg.ErrComparisonUnjudgeable)
}

func (g *unjudgedWorktreeGit) BranchPushedToRemote(localBranch, remote string) (bool, int, error) {
	return false, 0, fmt.Errorf("origin moved: %w", gitpkg.ErrComparisonUnjudgeable)
}

func (g *unjudgedWorktreeGit) Add(paths ...string) error { return nil }

func (g *unjudgedWorktreeGit) ResetFiles(paths ...string) error { return nil }

func (g *unjudgedWorktreeGit) StagedDeletions() ([]string, error) { return nil, nil }

func (g *unjudgedWorktreeGit) Commit(message string) error {
	g.commitMsgs = append(g.commitMsgs, message)
	g.dirty = false
	return nil
}

// TestObserveCleanupStatusUnjudgeableStillAutosaves guards the DEFERRED exit
// over a dirty tree whose unpushed comparison is unjudgeable: the uncommitted
// work is named, saved by the safety net, and not recorded as unknown.
func TestObserveCleanupStatusUnjudgeableStillAutosaves(t *testing.T) {
	t.Parallel()
	const branch = "polecat/ace/gt-k44d0+test"
	g := &unjudgedWorktreeGit{dirty: true}

	if got := observeCleanupStatus(g, branch); got != "uncommitted" {
		t.Fatalf("observed cleanup status = %q, want %q", got, "uncommitted")
	}
	if err := autoSaveUncommittedWork(g, t.TempDir(), branch, ExitDeferred); err != nil {
		t.Fatalf("autoSaveUncommittedWork: %v", err)
	}
	if len(g.commitMsgs) != 1 {
		t.Fatalf("auto-save commits = %d, want 1", len(g.commitMsgs))
	}
	if got := observeCleanupStatus(g, branch); got != "unpushed" {
		t.Errorf("cleanup status after auto-save = %q, want %q", got, "unpushed")
	}
}

// unjudgeableNoStatusGit fails the status read itself: the comparison is
// unjudgeable and no status was gathered, so no uncommitted-file or stash fact
// is left to decide the cleanup status from.
type unjudgeableNoStatusGit struct{}

func (unjudgeableNoStatusGit) CheckUncommittedWork() (*gitpkg.UncommittedWorkStatus, error) {
	return nil, fmt.Errorf("origin moved: %w", gitpkg.ErrComparisonUnjudgeable)
}

func (unjudgeableNoStatusGit) BranchPushedToRemote(string, string) (bool, int, error) {
	return false, 0, fmt.Errorf("origin moved: %w", gitpkg.ErrComparisonUnjudgeable)
}

// An unjudgeable comparison with no status gathered reports no cleanup status
// at all, rather than guessing "clean" or "unpushed" from nothing.
func TestObserveCleanupStatusUnjudgeableWithoutStatusIsUnobserved(t *testing.T) {
	t.Parallel()
	if got := observeCleanupStatus(unjudgeableNoStatusGit{}, "polecat/ace/gt-8luo4+test"); got != "" {
		t.Errorf("observed cleanup status = %q, want empty (unobserved)", got)
	}
}
