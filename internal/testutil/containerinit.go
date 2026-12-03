package testutil

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/testcontainers/testcontainers-go"
)

// containerInitOutcome is what a failed container-backed bd init means for the
// test that made it. The zero value is containerInitFailed, so an outcome that
// is never classified fails the test rather than skipping it.
type containerInitOutcome int

const (
	containerInitFailed containerInitOutcome = iota
	containerInitGone
)

// String names the outcome, so an assertion failure reads as the decision it
// is rather than as 0 or 1.
func (o containerInitOutcome) String() string {
	switch o {
	case containerInitFailed:
		return "initFailed"
	case containerInitGone:
		return "containerGone"
	}
	return fmt.Sprintf("containerInitOutcome(%d)", int(o))
}

// classifyContainerInit separates the one transient condition from every
// regression: the container this test pinned is gone, or bd said something
// else.
func classifyContainerInit(b *beads.Beads, err error) containerInitOutcome {
	if b != nil && b.ContainerUnavailable(err) {
		return containerInitGone
	}
	return containerInitFailed
}

// FailContainerInit fails t on a container-backed bd init error, saying
// whether the shared test Dolt container was gone or bd answered. A gone
// container records the process-wide verdict, so every later FailContainerInit
// fails at once with that first cause instead of re-reading Docker. Both fail:
// the caller opted in to the container tests (GT_TEST_DOCKER=1), so a container
// that went away is lost coverage, not an absence of evidence to skip on — and
// a blanket skip leaves the suite green while hiding exactly the regressions it
// exists to catch (gt-cbtl).
func FailContainerInit(t *testing.T, b *beads.Beads, err error) {
	t.Helper()
	state, logTail := dockerContainerReads(doltCtr)
	failContainerInit(t, &sharedDoltVerdict, b, err, state, logTail)
}

// goneContainerReadTimeout bounds the Docker reads a gone-container failure
// makes, so an unresponsive daemon cannot hang a sweep on the failure path.
const goneContainerReadTimeout = 15 * time.Second

// failContainerInit is FailContainerInit with the gone-container reads passed
// in (gt-z0l8xi). A gone container records v as the verdict before it fails, so
// every later init fails at once with that first cause (gt-knhj2h).
func failContainerInit(t testing.TB, v *doltVerdict, b *beads.Beads, err error, state containerState, logTail containerLog) {
	t.Helper()
	// A real Fatalf never returns; one that does must not classify or read a
	// server already known dead.
	if failIfDoltServerFailed(t, v) {
		return
	}
	if classifyContainerInit(b, err) == containerInitGone {
		ctx, cancel := context.WithTimeout(context.Background(), goneContainerReadTimeout)
		defer cancel()
		cause := fmt.Errorf("bd init failed: the test Dolt container is gone: %v: %s", err, goneContainerDetail(ctx, state, logTail))
		// Deciding and recording are one step, so a concurrent caller that loses
		// the race fails with the cause kept, not its own.
		t.Fatalf("%v", v.firstOrRecord(cause))
		return
	}
	t.Fatalf("bd init failed: %v", err)
}

// dockerContainerReads returns how the gone-container failure reads ctr; a nil
// ctr yields nil reads, which the detail names as no container started.
func dockerContainerReads(ctr testcontainers.Container) (containerState, containerLog) {
	if noContainer(ctr) {
		return nil, nil
	}
	return func(ctx context.Context) (string, int, bool, time.Time, error) {
			st, err := ctr.State(ctx)
			if err != nil {
				return "", 0, false, time.Time{}, err
			}
			if st == nil {
				return "", 0, false, time.Time{}, errors.New("no state")
			}
			finished, err := time.Parse(time.RFC3339Nano, st.FinishedAt)
			if err != nil {
				return "", 0, false, time.Time{}, fmt.Errorf("finish time %q is not RFC 3339: %w", st.FinishedAt, err)
			}
			return string(st.Status), st.ExitCode, st.OOMKilled, finished, nil
		}, func(ctx context.Context) (string, error) {
			return containerLogTail(ctx, ctr)
		}
}
