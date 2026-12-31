//go:build integration

package k8s

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/testutil"
)

// TestMain runs the integration tier, except that a symlink to this binary
// named for a fake tool acts as that tool: the harness links each name in
// fakeTools into the child's PATH. syscall.Exit keeps a coverage build's exit
// hook off stderr.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if fn, ok := fakeTools[name]; ok {
		syscall.Exit(fn(name, os.Getenv("STATE"), os.Getenv("CALLS"), os.Args[1:]))
	}
	os.Exit(testutil.HermeticMain(m))
}

type fakeFn func(name, state, calls string, args []string) int

// fakeTools are the stubbed commands on the child PATH: the tools up.sh checks
// and calls, so a call never reaches a host binary.
var fakeTools = map[string]fakeFn{
	"docker":    fakeDocker,
	"colima":    fakeColima,
	"sudo":      fakeSudo,
	"sysctl":    fakeSysctl,
	"kind":      fakeKind,
	"lsof":      fakeLsof,
	"curl":      fakeCurl,
	"go":        fakeGo,
	"gt":        logOnly,
	"kubectl":   fakeKubectl,
	"helm":      fakeHelm,
	"openssl":   fakeOpenssl,
	"openshell": fakeOpenshell,
}

func logOnly(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	return 0
}

func logCall(calls, name string, args []string) {
	appendFile(calls, fmt.Sprintf("%s %s [DOCKER_HOST=%s KUBECONFIG=%s XDG=%s UMASK=%04o]\n",
		name, strings.Join(args, " "), os.Getenv("DOCKER_HOST"), os.Getenv("KUBECONFIG"),
		os.Getenv("XDG_CONFIG_HOME"), umask()))
}

func fakeDocker(name, state, calls string, args []string) int {
	sub := argAt(args, 0)
	if sub == "context" && argAt(args, 1) == "show" {
		fmt.Fprint(os.Stdout, readFile(state+"/ctx"))
		return 0
	}
	logCall(calls, name, args)
	switch {
	case sub == "context" && argAt(args, 1) == "use":
		writeStateFile(state+"/ctx", argAt(args, 2)+"\n")
	case sub == "inspect":
		if !exists(state + "/has-registry") {
			return 1
		}
	case sub == "run":
		writeStateFile(state+"/has-registry", "")
	case sub == "rm":
		removeIfExists(state + "/has-registry")
	case sub == "exec" && argAt(args, 1) == "-i":
		appendFile(state+"/hosts.toml", readAll(os.Stdin))
	}
	return 0
}

func fakeColima(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	switch argAt(args, 0) {
	case "status":
		if !exists(state + "/colima-running") {
			return 1
		}
	case "start":
		flipContext(state)
		if os.Getenv("STUB_COLIMA_FAIL") != "" {
			return 1
		}
		writeStateFile(state+"/colima-running", "")
	case "stop":
		flipContext(state)
		removeIfExists(state + "/colima-running")
	case "ssh":
		return colimaSSH(state, strings.Join(args, " "))
	}
	return 0
}

// flipContext models colima start switching docker's global context when
// STUB_CTX_FLIP names the profile.
func flipContext(state string) {
	if v := os.Getenv("STUB_CTX_FLIP"); v != "" {
		writeStateFile(state+"/ctx", v+"\n")
	}
}

func fakeSudo(name, state, calls string, args []string) int {
	if len(args) == 0 {
		return 1
	}
	mapped := make([]string, len(args))
	for i, a := range args {
		mapped[i] = strings.ReplaceAll(a, "/gt-absent-sysctl.d", state+"/sysctl.d")
	}
	return run(mapped[0], mapped[1:])
}

func fakeSysctl(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	if argAt(args, 0) != "--system" {
		return 0
	}
	// Apply the value the sysctl.d file holds, as the VM's sed does: only a
	// line that starts with the key counts.
	val := ""
	for _, line := range strings.Split(readFileOr(state+"/sysctl.d/99-gt-inotify.conf", ""), "\n") {
		if v, ok := strings.CutPrefix(line, "fs.inotify.max_user_instances = "); ok {
			val = v + "\n"
			break
		}
	}
	writeStateFile(state+"/inotify-max", val)
	return 0
}

func fakeKind(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	switch argAt(args, 0) + " " + argAt(args, 1) {
	case "get clusters":
		if exists(state + "/cluster") {
			fmt.Fprintln(os.Stdout, "gt-sbx")
		}
	case "get nodes":
		fmt.Fprintln(os.Stdout, "gt-sbx-control-plane")
	case "create cluster":
		cfg := argAt(args, 3)
		if cfg == "" {
			cfg = "/dev/null"
		}
		writeStateFile(state+"/kind-config.yaml", readFile(cfg))
		writeStateFile(state+"/cluster", "")
	case "delete cluster":
		removeIfExists(state + "/cluster")
	}
	return 0
}

func fakeLsof(name, state, calls string, args []string) int {
	if os.Getenv("STUB_LSOF_FAIL") != "" {
		return 2
	}
	busy := strings.TrimSpace(readFileOr(state+"/busy-port", ""))
	if busy != "" && strings.Contains(strings.Join(args, " "), ":"+busy) {
		fmt.Fprintf(os.Stdout, "kubectl 52678 someone 8u IPv4 TCP 127.0.0.1:%s (LISTEN)\n", busy)
	}
	return 0
}

func fakeCurl(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	out := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-o" {
			out = args[i+1]
		}
	}
	if out != "" && out != "/dev/null" {
		writeStateFile(out, "kind: List\n")
		return 0
	}
	n := atoi(readFileOr(state+"/curl-calls", ""))
	writeStateFile(state+"/curl-calls", strconv.Itoa(n+1)+"\n")
	if n < atoi(os.Getenv("STUB_CURL_FAILS")) {
		return 1
	}
	return 0
}

func fakeGo(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	wd, err := os.Getwd()
	if err != nil {
		must(err)
	}
	appendFile(calls, "go-cwd="+wd+"\n")
	if os.Getenv("STUB_GO_FAILS") != "" {
		return 1
	}
	return 0
}

// fakeKubectl keeps the cluster objects up.sh reads as state files.
func fakeKubectl(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "get statefulset/openshell"):
		if os.Getenv("STUB_GATEWAY_READ_FAILS") != "" {
			return 1
		}
		fmt.Fprint(os.Stdout, podNames(joined, envOr("STUB_GATEWAY_CONTAINERS", "openshell"), os.Getenv("STUB_GATEWAY_INIT")))
	case strings.Contains(joined, "get deployment/agent-sandbox-controller"):
		fmt.Fprint(os.Stdout, podNames(joined, envOr("STUB_CONTROLLER_CONTAINERS", "agent-sandbox-controller"), os.Getenv("STUB_CONTROLLER_INIT")))
	case strings.Contains(joined, "patch statefulset/openshell"):
		writeStateFile(state+"/patch-gateway", patchBody(args))
	case strings.Contains(joined, "patch deployment/agent-sandbox-controller"):
		writeStateFile(state+"/patch-controller", patchBody(args))
	case strings.Contains(joined, "get nodes -l gt.dev/pool"):
		if exists(state + "/kubectl-down") {
			fmt.Fprintln(os.Stderr, "The connection to the server 127.0.0.1:1 was refused")
			return 1
		}
		if !exists(state + "/no-layout") {
			fmt.Fprint(os.Stdout, "node/core-node\nnode/sandbox-node\n")
		}
	case strings.Contains(joined, "get secret openshell-client-tls"):
		secretValue(state, joined)
	case strings.Contains(joined, "get configmap gt-bootstrap"):
		if os.Getenv("STUB_BOOTSTRAP_READ_FAILS") != "" {
			return 1
		}
		if exists(state + "/marker") {
			fmt.Fprint(os.Stdout, "gt-bootstrap")
		}
	case strings.Contains(joined, "create configmap gt-bootstrap"):
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--from-literal="); ok {
				fmt.Fprintln(os.Stdout, v)
			}
		}
	case strings.Contains(joined, "get deployment metrics-server"):
		fmt.Fprint(os.Stdout, metricsArgs(state))
		if os.Getenv("STUB_METRICS_WARNING") != "" {
			fmt.Fprintln(os.Stderr, "Warning: unused parameter")
		}
	case strings.Contains(joined, "patch deployment metrics-server"):
		if strings.Contains(joined, `"value":"--kubelet-insecure-tls"`) {
			writeStateFile(state+"/metrics-args", metricsArgs(state)+" --kubelet-insecure-tls")
		}
	case strings.Contains(joined, "apply -f") && strings.Contains(joined, "gateway-nodeport.yaml"):
		// STUB_NODEPORT_APPLY_FAILS fails the NodePort apply, as a run that
		// stops before the install is marked finished.
		if os.Getenv("STUB_NODEPORT_APPLY_FAILS") != "" {
			return 1
		}
	case strings.Contains(joined, "apply -f -"):
		for _, line := range strings.Split(readAll(os.Stdin), "\n") {
			if v, ok := strings.CutPrefix(line, "helm="); ok {
				writeStateFile(state+"/marker", v)
			}
		}
	}
	return 0
}

// metricsArgs returns the args the metrics-server deployment carries: the
// manifest's defaults until a patch appends the insecure kubelet flag.
func metricsArgs(state string) string {
	return readFileOr(state+"/metrics-args",
		"--cert-dir=/tmp --secure-port=10250 --kubelet-preferred-address-types=InternalIP,ExternalIP,Hostname --kubelet-use-node-status-port --metric-resolution=15s")
}

// podNames answers the containers or init containers a pod template query names.
func podNames(joined, containers, initContainers string) string {
	if strings.Contains(joined, "initContainers") {
		return initContainers
	}
	return containers
}

// envOr returns the named environment variable's value, or fallback when the
// variable is unset; a set-but-empty value stays empty.
func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

func patchBody(args []string) string {
	body := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-p" {
			body = args[i+1]
		}
	}
	return body
}

func secretValue(state, joined string) {
	i := strings.LastIndex(joined, "['")
	if i < 0 {
		return
	}
	name, _, ok := strings.Cut(joined[i+2:], "']")
	if !ok {
		return
	}
	// STUB_SECRET_ROTATES serves a new CA on every read, as the chart's
	// certificate job does between two exports, and remembers the value served
	// last so a check can compare the exported copy against it.
	if os.Getenv("STUB_SECRET_ROTATES") != "" && strings.ReplaceAll(name, `\`, "") == "ca.crt" {
		n := atoi(readFileOr(state+"/secret-gen", "")) + 1
		writeStateFile(state+"/secret-gen", strconv.Itoa(n)+"\n")
		value := fmt.Sprintf("FAKE-ca.crt-SECRETVALUE-gen%d", n)
		writeStateFile(state+"/last-ca", value)
		fmt.Fprintln(os.Stdout, base64.StdEncoding.EncodeToString([]byte(value)))
		return
	}
	fmt.Fprintln(os.Stdout, base64.StdEncoding.EncodeToString([]byte("FAKE-"+name+"-SECRETVALUE")))
}

func fakeHelm(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	switch argAt(args, 0) {
	case "upgrade":
		writeStateFile(state+"/helm-release", "")
	case "list":
		// STUB_HELM_LIST_FAILS_FROM=N fails the Nth and later list calls, as a
		// query that cannot reach the cluster does. STUB_HELM_FAILED is a
		// release that exists but is not deployed (a failed or pending
		// upgrade); helm list --deployed omits it, as the CLI does.
		n := atoi(readFileOr(state+"/helm-list-n", "")) + 1
		writeStateFile(state+"/helm-list-n", strconv.Itoa(n)+"\n")
		if v := os.Getenv("STUB_HELM_LIST_FAILS_FROM"); v != "" && n >= atoi(v) {
			return 1
		}
		if exists(state+"/helm-release") && os.Getenv("STUB_HELM_FAILED") == "" {
			fmt.Fprintln(os.Stdout, "openshell")
		}
	}
	return 0
}

func fakeOpenssl(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	in, out := "", ""
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-in":
			in = args[i+1]
		case "-out":
			out = args[i+1]
		}
	}
	data, err := os.ReadFile(in)
	if err != nil {
		return 1
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		return 1
	}
	must(os.Chmod(out, 0o644)) // a tool that ignores the caller's umask
	return 0
}

// fakeOpenshell is the openshell stub. With an XDG config other than the
// town's, gateways live in state files; against the town's config the town
// list, active gateway and failure switches behave as the shell stub's do.
func fakeOpenshell(name, state, calls string, args []string) int {
	logCall(calls, name, args)
	home := os.Getenv("HOME")
	xdg := os.Getenv("XDG_CONFIG_HOME")
	town := xdg == "" || xdg == home+"/.config"
	joined := strings.Join(args, " ")
	gatewayName := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--name" {
			gatewayName = args[i+1]
		}
	}
	switch {
	case joined == "gateway list":
		if town {
			n := atoi(readFileOr(state+"/town-list-calls", "")) + 1
			writeStateFile(state+"/town-list-calls", strconv.Itoa(n)+"\n")
			// STUB_TOWN_LIST_FAILS=N fails the list from the Nth town call on.
			if v := os.Getenv("STUB_TOWN_LIST_FAILS"); v != "" && n >= atoi(v) {
				fmt.Fprintf(os.Stderr, "Error: cannot read %s/.config/openshell\n", home)
				return 1
			}
			// A header row and three columns, as the real list prints.
			fmt.Fprintln(os.Stdout, "NAME URL STATUS")
			active := strings.TrimRight(readFileOr(state+"/town-active", ""), "\n")
			for _, gw := range strings.Split(readFileOr(state+"/town-gw-list", ""), "\n") {
				gw = strings.TrimSpace(gw)
				if gw == "" {
					continue
				}
				if gw == active {
					fmt.Fprintf(os.Stdout, "* %s https://127.0.0.1:28443 healthy\n", gw)
				} else {
					fmt.Fprintf(os.Stdout, "  %s https://127.0.0.1:28443 healthy\n", gw)
				}
			}
			return 0
		}
		fmt.Fprint(os.Stdout, readFileOr(state+"/gw-list", ""))
		if exists(state + "/gw") {
			fmt.Fprintln(os.Stdout, "k8s")
		}
	case strings.HasPrefix(joined, "gateway add"):
		if town {
			n := atoi(readFileOr(state+"/town-add-calls", ""))
			writeStateFile(state+"/town-add-calls", strconv.Itoa(n+1)+"\n")
			// STUB_TOWN_ADD_FAIL_ONCE fails the first add only.
			if os.Getenv("STUB_TOWN_ADD_FAIL_ONCE") != "" && n == 0 {
				return 1
			}
			must(os.MkdirAll(home+"/.config/openshell", 0o755))
			if exactLineCount(readFileOr(state+"/town-gw-list", ""), gatewayName) == 0 {
				appendFile(state+"/town-gw-list", gatewayName+"\n")
			}
			townSetActive(home, state, gatewayName)
			return 0
		}
		writeStateFile(state+"/gw", "")
	case strings.HasPrefix(joined, "gateway select"):
		if town {
			if os.Getenv("STUB_SELECT_FAIL") != "" {
				return 1
			}
			townSetActive(home, state, argAt(args, 2))
		}
	case strings.HasPrefix(joined, "gateway remove"):
		if town {
			gw := argAt(args, 2)
			var keep []string
			for _, l := range strings.Split(readFileOr(state+"/town-gw-list", ""), "\n") {
				if l != "" && l != gw {
					keep = append(keep, l)
				}
			}
			left := strings.Join(keep, "\n")
			if left != "" {
				left += "\n"
			}
			writeStateFile(state+"/town-gw-list", left)
			// STUB_TOWN_REMOVE_CLEARS_ACTIVE drops the selection whichever gateway was removed.
			for _, p := range []string{state + "/town-active", home + "/.config/openshell/active_gateway"} {
				if os.Getenv("STUB_TOWN_REMOVE_CLEARS_ACTIVE") != "" || strings.TrimRight(readFileOr(p, ""), "\n") == gw {
					removeIfExists(p)
				}
			}
			if v := os.Getenv("STUB_TOWN_REMOVE_SELECTS"); v != "" {
				townSetActive(home, state, v)
			}
			return 0
		}
		removeIfExists(state + "/gw")
	case strings.Contains(joined, "gateway info"):
		if town && os.Getenv("STUB_TOWN_INFO_FAILS") != "" {
			tn := atoi(readFileOr(state+"/town-info-calls", ""))
			writeStateFile(state+"/town-info-calls", strconv.Itoa(tn+1)+"\n")
			if tn < atoi(os.Getenv("STUB_TOWN_INFO_FAILS")) {
				fmt.Fprintln(os.Stdout, "Error: invalid peer certificate: BadSignature")
			} else {
				fmt.Fprintln(os.Stdout, "Status: healthy")
			}
			return 0
		}
		n := atoi(readFileOr(state+"/info-calls", ""))
		writeStateFile(state+"/info-calls", strconv.Itoa(n+1)+"\n")
		// STUB_INFO_UNHEALTHY reports a status that is not healthy, with an
		// optional decoy healthy word in a message line; STUB_INFO_FAILS=N
		// answers nothing for the first N reads, as a failed handshake would.
		if os.Getenv("STUB_INFO_UNHEALTHY") != "" {
			fmt.Fprintln(os.Stdout, "Status: unhealthy")
			if os.Getenv("STUB_INFO_DECOY") != "" {
				fmt.Fprintln(os.Stdout, "Last check: the client certificate is healthy")
			}
			return 0
		}
		if n >= atoi(os.Getenv("STUB_INFO_FAILS")) {
			fmt.Fprintln(os.Stdout, "Status: healthy")
		}
	}
	return 0
}

// townSetActive records gateway as the town's active gateway in the active
// file and in state, creating the config directory the add stub creates.
func townSetActive(home, state, gateway string) {
	must(os.MkdirAll(home+"/.config/openshell", 0o755))
	writeStateFile(home+"/.config/openshell/active_gateway", gateway+"\n")
	writeStateFile(state+"/town-active", gateway+"\n")
}

func colimaSSH(state, joined string) int {
	switch {
	case strings.Contains(joined, "sysctl -n fs.inotify.max_user_instances"):
		if os.Getenv("STUB_SYSCTL_READ_FAILS") != "" {
			return 1
		}
		fmt.Fprint(os.Stdout, readFileOr(state+"/inotify-max", "128\n"))
	case strings.Contains(joined, "sysctl --system"):
		if os.Getenv("STUB_SYSCTL_WRITE_FAILS") != "" {
			return 1
		}
		return applySysctl(state, joined)
	}
	return 0
}

func applySysctl(state, joined string) int {
	must(os.MkdirAll(state+"/sysctl.d", 0o755))
	_, remote, _ := strings.Cut(joined, "-- ")
	return run("sh", []string{"-c", strings.ReplaceAll(remote, "/etc/sysctl.d", "/gt-absent-sysctl.d")})
}

func argAt(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readFile(path string) string {
	b, err := os.ReadFile(path)
	must(err)
	return string(b)
}

func writeStateFile(path, content string) {
	must(os.WriteFile(path, []byte(content), 0o644))
}

func appendFile(path, content string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	must(err)
	_, err = f.Write([]byte(content))
	must(err)
	must(f.Close())
}

func readAll(r io.Reader) string {
	b, err := io.ReadAll(r)
	must(err)
	return string(b)
}

func readFileOr(path, fallback string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	return string(b)
}

func removeIfExists(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		must(err)
	}
}

func atoi(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

func umask() int {
	m := syscall.Umask(0)
	syscall.Umask(m)
	return m
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func run(name string, args []string) int {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return exitCode(cmd.Run())
}

func exitCode(err error) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	return -1
}

type kindHarness struct{ root, up, bin string }

// newKindHarness copies the scripts, values and priority classes the run reads
// into t.TempDir() and links the fake tools beside it.
func newKindHarness(t *testing.T) *kindHarness {
	t.Helper()
	base := t.TempDir()
	h := &kindHarness{root: filepath.Join(base, "root"), bin: filepath.Join(base, "bin")}
	dst := filepath.Join(h.root, "deploy", "k8s")
	must(os.CopyFS(filepath.Join(dst, "kind"), os.DirFS("kind")))
	must(os.CopyFS(filepath.Join(dst, "values"), os.DirFS("values")))
	writeStateFile(filepath.Join(dst, "priority-classes.yaml"), readFile("priority-classes.yaml"))
	h.up = filepath.Join(dst, "kind", "up.sh")
	must(os.MkdirAll(h.bin, 0o755))
	self, err := os.Executable()
	must(err)
	for name := range fakeTools {
		must(os.Symlink(self, filepath.Join(h.bin, name)))
	}
	return h
}

type kindScenario struct{ home, state, calls, tmp string }

func newKindScenario(t *testing.T) *kindScenario {
	t.Helper()
	d := t.TempDir()
	s := &kindScenario{home: filepath.Join(d, "home"), state: filepath.Join(d, "state"), calls: filepath.Join(d, "calls.log"), tmp: filepath.Join(d, "tmp")}
	for _, dir := range []string{s.home, s.state, s.tmp} {
		must(os.MkdirAll(dir, 0o755))
	}
	writeStateFile(s.state+"/ctx", "desktop-linux\n")
	writeStateFile(s.calls, "")
	return s
}

// run runs script with the child environment named in full: no os.Environ, and
// PATH is the fake tools directory then the system directories only, so a
// missing fake cannot reach a real tool on the host.
func (s *kindScenario) run(t *testing.T, h *kindHarness, env []string, script string, args ...string) (string, int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Env = append([]string{
		"HOME=" + s.home, "CALLS=" + s.calls, "STATE=" + s.state, "GT_K8S_POLL_INTERVAL=0",
		"TMPDIR=" + s.tmp, "PATH=" + h.bin + ":/usr/bin:/bin:/usr/sbin:/sbin",
	}, env...)
	cmd.Dir = h.root
	out, err := cmd.CombinedOutput()
	code := exitCode(err)
	if code == -1 {
		t.Fatalf("running %s: %v", script, err)
	}
	return string(out), code, strings.TrimSpace(readFileOr(s.calls, ""))
}

// TestIntegrationKindFakesRecordCalls runs each logging fake through the
// harness's run and asserts every line of the call log: one line per call,
// plus the go-cwd line for go; docker context show, sudo and lsof record none.
func TestIntegrationKindFakesRecordCalls(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	cases := []struct {
		name  string
		cmd   string
		env   []string
		state []string
		want  []string // one prefix per call-log line; nil expects an empty log
	}{
		{name: "docker", cmd: "docker inspect gt-registry", want: []string{"docker inspect gt-registry ["}},
		{name: "docker context use", cmd: "docker context use colima-gt-sbx", want: []string{"docker context use colima-gt-sbx ["}},
		{name: "docker run", cmd: "docker run -d --name gt-registry registry:2", want: []string{"docker run -d --name gt-registry registry:2 ["}},
		{name: "docker context show", cmd: "docker context show"},
		{name: "colima", cmd: "colima status", want: []string{"colima status ["}},
		{name: "sysctl", cmd: "sysctl --system", want: []string{"sysctl --system ["}},
		{name: "kind", cmd: "kind get clusters", want: []string{"kind get clusters ["}},
		{name: "curl", cmd: "curl -o /dev/null https://example.invalid/", want: []string{"curl -o /dev/null https://example.invalid/ ["}},
		{name: "go", cmd: "go version", want: []string{"go version [", "go-cwd=" + h.root}},
		{name: "go run fails", cmd: "go run ./cmd/openshell-providers -g k8s", env: []string{"STUB_GO_FAILS=1"}, want: []string{"go run ./cmd/openshell-providers -g k8s [", "go-cwd=" + h.root}},
		{name: "gt", cmd: "gt version", want: []string{"gt version ["}},
		{name: "kubectl", cmd: "kubectl get nodes", want: []string{"kubectl get nodes ["}},
		{name: "kubectl get nodes -l gt.dev/pool missing layout", cmd: "kubectl get nodes -l gt.dev/pool -o name", state: []string{"no-layout"}, want: []string{"kubectl get nodes -l gt.dev/pool -o name ["}},
		{name: "kubectl get nodes -l gt.dev/pool failing read", cmd: "kubectl get nodes -l gt.dev/pool -o name", state: []string{"kubectl-down"}, want: []string{"kubectl get nodes -l gt.dev/pool -o name ["}},
		{name: "kubectl get configmap gt-bootstrap read fails", cmd: "kubectl -n openshell get configmap gt-bootstrap --ignore-not-found", env: []string{"STUB_BOOTSTRAP_READ_FAILS=1"}, want: []string{"kubectl -n openshell get configmap gt-bootstrap --ignore-not-found ["}},
		{name: "kubectl get secret openshell-client-tls rotates the ca", cmd: "kubectl -n openshell get secret openshell-client-tls -o \"jsonpath={.data['ca\\.crt']}\"", env: []string{"STUB_SECRET_ROTATES=1"}, want: []string{"kubectl -n openshell get secret openshell-client-tls -o jsonpath={.data['ca\\.crt']} ["}},
		{name: "kubectl get statefulset/openshell", cmd: "kubectl -n openshell get statefulset/openshell -o 'jsonpath={.spec.template.spec.containers[*].name}'", want: []string{"kubectl -n openshell get statefulset/openshell -o jsonpath={.spec.template.spec.containers[*].name} ["}},
		{name: "kubectl get deployment agent-sandbox-controller", cmd: "kubectl -n agent-sandbox-system get deployment/agent-sandbox-controller -o 'jsonpath={.spec.template.spec.containers[*].name}'", want: []string{"kubectl -n agent-sandbox-system get deployment/agent-sandbox-controller -o jsonpath={.spec.template.spec.containers[*].name} ["}},
		{name: "kubectl get deployment metrics-server", cmd: "kubectl -n kube-system get deployment metrics-server", want: []string{"kubectl -n kube-system get deployment metrics-server ["}},
		{name: "kubectl patch deployment metrics-server", cmd: "kubectl -n kube-system patch deployment metrics-server -p x", want: []string{"kubectl -n kube-system patch deployment metrics-server -p x ["}},
		{name: "kubectl apply gateway-nodeport fails", cmd: "kubectl apply -f /x/gateway-nodeport.yaml", env: []string{"STUB_NODEPORT_APPLY_FAILS=1"}, want: []string{"kubectl apply -f /x/gateway-nodeport.yaml ["}},
		{name: "helm", cmd: "helm list", want: []string{"helm list ["}},
		{name: "helm list fails from the first call", cmd: "helm list --namespace openshell --deployed", env: []string{"STUB_HELM_LIST_FAILS_FROM=1"}, want: []string{"helm list --namespace openshell --deployed ["}},
		{name: "helm list undeployed release", cmd: "helm list --namespace openshell --deployed", env: []string{"STUB_HELM_FAILED=1"}, state: []string{"helm-release"}, want: []string{"helm list --namespace openshell --deployed ["}},
		{name: "openssl", cmd: "openssl version", want: []string{"openssl version ["}},
		{name: "openshell", cmd: "openshell gateway list", want: []string{"openshell gateway list ["}},
		{name: "openshell gateway info", cmd: "openshell -g k8s gateway info", env: []string{"XDG_CONFIG_HOME=/x"}, want: []string{"openshell -g k8s gateway info ["}},
		{name: "openshell gateway info unhealthy", cmd: "openshell -g k8s gateway info", env: []string{"XDG_CONFIG_HOME=/x", "STUB_INFO_UNHEALTHY=1"}, want: []string{"openshell -g k8s gateway info ["}},
		{name: "openshell gateway info decoy", cmd: "openshell -g k8s gateway info", env: []string{"XDG_CONFIG_HOME=/x", "STUB_INFO_UNHEALTHY=1", "STUB_INFO_DECOY=1"}, want: []string{"openshell -g k8s gateway info ["}},
		{name: "openshell gateway info fails until the limit", cmd: "openshell -g k8s gateway info", env: []string{"XDG_CONFIG_HOME=/x", "STUB_INFO_FAILS=1"}, want: []string{"openshell -g k8s gateway info ["}},
		{name: "openshell town gateway add fails once", cmd: "openshell gateway add https://127.0.0.1:28443 --local --name k8s", env: []string{"STUB_TOWN_ADD_FAIL_ONCE=1"}, want: []string{"openshell gateway add https://127.0.0.1:28443 --local --name k8s ["}},
		{name: "openshell town gateway select fails", cmd: "openshell gateway select docker", env: []string{"STUB_SELECT_FAIL=1"}, want: []string{"openshell gateway select docker ["}},
		{name: "openshell town gateway remove clears the active gateway", cmd: "openshell gateway remove k8s", env: []string{"STUB_TOWN_REMOVE_CLEARS_ACTIVE=1"}, want: []string{"openshell gateway remove k8s ["}},
		{name: "openshell town gateway remove selects a gateway", cmd: "openshell gateway remove k8s", env: []string{"STUB_TOWN_REMOVE_SELECTS=docker"}, want: []string{"openshell gateway remove k8s ["}},
		{name: "openshell town gateway list fails until the limit", cmd: "openshell gateway list", env: []string{"STUB_TOWN_LIST_FAILS=1"}, want: []string{"openshell gateway list ["}},
		{name: "openshell town gateway info fails until the limit", cmd: "openshell -g k8s gateway info", env: []string{"STUB_TOWN_INFO_FAILS=1"}, want: []string{"openshell -g k8s gateway info ["}},
		{name: "sudo", cmd: "sudo true"},
		{name: "lsof", cmd: "lsof -nP -iTCP:1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKindScenario(t)
			for _, name := range tc.state {
				writeStateFile(s.state+"/"+name, "")
			}
			_, _, calls := s.run(t, h, tc.env, "-c", tc.cmd)
			if len(tc.want) == 0 {
				if calls != "" {
					t.Fatalf("%s recorded calls, want none:\n%s", tc.cmd, calls)
				}
				return
			}
			var lines []string
			if calls != "" {
				lines = strings.Split(calls, "\n")
			}
			if len(lines) != len(tc.want) {
				t.Fatalf("%s wrote %d call-log lines, want %d:\n%s", tc.cmd, len(lines), len(tc.want), calls)
			}
			for i, want := range tc.want {
				line := lines[i]
				if strings.HasPrefix(want, "go-cwd=") {
					if line != want {
						t.Errorf("call-log line %d = %q, want %q", i+1, line, want)
					}
					continue
				}
				if !strings.HasPrefix(line, want) {
					t.Errorf("call-log line %d = %q, want prefix %q", i+1, line, want)
				}
				for _, field := range []string{" [DOCKER_HOST=", "KUBECONFIG=", "XDG=", "UMASK="} {
					if !strings.Contains(line, field) {
						t.Errorf("call-log line %d lacks %q: %q", i+1, field, line)
					}
				}
			}
		})
	}
}

// TestIntegrationKindAppendKeepsEveryLine drives appendFile from many goroutines
// at once: a read-modify-write loses lines whenever two writers overlap, and the
// kind fakes log concurrently (for example kubectl create | kubectl apply -f -).
func TestIntegrationKindAppendKeepsEveryLine(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "calls")
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		for g := range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 20 {
					appendFile(path, fmt.Sprintf("line-%02d-%02d\n", g, i))
				}
			}()
		}
		wg.Wait()
	})
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading call log: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	want := make([]string, 0, 1000)
	for g := range 50 {
		for i := range 20 {
			want = append(want, fmt.Sprintf("line-%02d-%02d", g, i))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("call log has %d lines (%d distinct), want %d distinct lines once each", len(got), len(slices.Compact(got)), len(want))
	}
}
