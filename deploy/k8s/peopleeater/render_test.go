package peopleeater

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
	"gopkg.in/yaml.v3"
)

type head struct {
	daemon.TypeMeta `yaml:",inline"`
	Metadata        daemon.ObjectMeta `yaml:"metadata"`
}

func renderDocs(t *testing.T, c Config, size, class string) []yaml.Node {
	var buf bytes.Buffer
	if err := Render(&buf, c, size, class); err != nil {
		t.Fatalf("Render(%q, %q) = %v, want nil", size, class, err)
	}
	dec := yaml.NewDecoder(&buf)
	var docs []yaml.Node
	for i := 0; i < 16; i++ {
		var d yaml.Node
		if err := dec.Decode(&d); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decoding document %d: %v", i, err)
		}
		docs = append(docs, d)
	}
	return docs
}

func TestRenderStreamOrder(t *testing.T) {
	t.Parallel()
	var got []string
	for _, n := range renderDocs(t, testConfig(), "10Gi", "fast") {
		var h head
		if err := n.Decode(&h); err != nil {
			t.Fatal(err)
		}
		got = append(got, h.Kind+"/"+h.Metadata.Namespace)
	}
	if want := []string{"PersistentVolumeClaim/gt", "Service/gt", "Deployment/gt", "NetworkPolicy/gt"}; !slices.Equal(got, want) {
		t.Errorf("Render documents = %v, want %v", got, want)
	}
}

func TestRenderClaimAndService(t *testing.T) {
	t.Parallel()
	docs := renderDocs(t, testConfig(), "10Gi", "fast")
	var pvc daemon.PersistentVolumeClaim
	var svc daemon.Service
	if err := errors.Join(docs[0].Decode(&pvc), docs[1].Decode(&svc)); err != nil {
		t.Fatal(err)
	}
	claimOK := slices.Equal(pvc.Spec.AccessModes, []string{"ReadWriteOnce"}) && pvc.Spec.StorageClassName == "fast" && pvc.Spec.Resources.Requests["storage"] == "10Gi"
	svcOK := svc.Spec.Type == "ClusterIP" && maps.Equal(svc.Spec.Selector, map[string]string{"app.kubernetes.io/name": "people-eater"}) && slices.Equal(svc.Spec.Ports, []daemon.ServicePort{{Name: "http", Port: 8080, Protocol: "TCP"}})
	if !claimOK || !svcOK {
		t.Errorf("claim spec = %+v, want ReadWriteOnce on class fast with 10Gi; Service spec = %+v, want ClusterIP on app.kubernetes.io/name: people-eater port 8080", pvc.Spec, svc.Spec)
	}
}

func TestRenderRefusesWithoutWriting(t *testing.T) {
	t.Parallel()
	bad := testConfig()
	bad.Image = "registry.example.com/gt/people-eater:latest"
	var buf bytes.Buffer
	if err := Render(&buf, bad, "10Gi", "fast"); err == nil || buf.Len() != 0 {
		t.Errorf("Render(invalid config) = %v with %d bytes written, want an error and none", err, buf.Len())
	}
	if err := Render(&buf, testConfig(), "", "fast"); err == nil || buf.Len() != 0 {
		t.Errorf("Render(empty size) = %v with %d bytes written, want an error and none", err, buf.Len())
	}
}
