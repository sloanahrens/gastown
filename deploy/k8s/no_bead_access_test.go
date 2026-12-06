package k8s

import (
	"fmt"
	"testing"
)

// TestNoBeadAccessPolicyRoutesNoDoltPort checks the Docker sandbox policy and
// its rendered kind copy: neither holds a dolt network policy, and no endpoint
// in either routes port 3307 (gt-cgtvb8). The documents are parsed, so a change
// of YAML layout cannot hide an endpoint. The daemon's own Dolt Service is a
// separate render; deploy/k8s/dolt pins it.
func TestNoBeadAccessPolicyRoutesNoDoltPort(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"../polecat/policy.yaml", "policy/kind.yaml"} {
		docs := decodeDocs(t, rel)
		if len(docs) == 0 {
			t.Fatalf("%s has no documents", rel)
		}
		groups, ok := docs[0]["network_policies"].(map[string]any)
		if !ok || len(groups) == 0 {
			t.Fatalf("%s: network_policies is %T, want a non-empty map", rel, docs[0]["network_policies"])
		}
		if _, holds := groups["dolt"]; holds {
			t.Errorf("%s still holds the dolt network policy", rel)
		}
		for name, g := range groups {
			group, ok := g.(map[string]any)
			if !ok {
				t.Fatalf("%s: network_policies.%s is %T, want a map", rel, name, g)
			}
			endpoints, ok := group["endpoints"].([]any)
			if !ok {
				t.Fatalf("%s: network_policies.%s.endpoints is %T, want a list", rel, name, group["endpoints"])
			}
			for i, e := range endpoints {
				ep, ok := e.(map[string]any)
				if !ok {
					t.Fatalf("%s: network_policies.%s.endpoints[%d] is %T, want a map", rel, name, i, e)
				}
				if port := fmt.Sprint(ep["port"]); port == "3307" {
					t.Errorf("%s routes port 3307 in network_policies.%s.endpoints[%d]", rel, name, i)
				}
			}
		}
	}
}
