package land

import (
	"errors"
	"fmt"
	"slices"

	"github.com/steveyegge/gastown/internal/git"
)

// gateRecipeFile is the repo-relative list of globs whose files decide what the
// gate runs. It is read from the landing's base commit, never the branch being
// landed, so a submission cannot unlist its own paths.
const gateRecipeFile = ".gate-recipe"

// gateRecipeBaseGlobs are the gate recipe paths held on every landing, whatever
// the base .gate-recipe lists.
var gateRecipeBaseGlobs = []string{"Makefile", "scripts/ci/**", gateRecipeFile}

// gateRecipeRejection refuses a landing whose merge changes the gate's own
// recipe, the files that decide what a candidate gate runs, until the overseer
// has reviewed that head; that review releases the hold and om still reviews
// the head. A diff or a base list that cannot be read is refused too (fail
// closed), with the git error logged and not written into the refusal, since
// git's stderr is captured command output.
func (l *Lander) gateRecipeRejection(g Repo, base, merged, head, beadID string) *Rejection {
	paths, err := g.DiffNameOnly(base, merged)
	if err != nil {
		l.logf("%s: reading the paths this landing changes for the %s check: %v", beadID, gateRecipeFile, err)
		return gateRecipeRefusal("the paths this landing changes could not be read, so it cannot be shown to leave the gate recipe alone", head)
	}
	text, err := g.ShowFileAtRev(base, gateRecipeFile)
	if err != nil && !errors.Is(err, git.ErrNotAtRef) {
		l.logf("%s: reading %s at base: %v", beadID, gateRecipeFile, err)
		return gateRecipeRefusal("the "+gateRecipeFile+" at base could not be read, so the gate recipe cannot be shown unedited", head)
	}
	globs := slices.Clone(gateRecipeBaseGlobs)
	if err == nil {
		globs = append(globs, ParseRiskPathGlobs(text)...)
	}
	if held := MatchRiskPaths(globs, paths); len(held) > 0 {
		return gateRecipeRefusal("this landing changes the gate recipe "+quotePaths(held), head)
	}
	return nil
}

// gateRecipeRefusal is the policy refusal for a gate recipe change waiting on
// the overseer. Rework is false: the author's branch is not what is wrong, so
// the bead waits for the overseer's review, whose takeover releases the hold.
func gateRecipeRefusal(what, head string) *Rejection {
	return &Rejection{Kind: RejectPolicy, Rework: false, Reason: fmt.Sprintf(
		"gate recipe hold: %s; the overseer must review head %s before om runs: the overseer pushes the head to crew/<agent>/<bead> and runs gt land takeover on that branch, which writes the note %q and adds the %s label; that takeover releases this hold and om then reviews the head",
		what, NoteField(head), OverseerReviewedMarker+" "+head, LabelOverseerReviewed)}
}
