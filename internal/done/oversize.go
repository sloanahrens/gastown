package done

import (
	"fmt"
	"io"
	"slices"

	"github.com/steveyegge/gastown/internal/beads"
)

const overSizeLabel = "over-300-lines"
const overSizeMarkLines = 300

// MarkOverSize comments an oversize count from author over the 300 added-line mark (naming the mark and that lock files are not counted),
// adds over-300-lines, skips an already labeled bead, and warns on errOut once for a failed count, comment or label write (a failed comment adds no label).
func MarkOverSize(bd beads.Client, beadID, author string, labels []string, count func() (int, error), errOut io.Writer) {
	if slices.Contains(labels, overSizeLabel) {
		return
	}
	added, err := count()
	if err != nil {
		fmt.Fprintf(errOut, "warning: oversize mark on %s: count failed: %v\n", beadID, err)
		return
	}
	if added <= overSizeMarkLines {
		return
	}
	comment := fmt.Sprintf("oversize submission: %d added lines over the %d mark; lock files are not counted.", added, overSizeMarkLines)
	if err := bd.AddCommentAs(beadID, author, comment); err != nil {
		fmt.Fprintf(errOut, "warning: oversize mark on %s: comment failed: %v\n", beadID, err)
		return
	}
	if err := bd.Update(beadID, beads.UpdateOptions{AddLabels: []string{overSizeLabel}}); err != nil {
		fmt.Fprintf(errOut, "warning: oversize mark on %s: label failed: %v\n", beadID, err)
	}
}
