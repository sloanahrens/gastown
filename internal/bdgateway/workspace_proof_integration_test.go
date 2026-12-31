//go:build integration

// The workspace proof for docs/design/bd-container.md: a real bd reads a bead
// through a workspace tree laid out the way the gateway's PUT /v1/workspace
// will push one, with the redirect and the Dolt endpoint rewritten into that
// tree, and cooks the town's formula through the same tree, since a push
// carries the formulas a sling needs (gt-c2cghr). The reading is the proof
// test below; the cooking is the proof's cook test. The proof skips unless
// BD_PROOF_BEAD names a bead and the Dolt endpoint is set, so a sandbox starts
// no bd and reaches no network; the env and bd-result tests start child copies
// of this test binary and run it against commands standing in for bd.
//
// Running it. The proof needs a real bd and a Dolt endpoint that holds a bead;
// elsewhere it skips, unless BD_PROOF_REQUIRE says a missing prerequisite must
// fail instead. The overseer sets:
//
//	BD_PROOF_BEAD                a bead id in the endpoint's database, e.g. gt-p02maf
//	BEADS_DOLT_SERVER_HOST       the Dolt endpoint bd reads
//	BEADS_DOLT_SERVER_PORT       the endpoint's port
//	BD_REAL_BIN                  optional: the bd to run; PATH's bd otherwise
//	BD_PROOF_PROJECT_ID          optional: a uuid written into metadata.json, which
//	                             exercises bd's project-id check
//	BD_PROOF_REQUIRE=1           a missing prerequisite fails instead of skipping
//
// and runs, from the repository root:
//
//	go vet -tags integration ./internal/bdgateway
//	BD_PROOF_BEAD=gt-p02maf BEADS_DOLT_SERVER_HOST=<host> \
//	  BEADS_DOLT_SERVER_PORT=<port> BD_PROOF_REQUIRE=1 \
//	  go test -tags integration ./internal/bdgateway -count=1 -v
//
// The integration run takes no -run filter — the build tag selects the tier and
// that tags every test in this package (docs/testing.md) — so a filter that
// matches no name cannot turn the proof into a vacuous pass.

package bdgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// proofTimeout bounds the one bd process the proof starts. bd's first call of
// a process costs under a second on a warm host (the design's latency budget),
// so the proof fails rather than hangs a gate.
const proofTimeout = 2 * time.Minute

// The environments that decide whether the proof runs. BD_PROOF_BEAD names a
// bead the Dolt server already holds; the two BEADS_DOLT_SERVER_* names are
// bd's own endpoint overrides.
const (
	proofBeadEnv     = "BD_PROOF_BEAD"
	proofProjectEnv  = "BD_PROOF_PROJECT_ID"
	proofDoltHostEnv = "BEADS_DOLT_SERVER_HOST"
	proofDoltPortEnv = "BEADS_DOLT_SERVER_PORT"
	proofBdBinEnv    = "BD_REAL_BIN"
	proofRequireEnv  = "BD_PROOF_REQUIRE"
)

// The phrases the skip and error lines carry, one per input the environment
// does not provide: each names the input and where the town provides it
// (gt-al5tjf).
const (
	proofMissingPrefix = "the proof is missing "
	needBead           = proofBeadEnv + " (a bead id the Dolt database holds)"
	needHost           = proofDoltHostEnv + " (the town's Dolt endpoint, which gt dolt status names)"
	needPort           = proofDoltPortEnv + " (the town's Dolt endpoint port)"
	needBd             = "bd (a native bd at the town's schema, on PATH or named by " + proofBdBinEnv + ")"
)

// proofSetup is what the proof resolved from the environment.
type proofSetup struct {
	bdPath    string
	beadID    string
	rig       string // the beads directory name and Dolt database, the bead id's prefix
	prefix    string // the bead id's prefix with its trailing dash
	host      string
	port      string
	projectID string // optional: the Dolt database's project id, kept when set
}

// proofTree is the temp workspace tree writeProofWorkspace laid out.
type proofTree struct {
	root     string // the stand-in for the gateway's /ws
	beadsDir string // the rig's redirect directory, the BEADS_DIR of the run
}

// The formula every proof tree carries. A push carries the town's formulas so a
// sling's cook finds them (gt-c2cghr); the proof lays one out where a push puts
// it and cooks it, so the layout the gateway writes is exercised, not only the
// five files a bd show reads.
const (
	proofFormulaName = "proof-probe"
	proofFormulaBody = `formula = "proof-probe"
version = 1

[[steps]]
id = "probe"
title = "Probe step"
description = "A formula the workspace proof cooks."
`
)

// proofRequired reads BD_PROOF_REQUIRE. An unrecognized value is an error, not
// off: a guard that cannot read its switch must not pass as clean.
func proofRequired(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false", "no":
		return false, nil
	case "1", "true", "yes":
		return true, nil
	default:
		return false, fmt.Errorf("%s %q is not a boolean: set 1 to fail when a prerequisite is missing, or leave it unset to skip", proofRequireEnv, raw)
	}
}

// proofPrereqs resolves the real bd, the Dolt endpoint and the proof bead. A
// non-empty skip names every missing input at once; an error means the
// environment is misconfigured. BD_PROOF_REQUIRE turns a skip into that error.
func proofPrereqs(getenv func(string) string, lookPath func(string) (string, error)) (setup proofSetup, skip string, err error) {
	required, err := proofRequired(getenv(proofRequireEnv))
	if err != nil {
		return proofSetup{}, "", err
	}
	unavailable := func(reason string) (proofSetup, string, error) {
		if required {
			return proofSetup{}, "", fmt.Errorf("%s is set but the proof cannot run: %s", proofRequireEnv, reason)
		}
		return proofSetup{}, reason, nil
	}
	beadID := strings.TrimSpace(getenv(proofBeadEnv))
	prefix, _, ok := strings.Cut(beadID, "-")
	if beadID != "" && (!ok || prefix == "") {
		return proofSetup{}, "", fmt.Errorf("%s %q has no prefix before a dash, so the proof cannot name the gateway workspace", proofBeadEnv, beadID)
	}
	// The prefix becomes a directory name under the temp root, so it must be one
	// path component: a bead id of "../evil-1" would otherwise write the tree
	// outside the tree.
	if prefix == "." || prefix == ".." || strings.ContainsAny(prefix, `/\`) {
		return proofSetup{}, "", fmt.Errorf("%s %q names a prefix that is not a single path component", proofBeadEnv, beadID)
	}
	host := strings.TrimSpace(getenv(proofDoltHostEnv))
	port := strings.TrimSpace(getenv(proofDoltPortEnv))
	bdPath := strings.TrimSpace(getenv(proofBdBinEnv))
	if bdPath == "" {
		if found, lookErr := lookPath("bd"); lookErr == nil {
			bdPath = strings.TrimSpace(found)
		}
	}
	var missing []string
	if beadID == "" {
		missing = append(missing, needBead)
	}
	if host == "" {
		missing = append(missing, needHost)
	}
	if port == "" {
		missing = append(missing, needPort)
	}
	if bdPath == "" {
		missing = append(missing, needBd)
	}
	if len(missing) > 0 {
		return unavailable(proofMissingPrefix + strings.Join(missing, ", ") + "; docs/testing.md names the command that runs the proof")
	}
	return proofSetup{
		bdPath:    bdPath,
		beadID:    beadID,
		rig:       prefix,
		prefix:    prefix + "-",
		host:      host,
		port:      port,
		projectID: strings.TrimSpace(getenv(proofProjectEnv)),
	}, "", nil
}

// writeProofWorkspace lays out the tree the gateway's PUT /v1/workspace will
// push: the town's routes.jsonl and formula, the rig's redirect, the rig's
// workspace files, and the formula copy the builder puts beside the rig, with
// every absolute path pointing into root rather than the host.
func writeProofWorkspace(t *testing.T, root string, s proofSetup) proofTree {
	t.Helper()
	rigDir := filepath.Join(root, s.rig)
	beadsDir := filepath.Join(rigDir, ".beads")
	workspace := filepath.Join(rigDir, "mayor", "rig", ".beads")
	townBeads := filepath.Join(root, ".beads")
	for _, dir := range []string{townBeads, beadsDir, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}

	metadata, err := json.Marshal(struct {
		Database       string `json:"database"`
		Backend        string `json:"backend"`
		DoltMode       string `json:"dolt_mode"`
		DoltDatabase   string `json:"dolt_database"`
		DoltServerHost string `json:"dolt_server_host"`
		ProjectID      string `json:"project_id,omitempty"`
	}{
		Database:       "dolt",
		Backend:        "dolt",
		DoltMode:       "server",
		DoltDatabase:   s.rig,
		DoltServerHost: s.host,
		ProjectID:      s.projectID,
	})
	if err != nil {
		t.Fatalf("encoding metadata.json: %v", err)
	}

	routes := []struct {
		Path   string `json:"path"`
		Prefix string `json:"prefix"`
	}{
		{Path: ".", Prefix: "hq-"},
		{Path: filepath.ToSlash(filepath.Join(s.rig, "mayor", "rig")), Prefix: s.prefix},
	}
	var routeLines strings.Builder
	for _, route := range routes {
		line, err := json.Marshal(route)
		if err != nil {
			t.Fatalf("encoding routes.jsonl: %v", err)
		}
		routeLines.Write(line)
		routeLines.WriteByte('\n')
	}

	write(filepath.Join(townBeads, "routes.jsonl"), routeLines.String())
	write(filepath.Join(beadsDir, "redirect"), workspace+"\n")
	write(filepath.Join(workspace, "metadata.json"), string(metadata)+"\n")
	write(filepath.Join(workspace, "config.yaml"), fmt.Sprintf("issue-prefix: %q\n", s.prefix))
	write(filepath.Join(workspace, "dolt-server.port"), s.port)
	// The formula a push carries: under the town's beads, where a cook finds it
	// through the workspace root, and the copy the builder writes beside the
	// rig's redirect.
	for _, dir := range []string{
		filepath.Join(townBeads, formulaDirName),
		filepath.Join(beadsDir, formulaDirName),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
		write(filepath.Join(dir, proofFormulaName+formulaSuffix), proofFormulaBody)
	}
	return proofTree{root: root, beadsDir: beadsDir}
}

// TestIntegrationWorkspaceProof is the workspace proof: the gateway owns a temp
// workspace tree, and a real bd reads BD_PROOF_BEAD through it. The overseer
// runs it on the host with BD_PROOF_BEAD set to a bead in the endpoint's Dolt
// server; anywhere else it skips.
func TestIntegrationWorkspaceProof(t *testing.T) {
	setup, skip, err := proofPrereqs(os.Getenv, exec.LookPath)
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
	tree := writeProofWorkspace(t, t.TempDir(), setup)

	ctx, cancel := context.WithTimeout(t.Context(), proofTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, setup.bdPath, "show", setup.beadID)
	cmd.Dir = tree.root
	cmd.Env = append(os.Environ(),
		"BEADS_DIR="+tree.beadsDir,
		proofDoltHostEnv+"="+setup.host,
		proofDoltPortEnv+"="+setup.port,
	)
	out, runErr := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("bd show %s did not finish within %s", setup.beadID, proofTimeout)
	}
	if runErr != nil {
		t.Fatalf("bd show %s against the gateway workspace failed: %v\nbd output:\n%s", setup.beadID, runErr, out)
	}
	if !strings.Contains(string(out), setup.beadID) {
		t.Fatalf("bd show %s did not name the bead in its output:\n%s", setup.beadID, out)
	}
}

// TestIntegrationWorkspaceProofCook is the new layout's own proof: a real bd
// cooks the town's formula through the tree a push lays out. A sling's cook
// carries the route target's own .beads as BEADS_DIR, which a push holds no
// formulas under, and names the workspace root as GT_TOWN_ROOT, where it does
// (gt-c2cghr, gt-x49njj). It skips with the proof's prerequisites, and the
// overseer's host run exercises it when BD_PROOF_BEAD and the Dolt endpoint are
// set.
func TestIntegrationWorkspaceProofCook(t *testing.T) {
	setup, skip, err := proofPrereqs(os.Getenv, exec.LookPath)
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
	tree := writeProofWorkspace(t, t.TempDir(), setup)
	workdir := filepath.Join(tree.root, setup.rig, "mayor", "rig")

	ctx, cancel := context.WithTimeout(t.Context(), proofTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, setup.bdPath, "cook", proofFormulaName)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(),
		"BEADS_DIR="+filepath.Join(workdir, ".beads"),
		"GT_TOWN_ROOT="+tree.root,
		proofDoltHostEnv+"="+setup.host,
		proofDoltPortEnv+"="+setup.port,
	)
	out, runErr := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("bd cook %s did not finish within %s", proofFormulaName, proofTimeout)
	}
	if runErr != nil {
		t.Fatalf("bd cook %s against the gateway workspace failed: %v\nbd output:\n%s", proofFormulaName, runErr, out)
	}
	if !strings.Contains(string(out), proofFormulaName) {
		t.Fatalf("bd cook %s did not name the formula in its output:\n%s", proofFormulaName, out)
	}
}

// runProofChild runs TestIntegrationWorkspaceProof in a child test binary with
// only env, and returns its combined output. Each case builds its whole
// environment, so the proof's real os.Getenv and exec.LookPath wiring decides
// the branch.
func runProofChild(t *testing.T, env []string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), proofTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIntegrationWorkspaceProof$", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the child proof did not finish within %s:\n%s", proofTimeout, out)
	}
	return out, err
}

// TestIntegrationWorkspaceProofEnvBranches drives the proof's own skip and
// failure branches: each case re-runs TestIntegrationWorkspaceProof in a child
// process with only the listed environment, so it exercises the real os.Getenv
// and exec.LookPath wiring rather than a copy of it.
func TestIntegrationWorkspaceProofEnvBranches(t *testing.T) {
	const noPath = "PATH=/nonexistent"
	const requireOn = proofRequireEnv + "=1"
	cases := []struct {
		name     string
		env      []string
		wantText string
		wantFail bool
	}{
		{
			name:     "no bead",
			env:      []string{proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: needBead + ", " + needBd,
		},
		{
			name:     "no endpoint",
			env:      []string{proofBeadEnv + "=gt-probe-1", proofDoltHostEnv + "=dolt.test", noPath},
			wantText: needPort + ", " + needBd,
		},
		{
			name:     "no bd",
			env:      []string{proofBeadEnv + "=gt-probe-1", proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: needBd,
		},
		{
			name:     "bead id without a prefix",
			env:      []string{proofBeadEnv + "=probe1", proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: "has no prefix before a dash",
			wantFail: true,
		},
		{
			name:     "bead id prefix escapes the temp tree",
			env:      []string{proofBeadEnv + "=../evil-1", proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: "is not a single path component",
			wantFail: true,
		},
		{
			name:     "required run with no bead",
			env:      []string{requireOn, proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: proofRequireEnv + " is set but the proof cannot run: " + proofMissingPrefix + needBead + ", " + needBd,
			wantFail: true,
		},
		{
			name:     "required run with no bd",
			env:      []string{requireOn, proofBeadEnv + "=gt-probe-1", proofDoltHostEnv + "=dolt.test", proofDoltPortEnv + "=3307", noPath},
			wantText: proofRequireEnv + " is set but the proof cannot run: " + proofMissingPrefix + needBd,
			wantFail: true,
		},
		{
			name:     "required run with an unreadable value",
			env:      []string{proofRequireEnv + "=maybe", noPath},
			wantText: "is not a boolean",
			wantFail: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runProofChild(t, tc.env)
			if tc.wantFail {
				if err == nil {
					t.Fatalf("the child proof exited 0, want a failure:\n%s", out)
				}
			} else if err != nil {
				t.Fatalf("the child proof exited %v, want a skip:\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.wantText) {
				t.Fatalf("the child proof's output does not contain %q:\n%s", tc.wantText, out)
			}
		})
	}
}

// TestIntegrationProofPrereqs drives proofPrereqs through a fake getenv and a
// lookPath that never finds bd, so it runs with no bd, Dolt or child process.
// Each row asserts the one skip line names every input it leaves out, and the
// row that sets them all gets no skip.
func TestIntegrationProofPrereqs(t *testing.T) {
	notFound := func(string) (string, error) { return "", errors.New("bd not found") }
	cases := []struct {
		name    string
		env     map[string]string
		missing []string // nil when the row sets every input
	}{
		{name: "nothing set", missing: []string{proofBeadEnv, proofDoltHostEnv, proofDoltPortEnv, proofBdBinEnv}},
		{name: "only the bead set", env: map[string]string{proofBeadEnv: "gt-probe-1"}, missing: []string{proofDoltHostEnv, proofDoltPortEnv, proofBdBinEnv}},
		{name: "bead and endpoint set, no bd", env: map[string]string{proofBeadEnv: "gt-probe-1", proofDoltHostEnv: "dolt.test", proofDoltPortEnv: "3307"}, missing: []string{proofBdBinEnv}},
		{name: "all set", env: map[string]string{proofBeadEnv: "gt-probe-1", proofDoltHostEnv: "dolt.test", proofDoltPortEnv: "3307", proofBdBinEnv: "/fake/bd"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, skip, err := proofPrereqs(func(key string) string { return tc.env[key] }, notFound)
			if err != nil || (skip == "") != (tc.missing == nil) {
				t.Fatalf("proofPrereqs skip = %q, err = %v, want a skip: %v", skip, err, tc.missing != nil)
			}
			for _, name := range tc.missing {
				if !strings.Contains(skip, name) {
					t.Errorf("%q does not name %s", skip, name)
				}
			}
		})
	}
}

// TestIntegrationWorkspaceProofBdResult drives the proof's verdict on what bd
// returns: a command naming the bead passes, one exiting nonzero fails, and one
// exiting 0 without the bead id fails. Coreutils commands stand in for bd, so
// the proof runs its real exec and assertions without a Dolt endpoint.
func TestIntegrationWorkspaceProofBdResult(t *testing.T) {
	cases := []struct {
		name     string
		command  string // the command the proof runs in bd's place
		wantFail bool
		wantText string
	}{
		{name: "bd names the bead", command: "echo", wantText: "--- PASS: TestIntegrationWorkspaceProof"},
		// ls fails on the two path arguments and names the bead in its error, so
		// only the exit-status check can reject this run.
		{name: "bd exits nonzero", command: "ls", wantFail: true, wantText: "against the gateway workspace failed"},
		{name: "bd omits the bead id", command: "true", wantFail: true, wantText: "did not name the bead"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, lookErr := exec.LookPath(tc.command)
			if lookErr != nil {
				t.Fatalf("%s is not on PATH, so it cannot stand in for bd: %v", tc.command, lookErr)
			}
			out, err := runProofChild(t, []string{
				proofRequireEnv + "=1",
				proofBeadEnv + "=gt-probe-1",
				proofDoltHostEnv + "=dolt.gateway.test",
				proofDoltPortEnv + "=3307",
				proofBdBinEnv + "=" + bin,
				"PATH=/nonexistent",
			})
			if tc.wantFail {
				if err == nil {
					t.Fatalf("the child proof exited 0, want a failure:\n%s", out)
				}
			} else if err != nil {
				t.Fatalf("the child proof exited %v, want a pass:\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.wantText) {
				t.Fatalf("the child proof's output does not contain %q:\n%s", tc.wantText, out)
			}
		})
	}
}

// TestIntegrationWorkspaceProofLayout checks the tree the proof runs against:
// the layout a workspace push is built from (the town's routes.jsonl, the rig's
// redirect, metadata.json, config.yaml and dolt-server.port), with the redirect
// and metadata pointing into the tree rather than the host, and the town's
// formula where a push puts it (under the town's beads, and beside the rig's
// redirect). It needs no bd and no endpoint.
func TestIntegrationWorkspaceProofLayout(t *testing.T) {
	setup := proofSetup{
		beadID: "gt-probe-1",
		rig:    "gt",
		prefix: "gt-",
		host:   "dolt.gateway.test",
		port:   "3307",
	}
	tree := writeProofWorkspace(t, t.TempDir(), setup)
	workspace := filepath.Join(tree.root, "gt", "mayor", "rig", ".beads")

	redirect, err := os.ReadFile(filepath.Join(tree.beadsDir, "redirect"))
	if err != nil {
		t.Fatalf("reading redirect: %v", err)
	}
	if want := workspace + "\n"; string(redirect) != want {
		t.Errorf("redirect = %q, want %q", redirect, want)
	}
	if !filepath.IsAbs(strings.TrimSpace(string(redirect))) {
		t.Errorf("redirect %q is not absolute; the gateway rewrites it into its own root", redirect)
	}

	metadata, err := os.ReadFile(filepath.Join(workspace, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata.json: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metadata, &meta); err != nil {
		t.Fatalf("parsing metadata.json: %v", err)
	}
	wantFields := map[string]string{
		"database":         "dolt",
		"backend":          "dolt",
		"dolt_mode":        "server",
		"dolt_database":    "gt",
		"dolt_server_host": "dolt.gateway.test",
	}
	for key, want := range wantFields {
		if meta[key] != want {
			t.Errorf("metadata.json %s = %v, want %q", key, meta[key], want)
		}
	}
	if _, ok := meta["project_id"]; ok {
		t.Errorf("metadata.json names a project_id the temp tree was never given: %v", meta["project_id"])
	}

	port, err := os.ReadFile(filepath.Join(workspace, "dolt-server.port"))
	if err != nil {
		t.Fatalf("reading dolt-server.port: %v", err)
	}
	if string(port) != "3307" {
		t.Errorf("dolt-server.port = %q, want %q", port, "3307")
	}

	config, err := os.ReadFile(filepath.Join(workspace, "config.yaml"))
	if err != nil {
		t.Fatalf("reading config.yaml: %v", err)
	}
	if !strings.Contains(string(config), `issue-prefix: "gt-"`) {
		t.Errorf("config.yaml does not carry the workspace prefix:\n%s", config)
	}

	routes, err := os.ReadFile(filepath.Join(tree.root, ".beads", "routes.jsonl"))
	if err != nil {
		t.Fatalf("reading routes.jsonl: %v", err)
	}
	for _, want := range []string{`{"path":".","prefix":"hq-"}`, `{"path":"gt/mayor/rig","prefix":"gt-"}`} {
		if !strings.Contains(string(routes), want) {
			t.Errorf("routes.jsonl does not contain %s:\n%s", want, routes)
		}
	}

	for _, dir := range []string{
		filepath.Join(tree.root, ".beads", formulaDirName),
		filepath.Join(tree.beadsDir, formulaDirName),
	} {
		got, err := os.ReadFile(filepath.Join(dir, proofFormulaName+formulaSuffix))
		if err != nil {
			t.Fatalf("reading the formula a push carries in %s: %v", dir, err)
		}
		if string(got) != proofFormulaBody {
			t.Errorf("%s carries %q, want the probe formula", dir, got)
		}
	}
}

// TestIntegrationSQLRefusalRunsRealBd is the sql rule at the integration tier:
// the gateway's own handler, policy and executor run a real bd against the
// proof workspace, so a write statement is refused with 403 before bd starts
// and the handshake's schema-level read is served by bd itself. It skips with
// the workspace proof's prerequisites, and the overseer's host run exercises it
// when BD_PROOF_BEAD and the Dolt endpoint are set.
func TestIntegrationSQLRefusalRunsRealBd(t *testing.T) {
	setup, skip, err := proofPrereqs(os.Getenv, exec.LookPath)
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
	tree := writeProofWorkspace(t, t.TempDir(), setup)
	executor, err := New(Options{
		Binary:        setup.bdPath,
		WorkspaceRoot: tree.root,
		Home:          t.TempDir(),
		Path:          "/usr/local/bin:/usr/bin:/bin",
		DoltHost:      setup.host,
		DoltPort:      setup.port,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	log, calls := newCapturingCallLog(t)
	g, err := NewGateway(GatewayOptions{
		Auth:       testAuthenticator(t),
		Policy:     loadDeployPolicy(t),
		Workspaces: mustStore(t),
		Log:        log,
		Runner:     executor,
		Caps:       executor,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	if code := postExec(t, g, testDaemonToken, Request{Argv: []string{"sql", "DELETE FROM issues"}, Rig: setup.rig}); code != http.StatusForbidden {
		t.Fatalf("write sql through the gateway = %d, want 403", code)
	}
	argv, err := beadsql.SchemaLevel().BdArgs("--json")
	if err != nil {
		t.Fatalf("beadsql.SchemaLevel().BdArgs: %v", err)
	}
	if code := postExec(t, g, testDaemonToken, Request{Argv: argv, Rig: setup.rig}); code != http.StatusOK {
		t.Fatalf("schema-level read through the gateway = %d, want 200", code)
	}
	// The refused write leaves its refused line before the read's line, and bd's
	// own exit status says the real schema level was read; a start failure
	// writes an error frame the 200 alone would not tell apart.
	entries := calls()
	if len(entries) != 2 {
		t.Fatalf("the call log holds %d calls, want the refused write and the read", len(entries))
	}
	if e := entries[0]; e.Refusal != codeSQLNotReadOnly || e.ExitCode != ExitRefused {
		t.Fatalf("refused write logged refusal %q exit %d, want sql-not-read-only exit %d", e.Refusal, e.ExitCode, ExitRefused)
	}
	if e := entries[1]; e.Verb != "sql" || e.ExitCode != 0 || e.Refusal != "" {
		t.Fatalf("schema-level read logged verb %q exit %d refusal %q, want sql exit 0 with no refusal", e.Verb, e.ExitCode, e.Refusal)
	}
}

// TestIntegrationWorkspaceProofLayoutProjectID checks that a project id given
// to the proof reaches metadata.json, because bd refuses a workspace whose
// project id differs from the database's.
func TestIntegrationWorkspaceProofLayoutProjectID(t *testing.T) {
	const id = "8f550f3e-d9e1-452f-bb70-6a991fdb8fdb"
	setup := proofSetup{
		beadID:    "hq-probe-1",
		rig:       "hq",
		prefix:    "hq-",
		host:      "dolt.gateway.test",
		port:      "3307",
		projectID: id,
	}
	tree := writeProofWorkspace(t, t.TempDir(), setup)
	metadata, err := os.ReadFile(filepath.Join(tree.root, "hq", "mayor", "rig", ".beads", "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata.json: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metadata, &meta); err != nil {
		t.Fatalf("parsing metadata.json: %v", err)
	}
	if meta["project_id"] != id {
		t.Errorf("metadata.json project_id = %v, want %q", meta["project_id"], id)
	}
}
