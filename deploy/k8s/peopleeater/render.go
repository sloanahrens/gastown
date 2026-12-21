package peopleeater

import (
	"errors"
	"fmt"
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

// Object is one people-eater Kubernetes object by kind, metadata name and value.
type Object struct {
	Kind, Name string
	Value      any
}

// Documents returns the claim, Service, Deployment, both NetworkPolicies and the weekly funnel CronJob in apply order without validating or encoding.
func Documents(c Config, size, class string) []Object {
	pvc, svc, dep, pol, funnelPol, funnel := Claim(c, size, class), Service(c.Namespace), Deployment(c), Policy(c.Namespace), FunnelPolicy(c.Namespace), FunnelCronJob(c)
	return []Object{
		{Kind: "PersistentVolumeClaim", Name: pvc.Metadata.Name, Value: pvc},
		{Kind: "Service", Name: svc.Metadata.Name, Value: svc},
		{Kind: "Deployment", Name: dep.Metadata.Name, Value: dep},
		{Kind: "NetworkPolicy", Name: pol.Metadata.Name, Value: pol},
		{Kind: "NetworkPolicy", Name: funnelPol.Metadata.Name, Value: funnelPol},
		{Kind: "CronJob", Name: funnel.Metadata.Name, Value: funnel},
	}
}

// Render writes the claim, Service, Deployment, both NetworkPolicies and the weekly funnel CronJob to w as six consecutive YAML documents.
// A validation error or empty size writes nothing. A write failure is returned wrapped with the kind of
// the document being written and stops, possibly leaving earlier documents written; the caller discards a partial stream.
func Render(w io.Writer, c Config, size, class string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if size == "" {
		return errors.New("size is empty")
	}
	docs := []any{Claim(c, size, class), Service(c.Namespace), Deployment(c), Policy(c.Namespace), FunnelPolicy(c.Namespace), FunnelCronJob(c)}
	kinds := []string{"PersistentVolumeClaim", "Service", "Deployment", "NetworkPolicy", "NetworkPolicy", "CronJob"}
	for i, doc := range docs {
		if i > 0 {
			if _, err := io.WriteString(w, "---\n"); err != nil {
				return fmt.Errorf("writing %s separator: %w", kinds[i], err)
			}
		}
		if err := daemon.YAML(w, doc); err != nil {
			return fmt.Errorf("writing %s: %w", kinds[i], err)
		}
	}
	return nil
}
