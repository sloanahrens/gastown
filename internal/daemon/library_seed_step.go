package daemon

import (
	"errors"
	"fmt"
)

// librarySeedAction is what the library seed does at a claim. The zero value is
// no action, so an error return never reads as apply.
type librarySeedAction int

const (
	librarySeedApply librarySeedAction = iota + 1
	librarySeedDeleteThenApply
	librarySeedNothing
)

// errLibrarySeedParked marks a failed library Job. The claim stays parked until
// the Job is deleted, so the seed neither reruns nor clears it.
var errLibrarySeedParked = errors.New("a failed library Job parks the claim until it is deleted")

// errLibrarySeedUnknownState marks a Job state the seed does not name.
var errLibrarySeedUnknownState = errors.New("unknown library Job state")

// librarySeedStep decides the library seed's action from the claim's library Job
// state. A nil state is no Job, the only input that applies: a zero kind from a
// failed read must refuse, not apply.
func librarySeedStep(state *cacheTrimJobStateKind) (librarySeedAction, error) {
	if state == nil {
		return librarySeedApply, nil
	}
	switch *state {
	case cacheTrimJobStateComplete:
		return librarySeedDeleteThenApply, nil
	case cacheTrimJobStateActive:
		return librarySeedNothing, nil
	case cacheTrimJobStateFailed:
		return librarySeedNothing, errLibrarySeedParked
	}
	return 0, fmt.Errorf("%w: %d", errLibrarySeedUnknownState, *state)
}

// errLibrarySeedNoKey marks a freshness check with no version key: an empty key
// would match a Job with no annotation.
var errLibrarySeedNoKey = errors.New("the library seed has no version key to compare the Job against")

// librarySeedFreshStep decides the action from a Job's state and the version key it
// was applied for. A completed Job is current only under wantKey, the registry's key;
// every other state decides as librarySeedStep does.
func librarySeedFreshStep(state *cacheTrimJobStateKind, appliedKey, wantKey string) (librarySeedAction, error) {
	if wantKey == "" {
		return 0, errLibrarySeedNoKey
	}
	if state == nil || *state != cacheTrimJobStateComplete {
		return librarySeedStep(state)
	}
	if appliedKey == wantKey {
		return librarySeedNothing, nil
	}
	return librarySeedDeleteThenApply, nil
}
