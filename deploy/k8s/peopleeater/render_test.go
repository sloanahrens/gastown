package peopleeater

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
	"gopkg.in/yaml.v3"
)

type head struct {
	daemon.TypeMeta `yaml:",inline"`
	Metadata        daemon.ObjectMeta `yaml:"metadata"`
}

func decode(t *testing.T, b []byte) []head {
	var out []head
	d := yaml.NewDecoder(bytes.NewReader(b))
	for eof := false; !eof; {
		var h head
		err := d.Decode(&h)
		if eof = errors.Is(err, io.EOF); err != nil && !eof {
			t.Fatalf("decode: %v", err)
		} else if !eof {
			out = append(out, h)
		}
	}
	return out
}

func render(t *testing.T, c Config, size, class string) []byte {
	var b bytes.Buffer
	if err := Render(&b, c, size, class); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRenderStreamOrder(t *testing.T) {
	t.Parallel()
	c := Config{Namespace: "ledger", Image: testImage, SecretName: "people-eater-secrets", ClaimName: "people-eater-data"}
	var got []string
	for _, h := range decode(t, render(t, c, "10Gi", "fast")) {
		got = append(got, h.Kind+"/"+h.Metadata.Namespace)
	}
	if want := []string{"PersistentVolumeClaim/ledger", "Service/ledger", "Deployment/ledger", "NetworkPolicy/ledger", "NetworkPolicy/ledger", "CronJob/ledger"}; !slices.Equal(got, want) {
		t.Errorf("Render documents = %v, want %v (none a Secret)", got, want)
	}
}

func TestRenderClaimAndService(t *testing.T) {
	t.Parallel()
	d := yaml.NewDecoder(bytes.NewReader(render(t, testConfig(), "10Gi", "fast")))
	pvc, svc := daemon.PersistentVolumeClaim{}, daemon.Service{}
	if err := errors.Join(d.Decode(&pvc), d.Decode(&svc)); err != nil {
		t.Fatal(err)
	}
	if pvc.Metadata.Name != "people-eater-data" || !slices.Equal(pvc.Spec.AccessModes, []string{"ReadWriteOnce"}) || pvc.Spec.StorageClassName != "fast" || pvc.Spec.Resources.Requests["storage"] != "10Gi" || svc.Metadata.Name != Name || svc.Spec.Type != "ClusterIP" || len(svc.Spec.Selector) != 1 || svc.Spec.Selector["app.kubernetes.io/name"] != Name || !slices.Equal(svc.Spec.Ports, []daemon.ServicePort{{Name: "http", Port: 8080, Protocol: "TCP"}}) {
		t.Errorf("claim spec = %+v, Service spec = %+v; want RWO fast 10Gi and ClusterIP name selector http 8080", pvc.Spec, svc.Spec)
	}
}

func TestRenderRefusesWithoutWriting(t *testing.T) {
	t.Parallel()
	check := func(c Config, size, want string) {
		var b bytes.Buffer
		if err := Render(&b, c, size, "fast"); err == nil || !strings.Contains(err.Error(), want) || b.Len() != 0 {
			t.Errorf("Render = %v with %d bytes, want error containing %q and none", err, b.Len(), want)
		}
	}
	check(Config{Namespace: "gt", Image: "registry.example.com/gt/people-eater:latest", SecretName: "people-eater-secrets", ClaimName: "people-eater-data"}, "10Gi", "Config.Image")
	check(testConfig(), "", "size is empty")
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	c := testConfig()
	docs := Documents(c, "10Gi", "fast")
	t.Run("kinds and names", func(t *testing.T) {
		t.Parallel()
		var got []string
		for _, d := range docs {
			got = append(got, d.Kind+"/"+d.Name)
		}
		want := []string{"PersistentVolumeClaim/" + c.ClaimName, "Service/" + Name, "Deployment/" + Name, "NetworkPolicy/" + Name, "NetworkPolicy/" + FunnelName, "CronJob/" + FunnelName}
		if !slices.Equal(got, want) {
			t.Errorf("Documents kinds/names = %v, want %v", got, want)
		}
	})
	t.Run("values are builder output", func(t *testing.T) {
		t.Parallel()
		want := []any{Claim(c, "10Gi", "fast"), Service(c.Namespace), Deployment(c), Policy(c.Namespace), FunnelPolicy(c.Namespace), FunnelCronJob(c)}
		if len(docs) != len(want) {
			t.Fatalf("Documents returned %d objects, want %d", len(docs), len(want))
		}
		for i, w := range want {
			if !reflect.DeepEqual(docs[i].Value, w) {
				t.Errorf("Documents[%d].Value = %#v, want %#v", i, docs[i].Value, w)
			}
		}
	})
}

type failWriter struct {
	n, calls int
	buf      bytes.Buffer
}

func (f *failWriter) Write(p []byte) (int, error) {
	if f.calls++; f.calls < f.n {
		return f.buf.Write(p)
	}
	return 0, errors.New("write failed")
}

func TestRenderWriterFailure(t *testing.T) {
	t.Parallel()
	check := func(name, kind string, n, whole int) {
		fw := &failWriter{n: n}
		err := Render(fw, testConfig(), "10Gi", "fast")
		if err == nil || !strings.Contains(err.Error(), kind) || fw.calls != n {
			t.Errorf("%s: Render = %v after %d writes, want error naming %s and stopping at %d", name, err, fw.calls, kind, n)
		}
		if got := len(decode(t, bytes.TrimSuffix(fw.buf.Bytes(), []byte("---\n")))); got != whole {
			t.Errorf("%s: %d whole documents before failure, want %d", name, got, whole)
		}
	}
	check("first write", "PersistentVolumeClaim", 1, 0)
	check("between documents", "Service", 2, 1)
	check("last document", "CronJob", 11, 5)
}
