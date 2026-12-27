package cmd

import (
	"errors"
	"io"
	"strings"
	"testing"

	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
)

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
