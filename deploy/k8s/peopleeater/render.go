package peopleeater

import (
	"bytes"
	"errors"
	"io"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// Claim is the PersistentVolumeClaim the ledger lives on: one node mounts it read-write.
func Claim(c Config, size, class string) daemon.PersistentVolumeClaim {
	return daemon.PersistentVolumeClaim{TypeMeta: daemon.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"}, Metadata: daemon.ObjectMeta{Name: c.ClaimName, Namespace: c.Namespace, Labels: labels()}, Spec: daemon.PVCSpec{AccessModes: []string{"ReadWriteOnce"}, StorageClassName: class, Resources: daemon.ResourceRequirements{Requests: map[string]string{"storage": size}}}}
}

// Service is the ClusterIP Service the daemon and dashboard reach people-eater by.
func Service(namespace string) daemon.Service {
	return daemon.Service{TypeMeta: daemon.TypeMeta{APIVersion: "v1", Kind: "Service"}, Metadata: daemon.ObjectMeta{Name: Name, Namespace: namespace, Labels: labels()}, Spec: daemon.ServiceSpec{Type: "ClusterIP", Selector: map[string]string{"app.kubernetes.io/name": Name}, Ports: []daemon.ServicePort{{Name: "http", Port: Port, Protocol: "TCP"}}}}
}

// Render writes the claim, Service, Deployment and NetworkPolicy to w as one YAML stream, or nothing on error.
func Render(w io.Writer, c Config, size, class string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if size == "" {
		return errors.New("size is empty: the claim needs a storage request")
	}
	var buf bytes.Buffer
	for i, doc := range []any{Claim(c, size, class), Service(c.Namespace), Deployment(c), Policy(c.Namespace)} {
		if i > 0 {
			buf.WriteString("---\n")
		}
		if err := daemon.YAML(&buf, doc); err != nil {
			return err
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}
