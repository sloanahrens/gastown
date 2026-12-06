package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/taskmap"
	"github.com/steveyegge/gastown/internal/update"
)

const clusterPreflightDeployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: gt\n  namespace: gt-restore\nspec:\n  template:\n    spec:\n      volumes: [{name: a, secret: {secretName: gt-secret}}, {name: b, secret: {secretName: gt-tls}}]\n"
const clusterPreflightService = "apiVersion: v1\nkind: Service\nmetadata:\n  name: gt\n  namespace: gt-restore\n"

// clusterPreflightFiles writes the named files into a test directory and returns it.
func clusterPreflightFiles(files map[string]string) func(t *testing.T, dir string) string {
	return func(t *testing.T, dir string) string {
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatalf("writing the rendered file %s: %v", name, err)
			}
		}
		return dir
	}
}

// TestClusterPreflightRenderedMountedSecrets: a Deployment's two mounted Secrets
// come back in its namespace, and the Service beside it adds none.
func TestClusterPreflightRenderedMountedSecrets(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment, "service.yaml": clusterPreflightService})(t, t.TempDir())
	got, err := renderedMountedSecrets(dir)
	if err != nil {
		t.Fatalf("renderedMountedSecrets = %v, want the two Secrets the Deployment mounts", err)
	}
	want := []planMountedSecret{{namespace: "gt-restore", name: "gt-secret"}, {namespace: "gt-restore", name: "gt-tls"}}
	if !slices.Equal(got, want) {
		t.Fatalf("renderedMountedSecrets = %v, want %v", got, want)
	}
}

// TestClusterPreflightRenderedMountedSecretsNone: a Deployment mounting no Secret
// returns an empty list and no error.
func TestClusterPreflightRenderedMountedSecretsNone(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: Deployment\nmetadata:\n  namespace: gt-restore\nspec:\n  template:\n    spec: {}\n"})(t, t.TempDir())
	if got, err := renderedMountedSecrets(dir); err != nil || len(got) != 0 {
		t.Fatalf("renderedMountedSecrets = %v, %v, want an empty list and no error", got, err)
	}
}

// TestClusterPreflightRenderedMountedSecretsNames: a .yml Deployment is read like a
// .yaml one; a subdirectory, or a file with another extension, is refused by name.
func TestClusterPreflightRenderedMountedSecretsNames(t *testing.T) {
	t.Parallel()
	mounted := []planMountedSecret{{namespace: "gt-restore", name: "gt-secret"}, {namespace: "gt-restore", name: "gt-tls"}}
	cases := []struct {
		name   string
		files  map[string]string
		dirs   []string
		want   []planMountedSecret
		refuse string
	}{
		{"a .yml Deployment", map[string]string{"deployment.yml": clusterPreflightDeployment}, nil, mounted, ""},
		{"a subdirectory", map[string]string{"deployment.yaml": clusterPreflightDeployment}, []string{"nested"}, nil, "nested"},
		{"a file with another extension", map[string]string{"deployment.yaml": clusterPreflightDeployment, "deployment.json": clusterPreflightDeployment}, nil, nil, "deployment.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := clusterPreflightFiles(tc.files)(t, t.TempDir())
			for _, sub := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, sub), 0o755); err != nil {
					t.Fatalf("making the subdirectory %s: %v", sub, err)
				}
			}
			got, err := renderedMountedSecrets(dir)
			if tc.refuse != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refuse) {
					t.Fatalf("renderedMountedSecrets = %v, want a refusal naming %q", err, tc.refuse)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("renderedMountedSecrets = %v, %v, want %v and no error", got, err, tc.want)
			}
		})
	}
}

// TestClusterPreflightRenderedMountedSecretsRefuses: each directory, file or
// document that cannot be read, and a directory with no Deployment, is an error.
func TestClusterPreflightRenderedMountedSecretsRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, want string
		setup      func(t *testing.T, dir string) string
	}{
		{"an unreadable directory", "cannot read the rendered directory", func(t *testing.T, dir string) string { return filepath.Join(dir, "missing") }},
		{"an unreadable file", "cannot read the rendered file", func(t *testing.T, dir string) string {
			if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "deployment.yaml")); err != nil {
				t.Fatalf("linking the unreadable file: %v", err)
			}
			return dir
		}},
		{"an unparsable document", "cannot parse its document", clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: [\n"})},
		{"a second document that does not parse", "cannot parse its second document", clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment + "---\nkind: [\n"})},
		{"two documents in one file", "holds more than one document", clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment + "---\n" + clusterPreflightService})},
		{"no Deployment", "holds no Deployment document", clusterPreflightFiles(map[string]string{"service.yaml": clusterPreflightService})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.setup(t, t.TempDir())
			if _, err := renderedMountedSecrets(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("renderedMountedSecrets = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

const clusterPreflightOne = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: gt\n  namespace: ns-one\nspec:\n  template:\n    spec:\n      volumes: [{name: a, secret: {secretName: absent-one}}, {name: b, secret: {secretName: present-one}}]\n"
const clusterPreflightTwo = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: gt\n  namespace: ns-two\nspec:\n  template:\n    spec:\n      volumes: [{name: a, secret: {secretName: absent-two}}]\n"

// clusterPreflightKubectl answers a Secret get from held, with a NotFound failure
// for the rest, recording each call's arguments in calls.
func clusterPreflightKubectl(held map[string]bool, calls *[][]string) update.RunFunc {
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if calls != nil {
			*calls = append(*calls, append([]string{name}, args...))
		}
		secret := args[len(args)-1]
		if !held[secret] {
			return fmt.Sprintf("Error from server (NotFound): secrets %q not found\n", secret), 1, nil
		}
		return "NAME  TYPE  DATA  AGE\n" + secret + "  Opaque  1  1d\n", 0, nil
	}
}

// TestClusterPreflightCheckRenderedSecrets: two namespaces, each mounting an
// absent Secret, write both missing lines and return an error, and a present
// Secret writes present.
func TestClusterPreflightCheckRenderedSecrets(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne, "two.yaml": clusterPreflightTwo})(t, t.TempDir())
	var out strings.Builder
	err := checkRenderedSecrets(context.Background(), clusterPreflightKubectl(map[string]bool{"present-one": true}, nil), "ctx-one", dir, &out)
	if err == nil {
		t.Fatal("checkRenderedSecrets = nil, want an error naming the two absent Secrets")
	}
	for _, want := range []string{"missing ns-one/absent-one", "present ns-one/present-one", "missing ns-two/absent-two"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("checkRenderedSecrets wrote %q, want a line %q", out.String(), want)
		}
	}
	for _, want := range []string{"ns-one/absent-one", "ns-two/absent-two"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("checkRenderedSecrets = %v, want the error to name %q", err, want)
		}
	}
}

// TestClusterPreflightCheckRenderedSecretsCount: one present and one missing
// Secret end the output with the count of volume-mounted Secrets checked.
func TestClusterPreflightCheckRenderedSecretsCount(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne})(t, t.TempDir())
	var out strings.Builder
	err := checkRenderedSecrets(context.Background(), clusterPreflightKubectl(map[string]bool{"present-one": true}, nil), "ctx-name", dir, &out)
	const want = "checked 2 volume-mounted Secrets of Deployments"
	if got := strings.TrimSpace(out.String()); !strings.HasSuffix(got, want) {
		t.Fatalf("checkRenderedSecrets = %v and wrote %q, want it to end with %q", err, got, want)
	}
}

// TestClusterPreflightCheckRenderedSecretsNone: a render with no mounted Secret
// writes `no mounted Secrets` and returns nil.
func TestClusterPreflightCheckRenderedSecretsNone(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: Deployment\nmetadata:\n  namespace: gt-restore\nspec:\n  template:\n    spec: {}\n"})(t, t.TempDir())
	var out strings.Builder
	if err := checkRenderedSecrets(context.Background(), clusterPreflightKubectl(nil, nil), "ctx-name", dir, &out); err != nil {
		t.Fatalf("checkRenderedSecrets with no mounted Secret = %v, want nil", err)
	}
	if !strings.Contains(out.String(), "no mounted Secrets") {
		t.Fatalf("checkRenderedSecrets wrote %q, want `no mounted Secrets`", out.String())
	}
}

// TestClusterPreflightCheckRenderedSecretsArgs: the runner receives the context
// name and the Deployment's namespace, and no output flag.
func TestClusterPreflightCheckRenderedSecretsArgs(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne})(t, t.TempDir())
	var calls [][]string
	var out strings.Builder
	if err := checkRenderedSecrets(context.Background(), clusterPreflightKubectl(map[string]bool{"absent-one": true, "present-one": true}, &calls), "ctx-name", dir, &out); err != nil {
		t.Fatalf("checkRenderedSecrets = %v, want both present Secrets checked", err)
	}
	if len(calls) != 2 {
		t.Fatalf("the fake runner received %d calls, want one per Secret", len(calls))
	}
	for _, call := range calls {
		if !slices.Contains(call, "--context") || !slices.Contains(call, "ctx-name") || !slices.Contains(call, "-n") || !slices.Contains(call, "ns-one") {
			t.Fatalf("the runner received %v, want the context name and the Deployment namespace", call)
		}
		if slices.Contains(call, "-o") || slices.Contains(call, "--output") {
			t.Fatalf("the runner received %v, want no output flag", call)
		}
	}
}

// TestClusterPreflightCheckRenderedSecretsRefuses: a directory that cannot be
// read, a preflight that failed, and a write that fails each return an error and
// write no missing line.
func TestClusterPreflightCheckRenderedSecretsRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		dir  func(*testing.T) string
		kube func() update.RunFunc
		w    func() io.Writer
	}{
		{"a directory that cannot be read", func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing") }, func() update.RunFunc { return clusterPreflightKubectl(nil, nil) }, nil},
		{"a preflight that failed", func(t *testing.T) string {
			return clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne})(t, t.TempDir())
		}, func() update.RunFunc {
			return func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 0, errors.New("the Secret read failed")
			}
		}, nil},
		{"a write that failed", func(t *testing.T) string {
			return clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne})(t, t.TempDir())
		}, func() update.RunFunc {
			return clusterPreflightKubectl(map[string]bool{"absent-one": true, "present-one": true}, nil)
		}, func() io.Writer { return failingWriter{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			var writer io.Writer = &out
			if tc.w != nil {
				writer = tc.w()
			}
			if err := checkRenderedSecrets(context.Background(), tc.kube(), "ctx-name", tc.dir(t), writer); err == nil {
				t.Fatalf("checkRenderedSecrets = nil, want an error for %s", tc.name)
			}
			if strings.Contains(out.String(), "missing") {
				t.Fatalf("checkRenderedSecrets wrote %q, want no missing line", out.String())
			}
		})
	}
}

// TestClusterPreflightCheckRenderedSecretsNoCountOnError: a preflight that
// fails returns its error and writes no checked line.
func TestClusterPreflightCheckRenderedSecretsNoCountOnError(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"one.yaml": clusterPreflightOne})(t, t.TempDir())
	kube := func(context.Context, string, []string, string, ...string) (string, int, error) {
		return "", 0, errors.New("the Secret read failed")
	}
	var out strings.Builder
	if err := checkRenderedSecrets(context.Background(), kube, "ctx-name", dir, &out); err == nil {
		t.Fatal("checkRenderedSecrets = nil, want the read failure")
	}
	if strings.Contains(out.String(), "checked") {
		t.Fatalf("checkRenderedSecrets wrote %q, want no checked line", out.String())
	}
}

// TestClusterPreflightCommandName: named preflight, registered, both flags required.
func TestClusterPreflightCommandName(t *testing.T) {
	t.Parallel()
	cmd := newTownClusterPreflightCmd()
	if cmd.Name() != "preflight" {
		t.Fatalf("Name() = %q, want preflight", cmd.Name())
	}
	if !slices.ContainsFunc(townClusterCmd.Commands(), func(c *cobra.Command) bool { return c.Name() == "preflight" }) {
		t.Fatal("townClusterCmd holds no preflight subcommand, want it registered")
	}
	for _, flag := range []string{"render", "kube-context"} {
		f := cmd.Flags().Lookup(flag)
		if f == nil || !slices.Equal(f.Annotations[cobra.BashCompOneRequiredFlag], []string{"true"}) {
			t.Errorf("--%s is not marked required", flag)
		}
	}
}

// TestClusterPreflightCommandArgs: Args refuses a positional argument.
func TestClusterPreflightCommandArgs(t *testing.T) {
	t.Parallel()
	cmd := newTownClusterPreflightCmd()
	if err := cmd.Args(cmd, []string{"extra"}); err == nil {
		t.Fatal("Args([extra]) = nil, want a refusal of the positional argument")
	}
}

// TestClusterPreflightTaskmapEntry: the task map places the command in group host.
func TestClusterPreflightTaskmapEntry(t *testing.T) {
	t.Parallel()
	if e, ok := taskmap.Lookup("town cluster preflight"); !ok || e.Group != "host" {
		t.Fatalf("taskmap.Lookup(town cluster preflight) = %+v, %v; want group host", e, ok)
	}
}
