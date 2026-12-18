package cmd

import (
	"bytes"
	"fmt"
	"io"

	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
)

// planRunnerFile is one runner object in the plan: Name is its file name and Body
// its encoded manifest.
type planRunnerFile struct {
	Name string
	Body []byte
}

// planRunnerFiles returns the gate runner's objects, then the aux runner's, in the
// order an apply writes them, each named <NN>-<object name>.yaml from 90. An error
// returns no files.
func planRunnerFiles(build func(forgejorunner.Values) (forgejorunner.Manifests, error), encode func(io.Writer, any) error) ([]planRunnerFile, error) {
	return planRunnerFilesFrom(forgejorunner.ControlValues, forgejorunner.AuxValues, build, encode)
}

// planRunnerFilesFrom is planRunnerFiles with each runner's values read from the
// given function, so a values error can be driven from a test.
func planRunnerFilesFrom(gate, aux func() (forgejorunner.Values, error), build func(forgejorunner.Values) (forgejorunner.Manifests, error), encode func(io.Writer, any) error) ([]planRunnerFile, error) {
	var files []planRunnerFile
	for _, runner := range []struct {
		name   string
		values func() (forgejorunner.Values, error)
	}{{"gate", gate}, {"aux", aux}} {
		v, err := runner.values()
		if err != nil {
			return nil, fmt.Errorf("reading the %s runner's values: %w", runner.name, err)
		}
		m, err := build(v)
		if err != nil {
			return nil, fmt.Errorf("rendering the %s runner: %w", runner.name, err)
		}
		for _, object := range runnerObjects(m) {
			var body bytes.Buffer
			if err := encode(&body, object.object); err != nil {
				return nil, fmt.Errorf("encoding the %s runner's %s %s: %w", runner.name, object.kind, object.name, err)
			}
			files = append(files, planRunnerFile{Name: fmt.Sprintf("%02d-%s.yaml", 90+len(files), object.name), Body: body.Bytes()})
		}
	}
	return files, nil
}
