package peopleeater

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestPolicy holds Policy's metadata, ingress and two egress rules to the traffic people-eater admits.
func TestPolicy(t *testing.T) {
	t.Parallel()
	p := Policy("gt")
	doc, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("marshaling Policy(\"gt\"): %v", err)
	}
	yml := string(doc)
	in, eg := p.Spec.Ingress, p.Spec.Egress
	rows := []struct {
		name string
		ok   bool
		keys []string
	}{
		{"metadata", p.APIVersion == "networking.k8s.io/v1" && p.Kind == "NetworkPolicy" && p.Metadata.Name == Name && p.Metadata.Namespace == "gt" && len(p.Spec.PodSelector.MatchLabels) == 1 && p.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] == Name && slices.Equal(p.Spec.PolicyTypes, []string{"Ingress", "Egress"}),
			[]string{"apiVersion: networking.k8s.io/v1", "kind: NetworkPolicy", "name: people-eater", "namespace: gt", "policyTypes:", "- Ingress", "- Egress"}},
		{"ingress", len(in) == 1 && len(in[0].From) == 1 && in[0].From[0].NamespaceSelector == nil && in[0].From[0].PodSelector != nil && len(in[0].From[0].PodSelector.MatchLabels) == 0 && len(in[0].From[0].PodSelector.MatchExpressions) == 1 && in[0].From[0].PodSelector.MatchExpressions[0].Key == "app.kubernetes.io/name" && in[0].From[0].PodSelector.MatchExpressions[0].Operator == "In" && slices.Equal(in[0].From[0].PodSelector.MatchExpressions[0].Values, []string{"daemon", "dashboard", "people-eater-funnel"}) && slices.Equal(in[0].Ports, []NetworkPolicyPort{{Protocol: "TCP", Port: Port}}),
			[]string{"matchExpressions:", "key: app.kubernetes.io/name", "operator: In", "- daemon", "- dashboard", "- people-eater-funnel", "protocol: TCP", "port: 8080"}},
		{"dns egress", len(eg) == 2 && len(eg[0].To) == 1 && eg[0].To[0].IPBlock == nil && eg[0].To[0].NamespaceSelector != nil && len(eg[0].To[0].NamespaceSelector.MatchLabels) == 1 && eg[0].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "kube-system" && eg[0].To[0].PodSelector != nil && len(eg[0].To[0].PodSelector.MatchLabels) == 1 && eg[0].To[0].PodSelector.MatchLabels["k8s-app"] == "kube-dns" && slices.Equal(eg[0].Ports, []NetworkPolicyPort{{Protocol: "UDP", Port: 53}, {Protocol: "TCP", Port: 53}}),
			[]string{"kubernetes.io/metadata.name: kube-system", "k8s-app: kube-dns", "protocol: UDP", "port: 53", "protocol: TCP"}},
		{"https egress", len(eg) == 2 && len(eg[1].To) == 1 && eg[1].To[0].PodSelector == nil && eg[1].To[0].NamespaceSelector == nil && eg[1].To[0].IPBlock != nil && eg[1].To[0].IPBlock.CIDR == "0.0.0.0/0" && slices.Equal(eg[1].To[0].IPBlock.Except, []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8"}) && slices.Equal(eg[1].Ports, []NetworkPolicyPort{{Protocol: "TCP", Port: 443}}) && strings.Count(yml, "port: ") == 4,
			[]string{"cidr: 0.0.0.0/0", "- 10.0.0.0/8", "- 172.16.0.0/12", "- 192.168.0.0/16", "- 169.254.0.0/16", "- 127.0.0.0/8", "port: 443"}},
	}
	for _, row := range rows {
		if !row.ok {
			t.Errorf("%s: Policy(\"gt\") = %+v", row.name, p)
		}
		for _, key := range row.keys {
			if !strings.Contains(yml, key) {
				t.Errorf("%s: Policy(\"gt\") YAML lacks %q:\n%s", row.name, key, yml)
			}
		}
	}
}

// TestFunnelPolicy holds FunnelPolicy's metadata and absent ingress, and its DNS, internet and service egress rules.
func TestFunnelPolicy(t *testing.T) {
	t.Parallel()
	p := FunnelPolicy("gt")
	doc, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("marshaling FunnelPolicy(\"gt\"): %v", err)
	}
	yml := string(doc)
	eg := p.Spec.Egress
	rows := []struct {
		name string
		ok   bool
		keys []string
	}{
		{"metadata and no ingress", p.APIVersion == "networking.k8s.io/v1" && p.Kind == "NetworkPolicy" && p.Metadata.Name == FunnelName && p.Metadata.Namespace == "gt" && len(p.Spec.PodSelector.MatchLabels) == 1 && p.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] == FunnelName && slices.Equal(p.Spec.PolicyTypes, []string{"Ingress", "Egress"}) && len(p.Spec.Ingress) == 0,
			[]string{"apiVersion: networking.k8s.io/v1", "kind: NetworkPolicy", "name: people-eater-funnel", "namespace: gt", "app.kubernetes.io/name: people-eater-funnel", "policyTypes:", "- Ingress", "- Egress"}},
		{"dns egress", len(eg) == 3 && len(eg[0].To) == 1 && eg[0].To[0].IPBlock == nil && eg[0].To[0].NamespaceSelector != nil && len(eg[0].To[0].NamespaceSelector.MatchLabels) == 1 && eg[0].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "kube-system" && eg[0].To[0].PodSelector != nil && len(eg[0].To[0].PodSelector.MatchLabels) == 1 && eg[0].To[0].PodSelector.MatchLabels["k8s-app"] == "kube-dns" && slices.Equal(eg[0].Ports, []NetworkPolicyPort{{Protocol: "UDP", Port: 53}, {Protocol: "TCP", Port: 53}}),
			[]string{"kubernetes.io/metadata.name: kube-system", "k8s-app: kube-dns", "protocol: UDP", "port: 53", "protocol: TCP"}},
		{"internet and service egress", len(eg) == 3 && len(eg[1].To) == 1 && eg[1].To[0].PodSelector == nil && eg[1].To[0].NamespaceSelector == nil && eg[1].To[0].IPBlock != nil && eg[1].To[0].IPBlock.CIDR == "0.0.0.0/0" && slices.Equal(eg[1].To[0].IPBlock.Except, []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8"}) && slices.Equal(eg[1].Ports, []NetworkPolicyPort{{Protocol: "TCP", Port: 443}}) && len(eg[2].To) == 1 && eg[2].To[0].IPBlock == nil && eg[2].To[0].NamespaceSelector == nil && eg[2].To[0].PodSelector != nil && len(eg[2].To[0].PodSelector.MatchLabels) == 1 && eg[2].To[0].PodSelector.MatchLabels["app.kubernetes.io/name"] == Name && slices.Equal(eg[2].Ports, []NetworkPolicyPort{{Protocol: "TCP", Port: Port}}),
			[]string{"cidr: 0.0.0.0/0", "- 10.0.0.0/8", "- 172.16.0.0/12", "- 192.168.0.0/16", "- 169.254.0.0/16", "- 127.0.0.0/8", "port: 443", "app.kubernetes.io/name: people-eater", "port: 8080"}},
	}
	for _, row := range rows {
		if !row.ok {
			t.Errorf("%s: FunnelPolicy(\"gt\") = %+v", row.name, p)
		}
		for _, key := range row.keys {
			if !strings.Contains(yml, key) {
				t.Errorf("%s: FunnelPolicy(\"gt\") YAML lacks %q:\n%s", row.name, key, yml)
			}
		}
	}
}
