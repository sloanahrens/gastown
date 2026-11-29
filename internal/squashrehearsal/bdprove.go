package squashrehearsal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

const bdCallTimeout = time.Minute

// BDRunner runs one bd invocation in dir with env and returns its standard output.
type BDRunner func(ctx context.Context, env []string, dir string, args ...string) ([]byte, error)

// BD is a bd call runner: its run function, closed environment, directory and clock.
type BD struct {
	Run BDRunner
	Env []string
	Dir string
	Now func() time.Time
}

// call runs bd's sql argv with --sandbox first and --json last, under bdCallTimeout.
func (b BD) call(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, bdCallTimeout)
	defer cancel()
	return b.Run(ctx, b.Env, b.Dir, append(append([]string{"--sandbox"}, args...), "--json")...)
}

// Prove proves through bd's own database list that bd reaches the scratch server.
func (b BD) Prove(ctx context.Context, token string) error {
	return b.prove(ctx, beadsql.ShowDatabases(), token)
}

// prove answers q's database list and passes only on an exact marker value; bd's error is withheld.
func (b BD) prove(ctx context.Context, q beadsql.Query, token string) error {
	args, err := q.BdArgs()
	if err != nil {
		return err
	}
	out, err := b.call(ctx, args...)
	if err != nil {
		return fmt.Errorf("prove scratch through bd: the SHOW DATABASES call failed; bd's output is withheld")
	}
	var answer struct{ Data []map[string]any }
	if err := json.Unmarshal(out, &answer); err != nil {
		return fmt.Errorf("prove scratch through bd: the answer is not bd's JSON envelope: %w", err)
	}
	want := scratchMarker + token
	for _, row := range answer.Data {
		for _, value := range row {
			if value == want {
				return nil
			}
		}
	}
	return fmt.Errorf("prove scratch through bd: no SHOW DATABASES row holds %q", want)
}
