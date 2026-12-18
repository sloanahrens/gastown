package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/deployerinbox"
	"github.com/steveyegge/gastown/internal/runnerroll"
)

// runnerApplyPollInterval is how often Apply reads the answer while it waits.
const runnerApplyPollInterval = 5 * time.Second

// runnerApplyBound is how long Apply waits for the answer when its bound is zero.
const runnerApplyBound = 15 * time.Minute

// runnerApplyTarget is the runner's apply as a roll target: its Apply writes the
// deployer's apply request for one plan and waits for the answer, so the roll's
// landing hold brackets the whole apply.
type runnerApplyTarget struct {
	// plan is the plan directory name the apply request names.
	plan string
	// inbox is where the request file is written; answers is where the deployer
	// writes the answer to it.
	inbox   string
	answers string
	// request is the writer seam: writeRequestFile writes through its create,
	// chmod and remove, and newRequestID reads its now and random.
	request townDeployerRequestEnv
	// read reads one answer file; a missing file means the deployer has not
	// answered yet.
	read  func(name string) ([]byte, error)
	clock runnerroll.Clock
	// bound is how long Apply waits for the answer; zero means runnerApplyBound.
	bound time.Duration
}

// Name names the runner in the roll's messages.
func (t runnerApplyTarget) Name() string { return "runner" }

// Diff returns no lines: the apply has no live compare to show.
func (t runnerApplyTarget) Diff(context.Context) ([]string, error) { return nil, nil }

// WaitReady returns nil: Apply already waits for the deployer's answer.
func (t runnerApplyTarget) WaitReady(context.Context) error { return nil }

// Apply writes one apply request for the plan and returns nil only when the
// deployer answers applied. Any other status, an answer that names another
// request, and a bound that ends are errors naming the request.
func (t runnerApplyTarget) Apply(ctx context.Context) error {
	id, err := newRequestID(t.request.now(), t.request.random)
	if err != nil {
		return err
	}
	data, err := t.request.marshal(townDeployerRequestFile{ID: id, Kind: deployerinbox.KindApply, Plan: t.plan})
	if err != nil {
		return fmt.Errorf("encoding the apply request %s for the plan %s: %w", id, t.plan, err)
	}
	if err := writeRequestFile(t.request, filepath.Join(t.inbox, id+".json"), data); err != nil {
		return err
	}
	return t.await(ctx, id)
}

// await polls the answer to request id every runnerApplyPollInterval until it
// arrives, or until the bound ends. An answer that does not parse yet may be
// half written, so it is read again; the bound's error carries it.
func (t runnerApplyTarget) await(ctx context.Context, id string) error {
	bound := t.bound
	if bound == 0 {
		bound = runnerApplyBound
	}
	deadline := t.clock.Now().Add(bound)
	var unparsed error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := t.read(filepath.Join(t.answers, id+".json"))
		switch {
		case err == nil:
			var a deployerinbox.Answer
			if err := json.Unmarshal(data, &a); err != nil {
				unparsed = fmt.Errorf("the answer to the apply request %s does not parse: %w", id, err)
				break
			}
			if a.ID != id {
				return fmt.Errorf("the answer for the apply request %s names the request %s", id, a.ID)
			}
			if a.Status == deployerinbox.StatusApplied {
				return nil
			}
			return fmt.Errorf("the apply request %s was answered %s: %s", id, a.Status, a.Detail)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("reading the answer to the apply request %s: %w", id, err)
		}
		now := t.clock.Now()
		if !now.Before(deadline) {
			if unparsed != nil {
				return fmt.Errorf("%w; no parseable answer within %s", unparsed, bound)
			}
			return fmt.Errorf("no answer to the apply request %s within %s", id, bound)
		}
		t.clock.Sleep(ctx, min(deadline.Sub(now), runnerApplyPollInterval))
	}
}
