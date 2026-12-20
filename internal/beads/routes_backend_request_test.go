package beads

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunRouteBackendRequest(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	now := time.Date(2026, 12, 20, 15, 4, 5, 123456789, time.FixedZone("X", 3600))
	const (
		prefix = "al-"
		label  = "migrate"
		stamp  = "20261220T140405.123456789Z-migrate"
		backup = "/town/.beads/routes.jsonl.bak-20261220T140405.123456789Z-migrate"
	)
	errFind, errSet := errors.New("no town"), errors.New("gateway down")
	badLabel := []string{"--label", "routes.jsonl.bak-<timestamp>-<label>"}
	cases := []struct {
		name              string
		label             string
		findErr, setErr   error
		change            RouteBackendChange
		wantFind, wantSet bool
		wantOut           string
		wantErr           []string
		wrapped           error
	}{
		{"changed route", label, nil, nil, RouteBackendChange{Prefix: prefix, Was: BackendDolt, Now: BackendTracker, Backup: backup, Changed: true}, true, true, "route al-: backend dolt -> tracker; backup " + backup + "\n", nil, nil},
		{"unchanged route", label, nil, nil, RouteBackendChange{Prefix: prefix, Was: BackendTracker, Now: BackendTracker}, true, true, "route al-: backend tracker -> tracker; backup \n", nil, nil},
		{"label with slash", "bad/label", nil, nil, RouteBackendChange{}, false, false, "", badLabel, nil},
		{"empty label", "", nil, nil, RouteBackendChange{}, false, false, "", badLabel, nil},
		{"find town fails", label, errFind, nil, RouteBackendChange{}, true, false, "", []string{"route backend:", errFind.Error()}, errFind},
		{"set fails", label, nil, errSet, RouteBackendChange{Backup: backup}, true, true, "backup " + backup + "\n", []string{"route backend:", errSet.Error()}, errSet},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			var findCalled, setCalled bool
			var gotDir, gotPrefix, gotBackend, gotStamp string
			err := RunRouteBackend(RouteBackendDeps{
				FindTown: func() (string, error) { findCalled = true; return town, tc.findErr },
				Now:      func() time.Time { return now },
				Set: func(beadsDir, p, backend, s string) (RouteBackendChange, error) {
					setCalled = true
					gotDir, gotPrefix, gotBackend, gotStamp = beadsDir, p, backend, s
					return tc.change, tc.setErr
				},
				Out: &out,
			}, prefix, BackendTracker, tc.label)
			if findCalled != tc.wantFind || setCalled != tc.wantSet {
				t.Errorf("find %v, set %v; want find %v, set %v", findCalled, setCalled, tc.wantFind, tc.wantSet)
			}
			if tc.wantSet && (gotDir != filepath.Join(town, ".beads") || gotPrefix != prefix || gotBackend != BackendTracker || gotStamp != stamp) {
				t.Errorf("Set args = %q %q %q %q; want %q %q %q %q", gotDir, gotPrefix, gotBackend, gotStamp, filepath.Join(town, ".beads"), prefix, BackendTracker, stamp)
			}
			if out.String() != tc.wantOut {
				t.Errorf("output = %q, want %q", out.String(), tc.wantOut)
			}
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("err = nil, want one naming %v", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want one naming %q", err, want)
				}
			}
			if tc.wrapped != nil && !errors.Is(err, tc.wrapped) {
				t.Errorf("err = %v, want wrapping %v", err, tc.wrapped)
			}
		})
	}
}
