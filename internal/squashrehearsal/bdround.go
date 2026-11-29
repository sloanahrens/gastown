package squashrehearsal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// BDWrite is one round of bd traffic: the issue created, its comment marker
// and how long the two calls took.
type BDWrite struct {
	Round      int
	ID, Marker string
	Started    time.Time
	Millis     int64
}

// Round creates an issue and comments a marker on it, returning a write only
// when both calls succeeded.
func (b BD) Round(ctx context.Context, n int) (BDWrite, error) {
	started, marker := b.Now(), fmt.Sprintf("squash-rehearsal-marker-%d", n)
	out, err := b.call(ctx, "create", fmt.Sprintf("squash rehearsal round %d", n), "--type", "task")
	if err != nil {
		return BDWrite{}, fmt.Errorf("round %d: the create call failed; bd's output is withheld", n)
	}
	var answer struct {
		Data struct{ ID string } `json:"data"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		return BDWrite{}, fmt.Errorf("round %d: the create answer is not bd's JSON envelope: %w", n, err)
	}
	if answer.Data.ID == "" {
		return BDWrite{}, fmt.Errorf("round %d: the create answer holds no issue id", n)
	}
	if _, err := b.call(ctx, "comments", "add", answer.Data.ID, marker); err != nil {
		return BDWrite{}, fmt.Errorf("round %d: the comment call failed; bd's output is withheld", n)
	}
	return BDWrite{Round: n, ID: answer.Data.ID, Marker: marker, Started: started, Millis: b.Now().Sub(started).Milliseconds()}, nil
}
