package beads

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	rbHQ    = `{"prefix":"hq-","path":"."}`
	rbAL    = `{"prefix":"al-","path":"alpha"}`
	rbALset = `{"prefix":"al-","path":"alpha","backend":"tracker"}`
	rbBE    = `{"prefix":"be-","path":"beta"}`
)

// rbTown writes a town's routes.jsonl under a temp dir, one line per route; no lines means no file.
func rbTown(t *testing.T, lines ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".beads")
	if lines == nil {
		return dir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RoutesFileName), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// rbText returns the routes file's bytes, or "" when there is no file.
func rbText(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, RoutesFileName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// rbPush is a push that records each town root it is asked to push and returns err.
func rbPush(pushed *[]string, err error) pushWorkspaceFunc {
	return func(_ context.Context, root string) (string, error) {
		*pushed = append(*pushed, root)
		return "manifest", err
	}
}

// TestSetRouteBackendSetsTracker: the backend lands on its line, the others keep order, the backup holds the old bytes.
func TestSetRouteBackendSetsTracker(t *testing.T) {
	t.Parallel()
	dir := rbTown(t, rbHQ, rbAL, rbBE)
	old := rbText(t, dir)
	var pushed []string
	c, err := setRouteBackend(dir, "al-", BackendTracker, "s1", rbPush(&pushed, nil))
	if err != nil {
		t.Fatalf("setRouteBackend: %v", err)
	}
	if got, want := rbText(t, dir), rbHQ+"\n"+rbALset+"\n"+rbBE+"\n"; got != want {
		t.Errorf("routes.jsonl = %q, want %q", got, want)
	}
	if got, err := os.ReadFile(c.Backup); err != nil || string(got) != old || filepath.Base(c.Backup) != RoutesFileName+".bak-s1" {
		t.Errorf("backup %q = %q, %v; want the old bytes under routes.jsonl.bak-s1", c.Backup, got, err)
	}
	if len(pushed) != 1 || pushed[0] != filepath.Dir(dir) || !c.Changed {
		t.Errorf("pushed %v, changed %v; want the town root once and a change", pushed, c.Changed)
	}
}

// TestSetRouteBackendRemovesTracker: dolt is the default, so its line drops the backend field.
func TestSetRouteBackendRemovesTracker(t *testing.T) {
	t.Parallel()
	dir := rbTown(t, rbHQ, rbALset)
	var pushed []string
	if _, err := setRouteBackend(dir, "al-", BackendDolt, "s1", rbPush(&pushed, nil)); err != nil {
		t.Fatalf("setRouteBackend: %v", err)
	}
	if got, want := rbText(t, dir), rbHQ+"\n"+rbAL+"\n"; got != want {
		t.Errorf("routes.jsonl = %q, want %q", got, want)
	}
}

// TestSetRouteBackendUnchangedWritesNothing: a route already on the backend gets no backup, write or push.
func TestSetRouteBackendUnchangedWritesNothing(t *testing.T) {
	t.Parallel()
	dir := rbTown(t, rbHQ, rbALset)
	old := rbText(t, dir)
	var pushed []string
	c, err := setRouteBackend(dir, "al-", BackendTracker, "s1", rbPush(&pushed, nil))
	_, statErr := os.Stat(filepath.Join(dir, RoutesFileName+".bak-s1"))
	if err != nil || c.Changed || c.Backup != "" || !os.IsNotExist(statErr) || len(pushed) != 0 || rbText(t, dir) != old {
		t.Errorf("change %+v, err %v, pushed %v; want no change, backup, write or push", c, err, pushed)
	}
}

// TestSetRouteBackendRefuses: each refusal names its cause and leaves the file, the backup and the gateway alone.
func TestSetRouteBackendRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, prefix, backend, stamp, want string
		lines                              []string
	}{
		{"unknown prefix", "zz-", BackendTracker, "s1", "on 0 routes", []string{rbHQ, rbAL}},
		{"prefix named twice", "al-", BackendTracker, "s1", "on 2 routes", []string{rbAL, rbAL}},
		{"backend neither", "al-", "sqlite", "s1", `backend must be "tracker" or "dolt"`, []string{rbAL}},
		{"comment line", "al-", BackendTracker, "s1", "line 1", []string{"# routes", rbAL}},
		{"malformed line", "al-", BackendTracker, "s1", "line 2", []string{rbAL, `{"prefix":"be-"}`}},
		{"missing file", "al-", BackendTracker, "s1", "reading routes", nil},
		{"backup dir missing", "al-", BackendTracker, "missing/stamp", "backing up", []string{rbHQ, rbAL}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := rbTown(t, tc.lines...)
			old := rbText(t, dir)
			var pushed []string
			c, err := setRouteBackend(dir, tc.prefix, tc.backend, tc.stamp, rbPush(&pushed, nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %q", err, tc.want)
			}
			if got := rbText(t, dir); got != old || c.Backup != "" || c.Changed || len(pushed) != 0 {
				t.Errorf("file %q, backup %q, pushed %v; want the file unchanged with no backup or push", got, c.Backup, pushed)
			}
		})
	}
}

// TestSetRouteBackendReportsFailedPush: a failed push keeps the new line, and the error names the backup.
func TestSetRouteBackendReportsFailedPush(t *testing.T) {
	t.Parallel()
	dir := rbTown(t, rbHQ, rbAL)
	var pushed []string
	c, err := setRouteBackend(dir, "al-", BackendTracker, "s1", rbPush(&pushed, errors.New("gw:7440 did not answer")))
	if c.Backup == "" || err == nil || !strings.Contains(err.Error(), "was not updated") || !strings.Contains(err.Error(), c.Backup) {
		t.Errorf("err = %v, backup %q; want the gateway not updated and the backup named", err, c.Backup)
	}
	if got, want := rbText(t, dir), rbHQ+"\n"+rbALset+"\n"; got != want {
		t.Errorf("routes.jsonl = %q, want %q", got, want)
	}
}
