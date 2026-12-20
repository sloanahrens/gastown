package k8s

import "testing"

// mountPod returns the pod spec of doc, the object the rows below edit.
func mountPod(doc map[string]any) map[string]any {
	js := doc["spec"].(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any)
	return js["template"].(map[string]any)["spec"].(map[string]any)
}

// TestCSRApproverMounts refuses each way the approver pod could reach a volume, a Secret or the host, one variant per row.
func TestCSRApproverMounts(t *testing.T) {
	t.Parallel()
	ctr := func(d map[string]any) map[string]any { return mountPod(d)["containers"].([]any)[0].(map[string]any) }
	for _, tc := range []struct {
		name, want string
		mut        func(doc map[string]any)
	}{
		{"shipped file passes every check", "", func(map[string]any) {}},
		{"a volume", "pod has a volume", func(d map[string]any) {
			mountPod(d)["volumes"] = []any{map[string]any{"name": "scratch", "emptyDir": map[string]any{}}}
		}},
		{"a volumeMount", "container has a volumeMount", func(d map[string]any) {
			ctr(d)["volumeMounts"] = []any{map[string]any{"name": "scratch", "mountPath": "/scratch"}}
		}},
		{"an envFrom with a secretRef", "container has envFrom", func(d map[string]any) {
			ctr(d)["envFrom"] = []any{map[string]any{"secretRef": map[string]any{"name": "approver-token"}}}
		}},
		{"an env entry with a secretKeyRef", "an env entry has valueFrom", func(d map[string]any) {
			ctr(d)["env"] = []any{map[string]any{"name": "TOKEN", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "approver-token", "key": "token"}}}}
		}},
		{"hostNetwork true", "hostNetwork is not false", func(d map[string]any) { mountPod(d)["hostNetwork"] = true }},
		{"hostPID true", "hostPID is not false", func(d map[string]any) { mountPod(d)["hostPID"] = true }},
		{"hostIPC true", "hostIPC is not false", func(d map[string]any) { mountPod(d)["hostIPC"] = true }},
		{"a hostPath volume", "a volume is a hostPath", func(d map[string]any) {
			mountPod(d)["volumes"] = []any{map[string]any{"name": "host", "hostPath": map[string]any{"path": "/"}}}
		}},
		{"imagePullSecrets with a name", "imagePullSecrets is set", func(d map[string]any) {
			mountPod(d)["imagePullSecrets"] = []any{map[string]any{"name": "registry-creds"}}
		}},
		{"a secretRef outside envFrom and valueFrom", "a secretRef or secretKeyRef is set", func(d map[string]any) {
			d["metadata"].(map[string]any)["annotations"] = map[string]any{"x": map[string]any{"secretRef": map[string]any{"name": "s"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := decodeDocs(t, csrApproverFile)[0]
			tc.mut(doc)
			if p := csrApproverProblem(doc); p != tc.want {
				t.Fatalf("%s (%s): problem = %q, want %q", csrApproverFile, tc.name, p, tc.want)
			}
		})
	}
}
