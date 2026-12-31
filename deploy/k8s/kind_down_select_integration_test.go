//go:build integration

package k8s

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationKindDownSelect holds what down.sh does with the town's selected
// gateway: a reselect after the removal drops the selection, a failed reselect,
// a probe that cannot read the selection, a config that names none, and a
// selection the removal invented where none was chosen.
func TestIntegrationKindDownSelect(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	down := filepath.Join(h.root, "deploy", "k8s", "kind", "down.sh")
	// setClusterUp writes the state of a live cluster with no registry and no
	// private gateway; the probe case needs those too and uses existingCluster.
	setClusterUp := func(s *kindScenario) {
		writeStateFile(s.state+"/colima-running", "")
		writeStateFile(s.state+"/cluster", "")
	}

	t.Run("down selects the previous gateway back when the town removal drops it", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		setClusterUp(s)
		out, code, calls := s.run(t, h, []string{"STUB_TOWN_REMOVE_CLEARS_ACTIVE=1"}, down)
		reportFailedChecks(t, []kindCheck{
			{"down exits 0", code == 0},
			{"the previous active gateway is selected again", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
			{"the reselect goes through the town config", strings.Contains(callsUnder(calls, s.home+"/.config"), "gateway select docker")},
		}, out, calls)
	})

	t.Run("a failed reselect fails the run and keeps the teardown", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "docker\n")
		writeStateFile(s.home+"/.config/openshell/active_gateway", "docker\n")
		setClusterUp(s)
		out, code, calls := s.run(t, h, []string{"STUB_TOWN_REMOVE_CLEARS_ACTIVE=1", "STUB_SELECT_FAIL=1"}, down)
		// An unreadable list fails the check: a missing file must not read as no k8s entry.
		list, err := os.ReadFile(s.state + "/town-gw-list")
		reportFailedChecks(t, []kindCheck{
			{"a failed reselect fails the run", code != 0},
			{"the failure names the gateway to select", strings.Contains(out, "openshell gateway select docker")},
			{"the half-done removal still tears the cluster down", strings.Contains(calls, "kind delete cluster")},
			{"the k8s entry is gone", err == nil && exactLineCount(string(list), "k8s") == 0},
		}, out, calls)
	})

	t.Run("down stops before removal when the active gateway cannot be probed", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "docker\n")
		existingCluster(s)
		out, code, calls := s.run(t, h, []string{"STUB_TOWN_LIST_FAILS=2"}, down)
		reportFailedChecks(t, []kindCheck{
			{"down refuses", code != 0},
			{"the failure names the active gateway probe", strings.Contains(out, "cannot read the active gateway")},
			{"the town k8s entry is kept", exactLineCount(readFileOr(s.state+"/town-gw-list", ""), "k8s") == 1},
			{"the cluster is kept", exists(s.state + "/cluster")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"no teardown runs before the refusal", "kind delete cluster"},
		}, nil), out, calls)
	})

	t.Run("down keeps a config that names no active gateway without selecting one", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "")
		setClusterUp(s)
		out, code, calls := s.run(t, h, nil, down)
		townCalls := callsUnder(calls, s.home+"/.config")
		reportFailedChecks(t, []kindCheck{
			{"down exits 0", code == 0},
			{"the k8s entry is removed", strings.Contains(townCalls, "gateway remove k8s")},
			{"the teardown runs", strings.Contains(calls, "kind delete cluster")},
		}, out, calls)
		reportViolations(t, resourceAbsence(townCalls, out, nil, []absentText{
			{"no gateway is selected", "gateway select"},
		}, nil), out, calls)
	})

	t.Run("down reports a selection the removal invented where none was chosen", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "")
		setClusterUp(s)
		out, code, calls := s.run(t, h, []string{"STUB_TOWN_REMOVE_SELECTS=docker"}, down)
		townCalls := callsUnder(calls, s.home+"/.config")
		reportFailedChecks(t, []kindCheck{
			{"the run fails", code != 0},
			{"the warning names the gateway the CLI selected", strings.Contains(out, "selected docker")},
			{"the teardown still runs", strings.Contains(calls, "kind delete cluster")},
		}, out, calls)
		reportViolations(t, resourceAbsence(townCalls, out, nil, []absentText{
			{"nothing is selected back", "gateway select"},
		}, nil), out, calls)
	})
}
