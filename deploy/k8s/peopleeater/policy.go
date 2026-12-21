// Package peopleeater renders the people-eater service's Kubernetes objects.
package peopleeater

import "github.com/steveyegge/gastown/deploy/k8s/daemon"

// Name is the people-eater object name and pod selector label. Port is the TCP port it serves on.
const (
	Name = "people-eater"
	Port = 8080
)

// NetworkPolicy is the subset of networking.k8s.io/v1's NetworkPolicy the builder sets.
type NetworkPolicy struct {
	daemon.TypeMeta `yaml:",inline"`
	Metadata        daemon.ObjectMeta `yaml:"metadata"`
	Spec            NetworkPolicySpec `yaml:"spec"`
}
type LabelSelector struct {
	MatchLabels      map[string]string          `yaml:"matchLabels,omitempty"`
	MatchExpressions []LabelSelectorRequirement `yaml:"matchExpressions,omitempty"`
}
type LabelSelectorRequirement struct {
	Key      string   `yaml:"key"`
	Operator string   `yaml:"operator"`
	Values   []string `yaml:"values,omitempty"`
}
type NetworkPolicySpec struct {
	PodSelector LabelSelector              `yaml:"podSelector"`
	PolicyTypes []string                   `yaml:"policyTypes"`
	Ingress     []NetworkPolicyIngressRule `yaml:"ingress,omitempty"`
	Egress      []NetworkPolicyEgressRule  `yaml:"egress,omitempty"`
}
type NetworkPolicyIngressRule struct {
	From  []NetworkPolicyPeer `yaml:"from,omitempty"`
	Ports []NetworkPolicyPort `yaml:"ports,omitempty"`
}
type NetworkPolicyEgressRule struct {
	To    []NetworkPolicyPeer `yaml:"to,omitempty"`
	Ports []NetworkPolicyPort `yaml:"ports,omitempty"`
}
type NetworkPolicyPeer struct {
	PodSelector       *LabelSelector `yaml:"podSelector,omitempty"`
	NamespaceSelector *LabelSelector `yaml:"namespaceSelector,omitempty"`
	IPBlock           *IPBlock       `yaml:"ipBlock,omitempty"`
}
type IPBlock struct {
	CIDR   string   `yaml:"cidr"`
	Except []string `yaml:"except,omitempty"`
}
type NetworkPolicyPort struct {
	Protocol string `yaml:"protocol"`
	Port     int    `yaml:"port"`
}

// Policy returns people-eater's NetworkPolicy: ingress only from daemon, dashboard and funnel pods in
// the namespace, egress only to cluster DNS and TCP 443. A NetworkPolicy cannot name a host, so egress
// rule 2 admits the public internet on 443 and no private range, the narrowest form the API has;
// pinning the DeepSeek host needs a proxy or an FQDN-aware CNI.
func Policy(namespace string) NetworkPolicy {
	return NetworkPolicy{
		TypeMeta: daemon.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"}, Metadata: daemon.ObjectMeta{Name: Name, Namespace: namespace},
		Spec: NetworkPolicySpec{
			PodSelector: LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": Name}}, PolicyTypes: []string{"Ingress", "Egress"},
			Ingress: []NetworkPolicyIngressRule{{
				// The funnel pod scores through the service, so it must reach this ingress.
				From: []NetworkPolicyPeer{{PodSelector: &LabelSelector{MatchExpressions: []LabelSelectorRequirement{{Key: "app.kubernetes.io/name", Operator: "In", Values: []string{"daemon", "dashboard", FunnelName}}}}}}, Ports: []NetworkPolicyPort{{Protocol: "TCP", Port: Port}},
			}},
			Egress: []NetworkPolicyEgressRule{
				{To: []NetworkPolicyPeer{{NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}, PodSelector: &LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}}}}, Ports: []NetworkPolicyPort{{Protocol: "UDP", Port: 53}, {Protocol: "TCP", Port: 53}}},
				{To: []NetworkPolicyPeer{{IPBlock: &IPBlock{CIDR: "0.0.0.0/0", Except: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8"}}}}, Ports: []NetworkPolicyPort{{Protocol: "TCP", Port: 443}}},
			},
		},
	}
}

// FunnelPolicy returns the funnel pod's NetworkPolicy. Nothing may connect to the funnel pod, so it has
// no ingress rule. Egress reaches only cluster DNS, public TCP 443 outside the private ranges (the
// Hacker News API), and the people-eater service on Port, which the funnel scores through.
func FunnelPolicy(namespace string) NetworkPolicy {
	return NetworkPolicy{
		TypeMeta: daemon.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"}, Metadata: daemon.ObjectMeta{Name: FunnelName, Namespace: namespace},
		Spec: NetworkPolicySpec{
			PodSelector: LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": FunnelName}}, PolicyTypes: []string{"Ingress", "Egress"},
			Egress: []NetworkPolicyEgressRule{
				{To: []NetworkPolicyPeer{{NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}, PodSelector: &LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}}}}, Ports: []NetworkPolicyPort{{Protocol: "UDP", Port: 53}, {Protocol: "TCP", Port: 53}}},
				{To: []NetworkPolicyPeer{{IPBlock: &IPBlock{CIDR: "0.0.0.0/0", Except: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8"}}}}, Ports: []NetworkPolicyPort{{Protocol: "TCP", Port: 443}}},
				{To: []NetworkPolicyPeer{{PodSelector: &LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": Name}}}}, Ports: []NetworkPolicyPort{{Protocol: "TCP", Port: Port}}},
			},
		},
	}
}
