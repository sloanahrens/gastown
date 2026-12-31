//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// TestIntegrationKindTownRollback holds the town registration rollback, failed
// providers, rerun and installed-release cases kind_test.sh ran.
func TestIntegrationKindTownRollback(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	sum := sha256.Sum256([]byte(readFile(h.root + "/deploy/k8s/values/kind.yaml")))
	digest := hex.EncodeToString(sum[:])

	t.Run("a failed town registration puts the previous entry back", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\nk8s\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		out, code, calls := s.run(t, h, []string{"STUB_TOWN_ADD_FAIL_ONCE=1"}, h.up, "--register-town")
		list := readFileOr(s.state+"/town-gw-list", "")
		reportFailedChecks(t, []kindCheck{
			{"the failed registration exits non-zero", code != 0},
			{"the failure says the gateway could not be registered", strings.Contains(out, "cannot register k8s")},
			{"the previous k8s entry is back", exactLineCount(list, "k8s") == 1},
			{"the rollback says the entry is back", strings.Contains(out, "its previous entry is back")},
			{"the rollback restores the active gateway", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
			{"the active gateway is not the new one", strings.TrimRight(readFileOr(s.state+"/town-active", ""), "\n") == "docker"},
			{"the other gateway was never removed", exactLineCount(list, "docker") == 1},
		}, out, calls)
	})

	t.Run("a failed providers run stops up and leaves the town entry registered", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		out, code, calls := s.run(t, h, []string{"STUB_GO_FAILS=1"}, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"a failed providers run exits non-zero", code != 0},
			{"the failure names the command to run again from the repository root", strings.Contains(out, "(cd "+h.root+" && XDG_CONFIG_HOME="+s.home+"/.config go run ./cmd/openshell-providers -g k8s)")},
			{"the failed providers run leaves the k8s entry registered", exactLineCount(readFileOr(s.state+"/town-gw-list", ""), "k8s") == 1},
			{"the failed providers run leaves the previous gateway active", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "docker"},
		}, out, calls)
	})

	t.Run("register-town rerun replaces only the k8s entry", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		out, code, calls := s.run(t, h, nil, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"the first run exits 0", code == 0},
		}, out, calls)
		out, code, calls = s.run(t, h, nil, h.up, "--register-town")
		removeAt := strings.Index(calls, "gateway remove k8s")
		exportAt := strings.LastIndex(calls, "get secret openshell-client-tls")
		addAt := strings.LastIndex(calls, "gateway add https://127.0.0.1:28443 --local --name k8s")
		list := readFileOr(s.state+"/town-gw-list", "")
		reportFailedChecks(t, []kindCheck{
			{"the rerun exits 0", code == 0},
			{"the existing k8s entry is removed before the add", strings.Contains(calls, "gateway remove k8s")},
			{"the stale entry is removed before the town certificates are written", removeAt >= 0 && exportAt >= 0 && removeAt < exportAt},
			{"the town certificates are written before the new entry is added", exportAt >= 0 && addAt >= 0 && exportAt < addAt},
			{"no gateway other than k8s is removed", callsWith(calls, "gateway remove") == 1},
			{"the town list holds one k8s entry", exactLineCount(list, "k8s") == 1},
			{"the other gateway survives", exactLineCount(list, "docker") == 1},
			{"the active gateway is still docker", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "docker"},
		}, out, calls)
	})

	t.Run("register-town on an unchanged installed chart makes no helm call", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		writeStateFile(s.state+"/marker", "0.1.12:"+digest)
		must(os.MkdirAll(s.home+"/.config/openshell", 0o755))
		writeStateFile(s.state+"/town-gw-list", "docker\n")
		writeStateFile(s.state+"/town-active", "docker\n")
		out, code, calls := s.run(t, h, nil, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"register-town on an unchanged chart makes no helm call", helmUpgradeCalls(calls) == 0},
			{"register-town on an unchanged chart succeeds", code == 0},
		}, out, calls)
	})
}
