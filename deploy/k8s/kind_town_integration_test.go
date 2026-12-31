//go:build integration

package k8s

import (
	"os"
	"strings"
	"testing"
)

// callsUnder returns the call-log lines made under the named XDG config home:
// the field ends at a space so a directory sharing its prefix is a different
// config.
func callsUnder(calls, xdg string) string {
	var keep []string
	for _, line := range strings.Split(calls, "\n") {
		if strings.Contains(line, "XDG="+xdg+" ") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// exactLineCount counts the lines of text equal to line, as grep -cx does.
func exactLineCount(text, line string) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		if l == line {
			n++
		}
	}
	return n
}

// stagingViolations returns the named staging check when dir cannot be read or
// still holds one of the script's .stage. temporary entries.
func stagingViolations(dir, name string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{name}
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".stage.") {
			return []string{name}
		}
	}
	return nil
}

// TestIntegrationKindTownHelpers drives each town helper through a clean input
// and the inputs that must report a violation or no match.
func TestIntegrationKindTownHelpers(t *testing.T) {
	t.Parallel()
	const town = "openshell gateway add https://127.0.0.1:28443 --local --name k8s [DOCKER_HOST= KUBECONFIG=x XDG=/h/.config UMASK=0022]"
	const priv = "openshell gateway add https://127.0.0.1:28443 --local --name k8s [DOCKER_HOST= KUBECONFIG=x XDG=/h/gt/.runtime/sbx-k8s/xdg UMASK=0022]"
	for _, tc := range []struct{ name, calls, want string }{
		{name: "only the matching lines are kept", calls: town + "\n" + priv, want: town},
		{name: "a private call and a shared prefix", calls: priv + "\n" + strings.Replace(town, "/h/.config ", "/h/.config2 ", 1)},
	} {
		if got := callsUnder(tc.calls, "/h/.config"); got != tc.want {
			t.Errorf("%s: callsUnder(%q) = %q, want %q", tc.name, tc.calls, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{name: "two exact lines", text: "k8s\nk8s\n", want: 2},
		{name: "lines holding the name plus text do not match", text: "k8s-other\nk8s \n k8s\n", want: 0},
	} {
		if got := exactLineCount(tc.text, "k8s"); got != tc.want {
			t.Errorf("%s: exactLineCount(%q, %q) = %d, want %d", tc.name, tc.text, "k8s", got, tc.want)
		}
	}
	const name = "the town staging directory is gone"
	for _, tc := range []struct {
		name    string
		files   []string
		missing bool
		want    []string
	}{
		{name: "a clean directory", files: []string{"tls.key", ".keep"}},
		{name: "a staging entry left behind", files: []string{".stage.abc123"}, want: []string{name}},
		{name: "a missing directory cannot be reported clean", missing: true, want: []string{name}},
	} {
		dir := t.TempDir()
		if tc.missing {
			dir += "/missing"
		}
		for _, f := range tc.files {
			writeStateFile(dir+"/"+f, "")
		}
		if got := stagingViolations(dir, name); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: stagingViolations(%q) = %q, want %q", tc.name, dir, got, tc.want)
		}
	}
}

// townScenario makes a scenario whose town config lists gateways; a non-empty active is its active gateway.
func townScenario(t *testing.T, gateways, active string) *kindScenario {
	t.Helper()
	s := newKindScenario(t)
	must(os.MkdirAll(s.home+"/.config/openshell", 0o755))
	writeStateFile(s.state+"/town-gw-list", gateways)
	if active != "" {
		writeStateFile(s.state+"/town-active", active)
	}
	return s
}

// TestIntegrationKindRegisterTown holds the town registration, active file,
// failed restore and no active gateway cases kind_test.sh ran.
func TestIntegrationKindRegisterTown(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("register the gateway in the town config", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n") // active only in the list's starred row
		out, code, calls := s.run(t, h, nil, h.up, "--register-town")
		townCalls := callsUnder(calls, s.home+"/.config")
		list := readFileOr(s.state+"/town-gw-list", "")
		mtls := s.home + "/.config/openshell/gateways/k8s/mtls"
		firstGoRun := strings.Index(calls, "go run ./cmd/openshell-providers")
		lastInfo := strings.LastIndex(calls, "gateway info")
		reportFailedChecks(t, []kindCheck{
			{"--register-town exits 0", code == 0},
			{"the k8s gateway is added to the town config", strings.Contains(townCalls, "gateway add https://127.0.0.1:28443 --local --name k8s")},
			{"the starred active gateway is selected back", strings.Contains(townCalls, "gateway select docker")},
			{"the active gateway is the one from before", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "docker"},
			{"the town list keeps the other gateway", exactLineCount(list, "docker") == 1},
			{"the town list holds one k8s entry", exactLineCount(list, "k8s") == 1},
			{"the town gateway is still registered in the private config", strings.Contains(callsUnder(calls, s.home+"/gt/.runtime/sbx-k8s/xdg"), "gateway add https://127.0.0.1:28443 --local --name k8s")},
			{"the town client certificates are exported too", callsWith(calls, "get secret openshell-client-tls") == 6},
			{"the town client key is mode 600", hasPerm(mtls+"/tls.key", 0o600)},
			{"the town CA certificate is mode 600", hasPerm(mtls+"/ca.crt", 0o600)},
			{"the town mtls directory is private", hasPerm(mtls, 0o700)},
			{"--register-town creates the providers once", callsWith(calls, "go run ./cmd/openshell-providers -g k8s") == 1},
			{"the providers run from the repository root", strings.Contains(calls, "go-cwd="+h.root)},
			{"the providers run under the town config home", hasCall(calls, "go run", "XDG="+s.home+"/.config ")},
			{"the providers run after the town copy is healthy", firstGoRun >= 0 && lastInfo >= 0 && firstGoRun > lastInfo},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, nil, []absentText{{"no key material is printed for the town config", "SECRETVALUE"}}), out, calls)
		reportViolations(t, stagingViolations(mtls, "the town staging directory is gone"), out, calls)
	})

	t.Run("register-town reads the active_gateway file", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		active := s.home + "/.config/openshell/active_gateway"
		writeStateFile(active, "docker\n")
		out, code, calls := s.run(t, h, nil, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"up exits 0", code == 0},
			{"the file's active gateway is selected back", strings.Contains(calls, "gateway select docker")},
			{"the active_gateway file keeps its value", strings.TrimRight(readFileOr(active, ""), "\n") == "docker"},
		}, out, calls)
	})

	t.Run("register-town fails loudly when the restore fails", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "docker\n")
		out, code, calls := s.run(t, h, []string{"STUB_SELECT_FAIL=1"}, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"a failed restore exits non-zero", code != 0},
			{"the failure says the gateway could not be restored", strings.Contains(out, "could not be restored to docker")},
			{"the failure names the command to run", strings.Contains(out, "openshell gateway select docker")},
			{"the k8s entry stays registered when only the restore fails", exactLineCount(readFileOr(s.state+"/town-gw-list", ""), "k8s") == 1},
		}, out, calls)
	})

	t.Run("register-town warns when no gateway is active", func(t *testing.T) {
		t.Parallel()
		s := townScenario(t, "docker\n", "")
		out, code, calls := s.run(t, h, nil, h.up, "--register-town")
		reportFailedChecks(t, []kindCheck{
			{"up exits 0", code == 0},
			{"the run warns that no gateway was active", strings.Contains(out, "no active gateway is named")},
			{"the warning says k8s becomes active", strings.Contains(out, "k8s becomes the active gateway")},
			{"the warning names the command to choose another", strings.Contains(out, "openshell gateway select")},
			{"k8s is the active gateway", strings.TrimRight(readFileOr(s.home+"/.config/openshell/active_gateway", ""), "\n") == "k8s"},
			{"the town list still holds the other gateway", exactLineCount(readFileOr(s.state+"/town-gw-list", ""), "docker") == 1},
		}, out, calls)
	})
}
