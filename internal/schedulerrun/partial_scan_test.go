package schedulerrun

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

func partialStore(records []contextRecord, failed ...error) contextStore {
	return contextStore{
		partial: func(string) ([]contextRecord, []error) { return records, failed },
		status: func(string, []string) map[string]beadStatusInfo {
			return map[string]beadStatusInfo{"gt-live": {Status: "open"}}
		},
		blocked: func(string, []string) ([]*beads.Issue, error) { return nil, nil },
	}
}

func storeErr(dir string) error {
	return fmt.Errorf("listing sling contexts in %s: %w", dir, errors.New("bd down"))
}

// pass runs one pass over build(townRoot), with capacity spent so the plan is
// built and reported but nothing is slung.
func pass(t *testing.T, build func(townRoot string) contextStore) (string, Report, string, error) {
	t.Helper()
	townRoot := townWithRigDirs(t, "alpha")
	writeCapacityTownSettings(t, townRoot)
	var errOut strings.Builder
	report, err := runWith(t.Context(), Options{TownRoot: townRoot, Actor: "test", Out: io.Discard, ErrOut: &errOut},
		Deps{Seats: func(string, bool) (Seats, error) { return Seats{Free: 0}, nil }}, build(townRoot))
	return townRoot, report, errOut.String(), err
}

func TestPartialScan(t *testing.T) {
	t.Parallel()

	t.Run("answering stores dispatch and the failed store is named", func(t *testing.T) {
		t.Parallel()
		var failedDir string
		_, report, errOut, err := pass(t, func(townRoot string) contextStore {
			failedDir = filepath.Join(townRoot, "alpha", ".beads")
			live := contextRecordFixture(t, townRoot, "alpha", "gt-wisp-live", "gt-live", 0)
			return partialStore([]contextRecord{live}, storeErr(failedDir))
		})
		if err != nil {
			t.Fatalf("pass: %v", err)
		}
		if got := strings.Count(errOut, failedDir); got != 1 || report.Skipped != 1 || len(report.SkippedStores) != 1 || !strings.Contains(report.SkippedStores[0], failedDir) {
			t.Fatalf("report = %+v, warnings = %q: want the live context planned and %s named once", report, errOut, failedDir)
		}
	})

	t.Run("a skipped store never records an empty scan", func(t *testing.T) {
		t.Parallel()
		townRoot, _, _, err := pass(t, func(townRoot string) contextStore {
			return partialStore(nil, storeErr(filepath.Join(townRoot, "alpha", ".beads")))
		})
		if err != nil {
			t.Fatalf("pass: %v", err)
		}
		if empty, err := beads.SlingContextScanIsEmpty(townRoot, time.Now()); err != nil || empty {
			t.Fatalf("SlingContextScanIsEmpty = (%v, %v), want the next heartbeat to read again", empty, err)
		}
	})

	t.Run("every store failing fails the pass", func(t *testing.T) {
		t.Parallel()
		alphaDown, townDown := errors.New("alpha store down"), errors.New("town store down")
		_, report, _, err := pass(t, func(string) contextStore { return partialStore(nil, alphaDown, townDown) })
		if !errors.Is(err, alphaDown) || !errors.Is(err, townDown) {
			t.Fatalf("pass = (%+v, %v), want an error naming every failed store", report, err)
		}
	})
}
