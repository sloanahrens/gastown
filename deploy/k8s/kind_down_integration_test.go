//go:build integration

package k8s

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegrationKindDown holds the down.sh teardown, --stop-vm, kept town
// selection and refused removal cases kind_test.sh ran.
func TestIntegrationKindDown(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	down := filepath.Join(h.root, "deploy", "k8s", "kind", "down.sh")

	t.Run("down tears the cluster down and leaves the VM running", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, down)
		reportFailedChecks(t, []kindCheck{
			{"down exits 0", code == 0},
			{"down deletes the kind cluster", strings.Contains(calls, "kind delete cluster --name gt-sbx")},
			{"down removes the registry", strings.Contains(calls, "rm -f gt-registry")},
			{"down removes the gateway registration", strings.Contains(calls, "gateway remove k8s")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"down leaves the VM running by default", "colima stop"},
			{"down changes no docker context when none flipped", "docker context use"},
		}, nil), out, calls)
	})

	t.Run("--stop-vm stops the colima profile and restores a flipped context", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/colima-running", "")
		writeStateFile(s.state+"/cluster", "")
		out, code, calls := s.run(t, h, []string{"STUB_CTX_FLIP=colima-gt-sbx"}, down, "--stop-vm")
		reportFailedChecks(t, []kindCheck{
			{"--stop-vm exits 0", code == 0},
			{"--stop-vm stops the colima profile", strings.Contains(calls, "colima stop -p gt-sbx")},
			{"--stop-vm restores a flipped context", strings.TrimRight(readFileOr(s.state+"/ctx", ""), "\n") == "desktop-linux"},
		}, out, calls)
	})

	t.Run("down removes the town's k8s entry and keeps the other gateway selected", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, down)
		townCalls := callsUnder(calls, s.home+"/.config")
		list := readFileOr(s.state+"/town-gw-list", "")
		reportFailedChecks(t, []kindCheck{
			{"down exits 0", code == 0},
			{"the k8s entry is removed from the town config", strings.Contains(townCalls, "gateway remove k8s")},
			{"the town config holds no k8s entry", exactLineCount(list, "k8s") == 0},
			{"the other town gateway is kept", exactLineCount(list, "docker") == 1},
			{"the other gateway stays selected", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
			{"only the k8s entry is removed from the town config", callsWith(townCalls, "gateway remove") == 1},
			{"the private registration is still removed", strings.Contains(callsUnder(calls, s.home+"/gt/.runtime/sbx-k8s/xdg"), "gateway remove k8s")},
			{"the town entry is removed before the cluster", before(calls, "gateway remove k8s", "kind delete cluster")},
		}, out, calls)
	})

	t.Run("down leaves a town config without a k8s entry alone", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		writeStateFile(s.state+"/colima-running", "")
		writeStateFile(s.state+"/cluster", "")
		out, code, calls := s.run(t, h, nil, down)
		townCalls := callsUnder(calls, s.home+"/.config")
		reportFailedChecks(t, []kindCheck{
			{"down exits 0", code == 0},
			{"the town gateway list is unchanged", strings.TrimRight(readFileOr(s.state+"/town-gw-list", ""), "\n") == "docker"},
			{"the town active gateway is unchanged", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
			{"the teardown still runs", strings.Contains(calls, "kind delete cluster")},
		}, out, calls)
		reportViolations(t, resourceAbsence(townCalls, out, nil, []absentText{
			{"no town gateway is removed", "gateway remove"},
			{"no town gateway is selected", "gateway select"},
		}, nil), out, calls)
	})

	t.Run("down refuses to remove the town's active k8s entry", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "k8s\n")
		writeStateFile(s.home+"/.config/openshell/active_gateway", "k8s\n")
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, down)
		reportFailedChecks(t, []kindCheck{
			{"down refuses", code != 0},
			{"the refusal names the active gateway", strings.Contains(out, "k8s is the active gateway")},
			{"the refusal names the command to select another gateway", strings.Contains(out, "openshell gateway select")},
			{"the town k8s entry is kept", exactLineCount(readFileOr(s.state+"/town-gw-list", ""), "k8s") == 1},
			{"the cluster is kept", exists(s.state + "/cluster")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"no teardown runs before the refusal", "kind delete cluster"},
		}, nil), out, calls)
	})
}
