package cmd

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// recordLiveDepsWith is a run's deps over town with fixed readers, so no test
// reaches kubectl or the host.
func recordLiveDepsWith(town string, out *strings.Builder) clusterRecordLiveDeps {
	return clusterRecordLiveDeps{
		findTown: func() (string, error) { return town, nil },
		readLiveObjects: func(context.Context, clusterDriftDeps, string) (liveObjects, error) {
			return liveObjects{daemon: map[string]any{"kind": "Deployment"}}, nil
		},
		liveFlagsFromObjects: func(liveObjects, string, func(string) string, func() (string, error)) (clusterRenderFlags, error) {
			return renderFlagsFixture(), nil
		},
		saveRenderFlags: saveRenderFlags,
		stat:            os.Stat,
		getenv:          func(string) string { return "" },
		home:            func() (string, error) { return "", nil },
		out:             out,
	}
}

// TestTownClusterRecordLiveCmdWrites: the readers' flags become the record at the town's path, printed.
func TestTownClusterRecordLiveCmdWrites(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	want := renderFlagsFixture()
	var out strings.Builder
	var gotNamespace string
	deps := recordLiveDepsWith(town, &out)
	deps.readLiveObjects = func(_ context.Context, _ clusterDriftDeps, namespace string) (liveObjects, error) {
		gotNamespace = namespace
		return liveObjects{daemon: map[string]any{"kind": "Deployment"}}, nil
	}
	if err := runTownClusterRecordLive(context.Background(), deps); err != nil {
		t.Fatalf("runTownClusterRecordLive() error = %v", err)
	}
	path := renderFlagsPathIn(town)
	got, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags(%s) = ok %v, err %v, want the record", path, ok, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recorded flags = %+v, want %+v", got, want)
	}
	if gotNamespace != k8sdaemon.DefaultNamespace {
		t.Errorf("readLiveObjects() namespace = %q, want %q", gotNamespace, k8sdaemon.DefaultNamespace)
	}
	if printed := out.String(); !strings.Contains(printed, path) || !strings.Contains(printed, "run gt town cluster drift to compare") {
		t.Errorf("output = %q, want the path %q and the drift line", printed, path)
	}
}

// TestTownClusterRecordLiveCmdRefuses drives every refusal, one failure per row, no record written.
func TestTownClusterRecordLiveCmdRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		existing bool
		findErr  error
		statErr  error
		readErr  error
		joinErr  error
		saveErr  error
		wantErr  string
	}{
		{name: "the town cannot be found", findErr: errors.New("no town above this directory"), wantErr: "not in a Gas Town workspace"},
		{name: "an existing record without --replace", existing: true, wantErr: "already exist; pass --replace"},
		{name: "an uncheckable record path", statErr: errors.New("permission denied"), wantErr: "checking the recorded render flags"},
		{name: "a live read that fails", readErr: errors.New("kubectl is unreachable"), wantErr: "kubectl is unreachable"},
		{name: "a join that fails", joinErr: errors.New("the daemon object names no image"), wantErr: "the daemon object names no image"},
		{name: "a write that fails", saveErr: errors.New("disk is full"), wantErr: "disk is full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			want := renderFlagsFixture()
			path := renderFlagsPathIn(town)
			var out strings.Builder
			if tc.existing {
				old := renderFlagsFixture()
				old.namespace = "another-namespace"
				if err := saveRenderFlags(path, old); err != nil {
					t.Fatalf("saveRenderFlags(%s): %v", path, err)
				}
			}
			deps := recordLiveDepsWith(town, &out)
			var readCalled bool
			deps.readLiveObjects = func(context.Context, clusterDriftDeps, string) (liveObjects, error) {
				readCalled = true
				return liveObjects{}, tc.readErr
			}
			deps.liveFlagsFromObjects = func(liveObjects, string, func(string) string, func() (string, error)) (clusterRenderFlags, error) {
				return want, tc.joinErr
			}
			if tc.findErr != nil {
				deps.findTown = func() (string, error) { return "", tc.findErr }
			}
			if tc.statErr != nil {
				deps.stat = func(string) (fs.FileInfo, error) { return nil, tc.statErr }
			}
			if tc.saveErr != nil {
				deps.saveRenderFlags = func(string, clusterRenderFlags) error { return tc.saveErr }
			}
			err := runTownClusterRecordLive(context.Background(), deps)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runTownClusterRecordLive() error = %v, want %q", err, tc.wantErr)
			}
			if out.Len() != 0 {
				t.Errorf("a refused run printed %q", out.String())
			}
			if (tc.existing || tc.statErr != nil) && readCalled {
				t.Error("the cluster was read before the record was refused")
			}
			if tc.existing {
				if got, ok, err := loadRenderFlags(path); err != nil || !ok || got.namespace == want.namespace {
					t.Errorf("the refused run rewrote or lost the existing record: ok %v, err %v", ok, err)
				}
				return
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a file exists at %s after a refused run", path)
			}
		})
	}

	t.Run("an existing record with --replace is rewritten", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		path := renderFlagsPathIn(town)
		old := renderFlagsFixture()
		old.namespace = "another-namespace"
		if err := saveRenderFlags(path, old); err != nil {
			t.Fatalf("saveRenderFlags(%s): %v", path, err)
		}
		var out strings.Builder
		deps := recordLiveDepsWith(town, &out)
		deps.replace = true
		want := renderFlagsFixture()
		if err := runTownClusterRecordLive(context.Background(), deps); err != nil {
			t.Fatalf("runTownClusterRecordLive() error = %v", err)
		}
		got, ok, err := loadRenderFlags(path)
		if err != nil || !ok {
			t.Fatalf("loadRenderFlags(%s) = %v, %v", path, ok, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("recorded flags = %+v, want the rewrite %+v", got, want)
		}
	})
}

// TestTownClusterRecordLiveCmdRegistered: the command is under town cluster,
// runnable and visible, and replaces nothing by default.
func TestTownClusterRecordLiveCmdRegistered(t *testing.T) {
	t.Parallel()
	if townClusterRecordLiveCmd.Parent() != townClusterCmd {
		t.Fatal("town cluster record-live is not registered under town cluster")
	}
	if !townClusterRecordLiveCmd.Runnable() || townClusterRecordLiveCmd.Hidden {
		t.Error("town cluster record-live is not a runnable, visible command")
	}
	flag := townClusterRecordLiveCmd.Flags().Lookup("replace")
	if flag == nil {
		t.Fatal("--replace is not defined")
	}
	if flag.DefValue != "false" {
		t.Errorf("--replace default = %q, want false", flag.DefValue)
	}
}
