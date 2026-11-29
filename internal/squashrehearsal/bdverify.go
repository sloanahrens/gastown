package squashrehearsal

import (
	"context"
	"encoding/json"
	"fmt"
)

// Verify reads w's issue comments back through bd and passes only when one
// holds exactly w's marker, so a write the rename lost is found.
func (b BD) Verify(ctx context.Context, w BDWrite) error {
	out, err := b.call(ctx, "comments", w.ID)
	if err != nil {
		return fmt.Errorf("verify round %d: the comments call failed; bd's output is withheld", w.Round)
	}
	var answer struct {
		Data []struct{ Text string } `json:"data"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		return fmt.Errorf("verify round %d: the comments answer is not bd's JSON envelope: %w", w.Round, err)
	}
	for _, comment := range answer.Data {
		if comment.Text == w.Marker {
			return nil
		}
	}
	return fmt.Errorf("verify round %d: no comment on %s holds marker %q", w.Round, w.ID, w.Marker)
}
