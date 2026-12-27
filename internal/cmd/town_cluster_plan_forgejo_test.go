package cmd

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
)

// TestPlanForgejoJoinsRunnerFiles: the default list is the runners' files in order, then 99-forgejo.yaml; an error from either source or a name used twice gives no files.
func TestPlanForgejoJoinsRunnerFiles(t *testing.T) {
	t.Parallel()
	t.Run("default list", func(t *testing.T) {
		t.Parallel()
		files, err := planRunnerAndForgejoFiles()
		if err != nil {
			t.Fatalf("planRunnerAndForgejoFiles: %v", err)
		}
		var got []string
		for _, f := range files {
			got = append(got, f.Name)
		}
		want := []string{"90-forgejo-runner-config.yaml", "91-forgejo-runner-dind.yaml", "92-forgejo-runner-data.yaml", "93-forgejo-runner.yaml", "94-forgejo-runner-aux-config.yaml", "95-forgejo-runner-aux-dind.yaml", "96-forgejo-runner-aux-data.yaml", "97-forgejo-runner-aux.yaml", "99-forgejo.yaml"}
		if !slices.Equal(got, want) {
			t.Errorf("planRunnerAndForgejoFiles named %q, want %q", got, want)
		}
		if file, err := planForgejoFileFromHosts([]byte("registry_host: localhost:5001\n")); err == nil || !strings.Contains(err.Error(), "reading the control plane host for the Forgejo server") || file.Name != "" || file.Body != nil {
			t.Errorf("host read = %q, %v, want no file and the control plane host error", file.Name, err)
		}
	})
	runnerFiles := func() ([]planRunnerFile, error) {
		return []planRunnerFile{{Name: "90-forgejo-runner-config.yaml", Body: []byte("runner\n")}}, nil
	}
	serverFile := func() (planRunnerFile, error) {
		return planRunnerFile{Name: "99-forgejo.yaml", Body: []byte("server\n")}, nil
	}
	for _, tc := range []struct {
		name    string
		runners func() ([]planRunnerFile, error)
		forgejo func() (planRunnerFile, error)
		wantErr string
	}{
		{"runners error", func() ([]planRunnerFile, error) { return nil, errors.New("runner broke") }, serverFile, "planning the runner files"},
		{"forgejo error", runnerFiles, func() (planRunnerFile, error) { return planRunnerFile{}, errors.New("server broke") }, "planning the Forgejo server's file"},
		{"duplicate name", runnerFiles, func() (planRunnerFile, error) { return planRunnerFile{Name: "90-forgejo-runner-config.yaml"}, nil }, "two files named 90-forgejo-runner-config.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files, err := planRunnerAndForgejoFilesFrom(tc.runners, tc.forgejo)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to name %q", err, tc.wantErr)
			}
			if files != nil {
				t.Errorf("returned %d files with the error, want none", len(files))
			}
		})
	}
}

// TestPlanForgejoServerFile: from a Namespace, a Service and a Deployment all named
// forgejo, the file is 99-forgejo.yaml and only the Deployment is encoded. An encoder
// run over the whole set fails here.
func TestPlanForgejoServerFile(t *testing.T) {
	t.Parallel()
	objs := []map[string]any{
		forgejoObject("Namespace", "forgejo", ""),
		forgejoObject("Service", "forgejo", forgejoServerNamespace),
		forgejoObject("Deployment", "forgejo", forgejoServerNamespace),
	}
	var encoded []map[string]any
	encode := func(w io.Writer, v any) error {
		obj, _ := v.(map[string]any)
		encoded = append(encoded, obj)
		_, err := io.WriteString(w, "encoded\n")
		return err
	}
	objects := func(string) ([]map[string]any, error) { return objs, nil }
	file, err := planForgejoServerFile(objects, "control.example", encode)
	if err != nil {
		t.Fatalf("planForgejoServerFile: %v", err)
	}
	if file.Name != "99-forgejo.yaml" || string(file.Body) != "encoded\n" {
		t.Errorf("file = %q %q, want 99-forgejo.yaml holding the encoder's output", file.Name, file.Body)
	}
	if len(encoded) != 1 || encoded[0]["kind"] != "Deployment" {
		t.Errorf("encoded %d objects, want only the Deployment", len(encoded))
	}
}

// TestPlanForgejoServerFileRefusals: an objects error, an encode error and a set with no
// Deployment forgejo each return an error naming the step, and no file.
func TestPlanForgejoServerFileRefusals(t *testing.T) {
	t.Parallel()
	failObjects := func(string) ([]map[string]any, error) { return nil, errors.New("server.yaml unreadable") }
	deployment := []map[string]any{forgejoObject("Deployment", "forgejo", forgejoServerNamespace)}
	noDeployment := []map[string]any{
		forgejoObject("Service", "forgejo", forgejoServerNamespace),
		forgejoObject("Deployment", "other", forgejoServerNamespace),
	}
	objectsOf := func(objs []map[string]any) func(string) ([]map[string]any, error) {
		return func(string) ([]map[string]any, error) { return objs, nil }
	}
	for _, tc := range []struct {
		name    string
		objects func(string) ([]map[string]any, error)
		encode  func(io.Writer, any) error
		wantErr string
	}{
		{"objects error", failObjects, forgejorunner.YAML, "reading the Forgejo server's objects"},
		{"encode error", objectsOf(deployment), failOnCall(1), "encoding the Forgejo server's Deployment forgejo"},
		{"no deployment", objectsOf(noDeployment), forgejorunner.YAML, "the Forgejo server has no Deployment named forgejo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := planForgejoServerFile(tc.objects, "control.example", tc.encode)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to name %q", err, tc.wantErr)
			}
			if file.Name != "" || file.Body != nil {
				t.Errorf("returned file %q with the error, want none", file.Name)
			}
		})
	}
}
