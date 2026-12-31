//go:build integration

package k8s

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// missingToolPath links every fake tool except tool, plus dirname, into a new
// directory. No system directory is on that PATH, so a tool installed on the
// host cannot answer for the missing one.
func missingToolPath(t *testing.T, tool string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "path-without-"+tool)
	must(os.MkdirAll(dir, 0o755))
	self, err := os.Executable()
	must(err)
	for name := range fakeTools {
		if name == tool {
			continue
		}
		must(os.Symlink(self, filepath.Join(dir, name)))
	}
	must(os.Symlink("/usr/bin/dirname", filepath.Join(dir, "dirname")))
	return dir
}

// runWithoutTool runs up.sh --register-town with PATH holding the fakes
// without tool and dirname only, starting /bin/bash by its path because bash
// is not on that PATH.
func (s *kindScenario) runWithoutTool(t *testing.T, h *kindHarness, tool string) (string, int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", h.up, "--register-town")
	cmd.Env = []string{
		"HOME=" + s.home, "CALLS=" + s.calls, "STATE=" + s.state, "GT_K8S_POLL_INTERVAL=0",
		"TMPDIR=" + s.tmp, "PATH=" + missingToolPath(t, tool),
	}
	cmd.Dir = h.root
	out, err := cmd.CombinedOutput()
	code := exitCode(err)
	if code == -1 {
		t.Fatalf("running %s without %s: %v", h.up, tool, err)
	}
	return string(out), code, readFileOr(s.calls, "")
}

// emptyCallLogViolations returns name when a run that must change nothing
// recorded a call in calls.
func emptyCallLogViolations(calls, name string) []string {
	if calls != "" {
		return []string{name}
	}
	return nil
}

// absentLineInFileViolations returns name when path cannot be read or holds a
// line equal to line, as grep -x matches a whole line: a list that cannot be
// read is not a clean list.
func absentLineInFileViolations(path, line, name string) []string {
	text, err := os.ReadFile(path)
	if err != nil || exactLineCount(string(text), line) != 0 {
		return []string{name}
	}
	return nil
}

// TestIntegrationKindAbsentLineInFileViolations drives the whole-line absence
// check through a clean list, a lookalike line, the line itself and a missing
// file.
func TestIntegrationKindAbsentLineInFileViolations(t *testing.T) {
	t.Parallel()
	const name = "the failed registration leaves no k8s entry in the town list"
	for _, tc := range []struct {
		desc  string
		text  string
		files bool
		want  []string
	}{
		{desc: "a list without the line is clean", text: "docker\n", files: true},
		{desc: "a lookalike line does not count", text: "docker\nk8s-other\n", files: true},
		{desc: "the exact line is a violation", text: "docker\nk8s\n", files: true, want: []string{name}},
		{desc: "a missing list is a violation", want: []string{name}},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "town-gw-list")
			if tc.files {
				writeStateFile(path, tc.text)
			}
			got := absentLineInFileViolations(path, "k8s", name)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: absentLineInFileViolations(%q, %q) = %q, want %q", tc.desc, path, "k8s", got, tc.want)
			}
		})
	}
}

// TestIntegrationKindEmptyCallLogViolations drives the empty-call-log check
// through a clean log and a log holding a call.
func TestIntegrationKindEmptyCallLogViolations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		desc  string
		calls string
		want  []string
	}{
		{desc: "an empty log is clean"},
		{desc: "a recorded call is a violation", calls: "docker inspect gt-registry [", want: []string{"nothing is changed without go"}},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			got := emptyCallLogViolations(tc.calls, "nothing is changed without go")
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: emptyCallLogViolations(%q) = %q, want %q", tc.desc, tc.calls, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindTownGuards holds the town certificate copy, the missing
// go and gt guards and the no-flag run cases kind_test.sh ran.
func TestIntegrationKindTownGuards(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("the town copy of the certificates is verified under the town config", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		out, code, calls := s.run(t, h, []string{"STUB_SECRET_ROTATES=1", "STUB_TOWN_INFO_FAILS=2"}, h.up, "--register-town")
		ca, lastCA := s.home+"/.config/openshell/gateways/k8s/mtls/ca.crt", s.state+"/last-ca"
		reportFailedChecks(t, []kindCheck{
			{"register-town succeeds once the town copy turns healthy", code == 0},
			{"the town gateway info was asked three times (two failures, then healthy)", atoi(readFileOr(s.state+"/town-info-calls", "")) == 3},
			{"the town ca.crt equals the LAST certificate the cluster served", exists(ca) && exists(lastCA) && readFileOr(ca, "") == readFileOr(lastCA, "")},
			{"the town copy was re-exported between the tries", strings.Contains(out, "town copy not healthy yet")},
			{"each failed try re-read all three client certificates (6 private+town reads, then 2 tries x 3)", callsWith(calls, "get secret openshell-client-tls") == 12},
			{"the active gateway is still the one from before", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "docker"},
		}, out, calls)

		s = townScenario(t, "docker\n", "docker\n")
		out, code, calls = s.run(t, h, []string{"STUB_TOWN_INFO_FAILS=999", "GT_K8S_CERT_TRIES=3"}, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"a town copy that never turns healthy fails the run", code != 0},
			{"the failure names the town config and the last error", strings.Contains(out, "BadSignature")},
			{"the retries are bounded by the try limit", atoi(readFileOr(s.state+"/town-info-calls", "")) == 3},
			{"the failed registration leaves the active gateway as it was", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "docker"},
		}, out, calls)
		reportViolations(t, absentLineInFileViolations(s.state+"/town-gw-list", "k8s", "the failed registration leaves no k8s entry in the town list"), out, calls)
	})

	t.Run("--register-town needs go and gt on PATH", func(t *testing.T) {
		t.Parallel()
		for _, tool := range []string{"go", "gt"} {
			t.Run(tool, func(t *testing.T) {
				t.Parallel()
				s := newKindScenario(t)
				out, code, calls := s.runWithoutTool(t, h, tool)
				reportFailedChecks(t, []kindCheck{
					{"a run without " + tool + " on PATH is refused", code != 0},
					{"the refusal names " + tool, strings.Contains(out, tool+" is not on PATH")},
				}, out, calls)
				reportViolations(t, emptyCallLogViolations(calls, "nothing is changed without "+tool), out, calls)
			})
		}
	})

	t.Run("a run without the flag leaves the town config alone", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"up exits 0", code == 0},
			{"the town active gateway is untouched", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
			{"the town gateway list is unchanged", strings.TrimRight(readFileOr(s.state+"/town-gw-list", ""), "\n") == "docker"},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out,
			[]absentFile{{"no town certificates are written", s.home + "/.config/openshell/gateways"}},
			[]absentText{{"no gateway command runs against the town config", "XDG=" + s.home + "/.config "}},
			nil), out, calls)
	})
}
