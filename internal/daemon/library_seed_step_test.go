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
