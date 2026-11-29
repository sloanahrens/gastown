package session

import (
	"context"
	"strconv"

	"github.com/steveyegge/gastown/internal/git"
)

// onOriginByPatch answers whether every commit the clone's local head holds
// beyond origin's default branch is already on remote's branch by patch
// identity. A clone that rebased onto a newer main holds its own commits under
// shas origin never saw, so a plain cherry against remote can report the main
// commits as missing; fetching origin's default-branch head and excluding it
// from the comparison leaves the clone's own commits alone.
//
// It answers true only when the range holds no merge, cherry printed something,
// and every cherry line is a "-" (the patch is on origin). A command that fails
// or a count git cannot parse answers false: an unreadable comparison never
// passes for a match.
func (b *openshellBackend) onOriginByPatch(ctx context.Context, rec SandboxRecord, dir, local, remote string) bool {
	if _, err := b.cloneText(ctx, rec, dir, "fetch", "origin", "HEAD"); err != nil {
		return false
	}
	base, err := b.cloneText(ctx, rec, dir, "rev-parse", "--verify", "FETCH_HEAD")
	if err != nil {
		return false
	}
	merges, err := b.cloneText(ctx, rec, dir, "rev-list", "--count", "--merges", remote+".."+local, "^"+base)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(merges)
	if err != nil || n != 0 {
		return false
	}
	out, err := b.cloneText(ctx, rec, dir, "cherry", remote, local, base)
	if err != nil {
		return false
	}
	return out != "" && git.CountCherryUnmergedCommits(out) == 0
}
