//go:build integration

package k8s

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// absentSubstringInFileViolations returns name when path cannot be read or its
// text holds sub: an unreadable file is not a clean render.
func absentSubstringInFileViolations(path, sub, name string) []string {
	text, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(text), sub) {
		return []string{name}
	}
	return nil
}

// TestIntegrationKindAbsentSubstringInFileViolations drives the substring
// absence check through a clean file, a file holding the text and a missing
// file.
func TestIntegrationKindAbsentSubstringInFileViolations(t *testing.T) {
	t.Parallel()
	const name = "no API placeholder survives the render"
	for _, tc := range []struct {
		desc  string
		text  string
		files bool
		want  []string
	}{
		{desc: "a file without the text is clean", text: "apiServerPort: 29002\n", files: true},
		{desc: "a file holding the text is a violation", text: "apiServerPort: __API_PORT__\n", files: true, want: []string{name}},
		{desc: "a missing file is a violation", want: []string{name}},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			path := t.TempDir() + "/kind-config.yaml"
			if tc.files {
				writeStateFile(path, tc.text)
			}
			got := absentSubstringInFileViolations(path, "__API_PORT__", name)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: absentSubstringInFileViolations(%q, %q) = %q, want %q", tc.desc, path, "__API_PORT__", got, tc.want)
			}
		})
	}
}

// TestIntegrationKindUpPorts holds the up.sh scenarios kind_test.sh ran: the
// controller pin and its rollout order, a moved gateway port and an API server
// port set per run.
func TestIntegrationKindUpPorts(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	const patchArgs = `-n agent-sandbox-system patch deployment agent-sandbox-controller --type merge -p {"spec":{"template":{"spec":{"nodeSelector":{"gt.dev/pool":"core"}}}}}`

	t.Run("fresh up", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"fresh up exits 0", code == 0},
			{"the agent-sandbox controller deployment is patched once with exactly the core nodeSelector", callsWith(calls, patchArgs) == 1},
			{"the controller is pinned before its rollout is awaited", before(calls, "patch deployment agent-sandbox-controller", "rollout status deployment/agent-sandbox-controller")},
		}, out, calls)
	})

	t.Run("a busy port moves the gateway mapping", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/busy-port", "28999\n")
		writeStateFile(s.state+"/colima-running", "")
		out, code, calls := s.run(t, h, []string{"GT_K8S_GATEWAY_PORT=29001"}, h.up)
		cfg := readFileOr(s.state+"/kind-config.yaml", "")
		reportFailedChecks(t, []kindCheck{
			{"up exits 0 with a moved gateway port", code == 0},
			{"GT_K8S_GATEWAY_PORT moves the mapping to a free port", strings.Contains(cfg, "hostPort: 29001")},
		}, out, calls)
	})

	t.Run("the API server port is set per run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/colima-running", "")
		out, code, calls := s.run(t, h, []string{"GT_K8S_API_PORT=29002"}, h.up)
		cfg := readFileOr(s.state+"/kind-config.yaml", "")
		reportFailedChecks(t, []kindCheck{
			{"up exits 0 with a configured API port", code == 0},
			{"the rendered config carries the API port", strings.Contains(cfg, "apiServerPort: 29002")},
			{"the gateway port keeps its own value", strings.Contains(cfg, "hostPort: 28443")},
		}, out, calls)
		reportViolations(t, absentSubstringInFileViolations(s.state+"/kind-config.yaml", "__API_PORT__", "no API placeholder survives the render"), out, calls)
	})
}
