package cmd

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
)

// TestPlanRunnerFilesOrder: the gate runner's four objects come first, then the aux
// runner's, each named from 90 up. An aux-first function fails here.
func TestPlanRunnerFilesOrder(t *testing.T) {
	t.Parallel()
	files, err := planRunnerFiles(forgejorunner.Build, forgejorunner.YAML)
	if err != nil {
		t.Fatalf("planRunnerFiles: %v", err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Name)
	}
	want := []string{
		"90-forgejo-runner-config.yaml",
		"91-forgejo-runner-dind.yaml",
		"92-forgejo-runner-data.yaml",
		"93-forgejo-runner.yaml",
		"94-forgejo-runner-aux-config.yaml",
		"95-forgejo-runner-aux-dind.yaml",
		"96-forgejo-runner-aux-data.yaml",
		"97-forgejo-runner-aux.yaml",
	}
	if !slices.Equal(got, want) {
		t.Errorf("planRunnerFiles named %q, want %q", got, want)
	}
}

// TestPlanRunnerFilesRefusals: a values, build or encode failure returns no files and
// an error naming the runner it failed on.
func TestPlanRunnerFilesRefusals(t *testing.T) {
	t.Parallel()
	failValues := func() (forgejorunner.Values, error) { return forgejorunner.Values{}, errors.New("values unreadable") }
	failBuild := func(forgejorunner.Values) (forgejorunner.Manifests, error) {
		return forgejorunner.Manifests{}, errors.New("build broke")
	}
	for _, tc := range []struct {
		name    string
		gate    func() (forgejorunner.Values, error)
		build   func(forgejorunner.Values) (forgejorunner.Manifests, error)
		encode  func(io.Writer, any) error
		wantErr string
	}{
		{"gate values", failValues, forgejorunner.Build, forgejorunner.YAML, "reading the gate runner's values"},
		{"gate build", forgejorunner.ControlValues, failBuild, forgejorunner.YAML, "rendering the gate runner"},
		{"aux encode", forgejorunner.ControlValues, forgejorunner.Build, failOnCall(5), "encoding the aux runner's configmap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files, err := planRunnerFilesFrom(tc.gate, forgejorunner.AuxValues, tc.build, tc.encode)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to name %q", err, tc.wantErr)
			}
			if files != nil {
				t.Errorf("returned %d files with the error, want none", len(files))
			}
		})
	}
}
