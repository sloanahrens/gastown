//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
)

type kindCheck struct {
	name string
	ok   bool
}

// kindReporter is what the failure reporters need from a test, so a test can
// record the messages they emit.
type kindReporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// reportFailedChecks reports each failed check by name, followed by the tails
// of the run's output and call log.
func reportFailedChecks(t kindReporter, checks []kindCheck, out, calls string) {
	t.Helper()
	for _, tc := range checks {
		if !tc.ok {
			t.Errorf("%s\noutput tail:\n%s\ncalls tail:\n%s", tc.name, lastLines(out, 40), lastLines(calls, 40))
		}
	}
}

// reportViolations reports each absence check a run broke, with the tails of
// the run's output and call log.
func reportViolations(t kindReporter, violations []string, out, calls string) {
	t.Helper()
	for _, v := range violations {
		t.Errorf("%s\noutput tail:\n%s\ncalls tail:\n%s", v, lastLines(out, 40), lastLines(calls, 40))
	}
}

type recordingReporter struct{ msgs []string }

func (r *recordingReporter) Helper() {}

func (r *recordingReporter) Errorf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

// TestIntegrationKindReporters drives each reporter through a failing and a
// clean row and compares the whole list of messages it emits.
func TestIntegrationKindReporters(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(r *recordingReporter)
		want []string
	}{
		{
			name: "a failed check reports its name and the tails",
			run: func(r *recordingReporter) {
				reportFailedChecks(r, []kindCheck{{"x", false}}, "o", "c")
			},
			want: []string{"x\noutput tail:\no\ncalls tail:\nc"},
		},
		{
			name: "a passing check reports nothing",
			run: func(r *recordingReporter) {
				reportFailedChecks(r, []kindCheck{{"x", true}}, "o", "c")
			},
		},
		{
			name: "a violation reports its name and the tails",
			run: func(r *recordingReporter) {
				reportViolations(r, []string{"y"}, "o", "c")
			},
			want: []string{"y\noutput tail:\no\ncalls tail:\nc"},
		},
		{
			name: "no violations report nothing",
			run: func(r *recordingReporter) {
				reportViolations(r, nil, "o", "c")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &recordingReporter{}
			tc.run(r)
			if len(r.msgs) != len(tc.want) || strings.Join(r.msgs, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("%s: reported %q, want %q", tc.name, r.msgs, tc.want)
			}
		})
	}
}

type pinCall struct{ name, text string }

// manifestPinViolations returns the absence checks a manifest-pin run broke: a
// forbidden call present in the log, a digest file present when a configured
// pin was given, and a verified copy replaced by a rejected download.
func manifestPinViolations(calls string, forbids []pinCall, digestPath, copyPath, copyWant string) []string {
	var v []string
	for _, f := range forbids {
		if strings.Contains(calls, f.text) {
			v = append(v, f.name)
		}
	}
	if digestPath != "" && exists(digestPath) {
		v = append(v, "a configured pin records no digest file")
	}
	if copyPath != "" && readFileOr(copyPath, "") != copyWant {
		v = append(v, "a rejected download leaves the verified copy in place")
	}
	return v
}

// existingCluster marks the cluster, registry and gateway as already there,
// so a run changes only what differs.
func existingCluster(s *kindScenario) {
	for _, name := range []string{"colima-running", "cluster", "has-registry", "gw"} {
		writeStateFile(s.state+"/"+name, "")
	}
}

// TestIntegrationKindManifestPinViolations drives each manifest-pin absence
// check to a violation and a clean pin run to none.
func TestIntegrationKindManifestPinViolations(t *testing.T) {
	t.Parallel()
	forbids := []pinCall{
		{name: "the unverified manifest is not applied", text: "kubectl apply -f /m.yaml"},
		{name: "no flag is patched onto an unverified deployment", text: "patch deployment metrics-server"},
	}
	const verified = "the copy verified before this run\n"
	cases := []struct {
		name   string
		calls  string
		digest bool
		copy   string
		want   int
	}{
		{name: "a clean pin run", calls: "kubectl get nodes [", copy: verified},
		{name: "the unverified manifest applied", calls: "kubectl apply -f /m.yaml [", copy: verified, want: 1},
		{name: "a flag patched before verification", calls: "kubectl -n kube-system patch deployment metrics-server [", copy: verified, want: 1},
		{name: "a digest file written for a configured pin", copy: verified, digest: true, want: 1},
		{name: "a rejected download replaced the verified copy", copy: "kind: List\n", want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := t.TempDir()
			digestPath, copyPath := "", d+"/m.yaml"
			if tc.digest {
				digestPath = d + "/m.yaml.sha256"
				writeStateFile(digestPath, "x\n")
			}
			writeStateFile(copyPath, tc.copy)
			got := manifestPinViolations(tc.calls, forbids, digestPath, copyPath, verified)
			if len(got) != tc.want {
				t.Errorf("%s: got %q, want %d violations", tc.name, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindManifestPins holds the pin mismatch and configured pin
// cases.
func TestIntegrationKindManifestPins(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	sum := sha256.Sum256([]byte("kind: List\n"))
	stubDigest := hex.EncodeToString(sum[:])
	zeros := strings.Repeat("0", 64)

	t.Run("the agent-sandbox manifest does not match its pin", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		rt := s.home + "/gt/.runtime/sbx-k8s"
		must(os.MkdirAll(rt, 0o755))
		writeStateFile(rt+"/agent-sandbox-v1.0.7.yaml.sha256", zeros+"\n")
		out, code, calls := s.run(t, h, nil, h.up)
		manifest := rt + "/agent-sandbox-v1.0.7.yaml"
		reportFailedChecks(t, []kindCheck{
			{"a changed agent-sandbox manifest stops the run", code != 0},
			{"the failure names both digests", strings.Contains(out, "refusing to apply it")},
		}, out, calls)
		reportViolations(t, manifestPinViolations(calls, []pinCall{
			{name: "the unverified manifest is not applied", text: "kubectl apply -f " + manifest},
		}, "", "", ""), out, calls)
	})

	t.Run("the metrics-server manifest does not match its pin", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		rt := s.home + "/gt/.runtime/sbx-k8s"
		must(os.MkdirAll(rt, 0o755))
		writeStateFile(rt+"/metrics-server-v0.9.0.yaml.sha256", zeros+"\n")
		out, code, calls := s.run(t, h, nil, h.up)
		manifest := rt + "/metrics-server-v0.9.0.yaml"
		reportFailedChecks(t, []kindCheck{
			{"a changed metrics-server manifest stops the run", code != 0},
			{"the failure names metrics-server and the version", strings.Contains(out, "metrics-server v0.9.0 is")},
			{"the failure refuses to apply it and names both digests", strings.Contains(out, "refusing to apply it")},
		}, out, calls)
		reportViolations(t, manifestPinViolations(calls, []pinCall{
			{name: "the unverified metrics-server manifest is not applied", text: "kubectl apply -f " + manifest},
			{name: "no flag is patched onto an unverified deployment", text: "patch deployment metrics-server"},
		}, "", "", ""), out, calls)
	})

	t.Run("a configured pin is used in place of the recorded digest", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		manifest := s.home + "/gt/.runtime/sbx-k8s/metrics-server-v0.9.0.yaml"
		out, code, calls := s.run(t, h, []string{"GT_K8S_METRICS_SERVER_SHA256=" + stubDigest}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a matching configured pin lets the run proceed", code == 0},
			{"the verified manifest is applied from the runtime copy", strings.Contains(calls, "kubectl apply -f "+manifest)},
		}, out, calls)
		reportViolations(t, manifestPinViolations(calls, nil, manifest+".sha256", "", ""), out, calls)
	})

	t.Run("a configured pin wins over a matching recorded digest", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		rt := s.home + "/gt/.runtime/sbx-k8s"
		must(os.MkdirAll(rt, 0o755))
		manifest := rt + "/metrics-server-v0.9.0.yaml"
		writeStateFile(manifest+".sha256", stubDigest+"\n")
		writeStateFile(manifest, "the copy verified before this run\n")
		pin := strings.Repeat("1", 64)
		out, code, calls := s.run(t, h, []string{"GT_K8S_METRICS_SERVER_SHA256=" + pin}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a configured pin wins over a matching recorded digest", code != 0},
			{"the failure names the configured digest", strings.Contains(out, "expected "+pin)},
		}, out, calls)
		reportViolations(t, manifestPinViolations(calls, []pinCall{
			{name: "the unverified manifest is not applied", text: "kubectl apply -f " + manifest},
		}, "", manifest, "the copy verified before this run\n"), out, calls)
	})
}

// TestIntegrationKindMetricsServer holds the download, apply order and
// insecure flag cases.
func TestIntegrationKindMetricsServer(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("fresh up", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, nil, h.up)
		if code != 0 {
			t.Fatalf("up.sh exited %d, want 0; output:\n%s", code, out)
		}
		manifest := s.home + "/gt/.runtime/sbx-k8s/metrics-server-v0.9.0.yaml"
		pin, pinErr := os.ReadFile(manifest + ".sha256")
		body, bodyErr := os.ReadFile(manifest)
		sum := sha256.Sum256(body)
		digestOK := pinErr == nil && bodyErr == nil && strings.TrimSpace(string(pin)) == hex.EncodeToString(sum[:])
		reportFailedChecks(t, []kindCheck{
			{"the metrics-server manifest is downloaded from the pinned release", hasCall(calls, "curl", "metrics-server/releases/download/v0.9.0/components.yaml")},
			{"the metrics-server manifest is applied from the local verified copy", strings.Contains(calls, "kubectl apply -f "+manifest)},
			{"the first fetch records the metrics-server digest", digestOK},
			{"metrics-server is installed after the cluster exists", before(calls, "kind create cluster", "kubectl apply -f "+manifest)},
			{"the insecure kubelet flag is patched in once", strings.Count(calls, "patch deployment metrics-server") == 1},
			{"the flag patch appends to the container args as a json op", strings.Contains(calls, `"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"`)},
			{"the flag is patched after the manifest is applied", before(calls, "apply -f "+manifest, "patch deployment metrics-server")},
			{"the metrics-server rollout follows the flag patch", before(calls, "patch deployment metrics-server", "rollout status deployment/metrics-server")},
		}, out, calls)
	})

	t.Run("a warning on stderr does not hide the flag", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, []string{"STUB_METRICS_WARNING=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the first warned run exits 0", code == 0},
		}, out, calls)
		out, code, calls = s.run(t, h, []string{"STUB_METRICS_WARNING=1"}, h.up)
		args := readFileOr(s.state+"/metrics-args", "")
		reportFailedChecks(t, []kindCheck{
			{"the warned reads still exit 0", code == 0},
			{"the flag is patched once across both runs", strings.Count(calls, "patch deployment metrics-server") == 1},
			{"the deployment carries the flag exactly once", strings.Count(args, "--kubelet-insecure-tls") == 1},
		}, out, calls)
	})

	t.Run("the insecure kubelet flag survives a rerun exactly once", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, _, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the first run patches the flag in", strings.Count(readFileOr(s.state+"/metrics-args", ""), "--kubelet-insecure-tls") == 1},
		}, out, calls)
		out, code, calls := s.run(t, h, nil, h.up)
		args := readFileOr(s.state+"/metrics-args", "")
		reportFailedChecks(t, []kindCheck{
			{"the rerun exits 0", code == 0},
			{"the flag is not patched again when the deployment already has it", strings.Count(calls, "patch deployment metrics-server") == 1},
			{"the deployment still carries the flag exactly once", strings.Count(args, "--kubelet-insecure-tls") == 1},
			{"the manifest's own container args survive the patch", strings.Contains(args, "--metric-resolution=15s")},
		}, out, calls)
	})
}
