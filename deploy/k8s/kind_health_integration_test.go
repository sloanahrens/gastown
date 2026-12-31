//go:build integration

package k8s

import (
	"strings"
	"testing"
)

// TestIntegrationKindHealth holds the gateway health wait, certificate
// re-export and unhealthy-status cases kind_test.sh ran: a gateway that
// answers after two polls, one that never answers, a gateway whose handshake
// fails twice before it turns healthy, one that never turns healthy, and one
// that reports unhealthy beside a decoy healthy word.
func TestIntegrationKindHealth(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("the gateway answers late", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_CURL_FAILS=2"}, h.up)
		lastPoll := strings.LastIndex(calls, "curl -sk -o /dev/null")
		firstAdd := strings.Index(calls, "gateway add")
		reportFailedChecks(t, []kindCheck{
			{"up waits for the gateway and succeeds", code == 0},
			{"the gateway was polled until it answered", strings.Count(calls, "curl -sk -o /dev/null") == 3},
			{"the gateway is registered only after it answers", lastPoll >= 0 && firstAdd >= 0 && lastPoll < firstAdd},
		}, out, calls)

		s = newKindScenario(t)
		out, code, calls = s.run(t, h, []string{"STUB_CURL_FAILS=999", "GT_K8S_POLL_TRIES=3"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a gateway that never answers fails the run", code != 0},
			{"the wait is bounded by the try limit", strings.Count(calls, "curl -sk -o /dev/null") == 3},
			{"the failure names the port", strings.Contains(out, "127.0.0.1:28443")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "", nil,
			[]absentText{{"no gateway registration happens after the failure", "gateway add"}}, nil), out, calls)
	})

	t.Run("the gateway rewrites its certificates after the first export", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_INFO_FAILS=2"}, h.up)
		ca := readFileOr(s.home+"/gt/.runtime/sbx-k8s/xdg/openshell/gateways/k8s/mtls/ca.crt", "")
		reportFailedChecks(t, []kindCheck{
			{"up succeeds after re-exporting", code == 0},
			{"the client certificates were exported again for each failed handshake", strings.Count(calls, "get secret openshell-client-tls") == 9},
			{"the CA was read through the escaped jsonpath key", ca == `FAKE-ca\.crt-SECRETVALUE`},
		}, out, calls)

		s = newKindScenario(t)
		out, code, calls = s.run(t, h, []string{"STUB_INFO_FAILS=999", "GT_K8S_CERT_TRIES=3"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a gateway that never turns healthy fails the run", code != 0},
			{"the retry is bounded by the try limit", strings.Count(calls, "gateway info") == 3},
			{"the failure says the gateway is not healthy", strings.Contains(out, "not healthy")},
		}, out, calls)
	})

	t.Run("unhealthy is not healthy", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_INFO_UNHEALTHY=1", "GT_K8S_CERT_TRIES=3"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a gateway reporting unhealthy fails the run", code != 0},
			{"the run still says the gateway is not healthy", strings.Contains(out, "not healthy")},
		}, out, calls)

		s = newKindScenario(t)
		out, code, calls = s.run(t, h, []string{"STUB_INFO_UNHEALTHY=1", "STUB_INFO_DECOY=1", "GT_K8S_CERT_TRIES=2"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a healthy word in a message line does not make the gateway healthy", code != 0},
			{"the decoy gateway is retried only up to the try limit", strings.Count(calls, "gateway info") == 2},
		}, out, calls)
	})
}

// TestIntegrationKindInotify holds the VM inotify instance limit cases
// kind_test.sh ran: raising a rebuilt VM from the kernel default, leaving a
// limit already at 1024 alone, and stopping before the cluster when the read
// fails, the write fails, or the read is not a number.
func TestIntegrationKindInotify(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("inotify instances are raised after the VM profile starts", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"inotify instances are raised after the VM profile starts", code == 0 &&
				strings.TrimRight(readFileOr(s.state+"/sysctl.d/99-gt-inotify.conf", ""), "\n") == "fs.inotify.max_user_instances = 1024" &&
				strings.TrimRight(readFileOr(s.state+"/inotify-max", ""), "\n") == "1024" &&
				before(calls, "colima start gt-sbx", "sysctl --system") &&
				before(calls, "sysctl --system", "kind create cluster")},
		}, out, calls)
	})

	t.Run("inotify instances already high are left alone", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/inotify-max", "1024\n")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"inotify instances already high are left alone", code == 0 && hasCall(calls, "colima", "sysctl -n fs.inotify.max_user_instances")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "", nil, []absentText{
			{"no sysctl.d file is written when the limit is already high", "/etc/sysctl.d"},
			{"no sysctl --system runs when the limit is already high", "sysctl --system"},
		}, nil), out, calls)
	})

	t.Run("a failed inotify write stops up with the sysctl named", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_SYSCTL_WRITE_FAILS=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a failed inotify write stops up with the sysctl named", code != 0 && strings.Contains(out, "fs.inotify.max_user_instances")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "", nil, []absentText{
			{"no cluster is created after a failed inotify write", "kind create"},
		}, nil), out, calls)
	})

	t.Run("a failed inotify read stops up with the sysctl named", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_SYSCTL_READ_FAILS=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a failed inotify read stops up with the sysctl named", code != 0 && strings.Contains(out, "cannot read fs.inotify.max_user_instances")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "", nil, []absentText{
			{"no cluster is created after a failed inotify read", "kind create"},
		}, nil), out, calls)
	})

	t.Run("an inotify read that is not a number stops up with the sysctl named", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/inotify-max", "junk\n")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"an inotify read that is not a number stops up with the sysctl named", code != 0 && strings.Contains(out, "fs.inotify.max_user_instances")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "", nil, []absentText{
			{"no cluster is created after a non-numeric inotify read", "kind create"},
		}, nil), out, calls)
	})
}
