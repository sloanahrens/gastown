package daemon

import (
	"errors"
	"testing"
)

// TestLibrarySeedStep pins each job state's action, the failed Job's parking
// error, and that a state the seed does not name is an error, never apply.
func TestLibrarySeedStep(t *testing.T) {
	t.Parallel()
	complete, active, failed := cacheTrimJobStateComplete, cacheTrimJobStateActive, cacheTrimJobStateFailed
	zero, past := cacheTrimJobStateKind(0), cacheTrimJobStateActive+1
	for _, tc := range []struct {
		name    string
		state   *cacheTrimJobStateKind
		want    librarySeedAction
		wantErr error
	}{
		{"no Job", nil, librarySeedApply, nil},
		{"complete", &complete, librarySeedDeleteThenApply, nil},
		{"active", &active, librarySeedNothing, nil},
		{"failed", &failed, librarySeedNothing, errLibrarySeedParked},
		{"unknown", &zero, 0, errLibrarySeedUnknownState},
		{"unknown past the last kind", &past, 0, errLibrarySeedUnknownState},
	} {
		got, err := librarySeedStep(tc.state)
		if got != tc.want || !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: librarySeedStep = %v, %v; want %v, %v", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

// TestLibrarySeedFreshStep pins that a completed Job is current only under the
// registry's key, and that an empty key is an error, never a match.
func TestLibrarySeedFreshStep(t *testing.T) {
	t.Parallel()
	complete, active, failed := cacheTrimJobStateComplete, cacheTrimJobStateActive, cacheTrimJobStateFailed
	past := cacheTrimJobStateActive + 1
	const key, other = "key-1", "key-2"
	for _, tc := range []struct {
		name          string
		state         *cacheTrimJobStateKind
		applied, want string
		action        librarySeedAction
		wantErr       error
	}{
		{"no Job", nil, "", key, librarySeedApply, nil},
		{"active", &active, "", key, librarySeedNothing, nil},
		{"failed", &failed, "", key, librarySeedNothing, errLibrarySeedParked},
		{"complete with the same key", &complete, key, key, librarySeedNothing, nil},
		{"complete with another key", &complete, other, key, librarySeedDeleteThenApply, nil},
		{"complete with no applied key", &complete, "", key, librarySeedDeleteThenApply, nil},
		{"unknown state", &past, key, key, 0, errLibrarySeedUnknownState},
		{"empty wantKey", &complete, key, "", 0, errLibrarySeedNoKey},
	} {
		got, err := librarySeedFreshStep(tc.state, tc.applied, tc.want)
		if got != tc.action || !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: librarySeedFreshStep = %v, %v; want %v, %v", tc.name, got, err, tc.action, tc.wantErr)
		}
	}
}
