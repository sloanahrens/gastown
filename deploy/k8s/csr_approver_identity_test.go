package k8s

import "testing"

func csrApproverPod(d map[string]any) map[string]any {
	return d["spec"].(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
}

func csrApproverContainer(d map[string]any) map[string]any {
	return csrApproverPod(d)["containers"].([]any)[0].(map[string]any)
}

func TestCSRApproverIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mut  func(map[string]any)
		want string
	}{
		{"shipped file passes every check", func(map[string]any) {}, ""},
		{"another ServiceAccount", func(d map[string]any) { csrApproverPod(d)["serviceAccountName"] = "gt-update" }, "serviceAccountName is not csr-approver"},
		{"the daemon's ServiceAccount", func(d map[string]any) { csrApproverPod(d)["serviceAccountName"] = "daemon" }, "serviceAccountName is not csr-approver"},
		{"automount false", func(d map[string]any) { csrApproverPod(d)["automountServiceAccountToken"] = false }, "automountServiceAccountToken is not true"},
		{"a second container", func(d map[string]any) {
			p := csrApproverPod(d)
			p["containers"] = append(p["containers"].([]any), map[string]any{"name": "sidecar"})
		}, "more than one container"},
		{"an init container", func(d map[string]any) { csrApproverPod(d)["initContainers"] = []any{map[string]any{"name": "init"}} }, "initContainers is set"},
		{"no container", func(d map[string]any) { csrApproverPod(d)["containers"] = []any{} }, "no container"},
		{"a container not named approve", func(d map[string]any) { csrApproverContainer(d)["name"] = "main" }, "container is not named approve"},
		{"a different command", func(d map[string]any) { csrApproverContainer(d)["command"] = []any{"sh"} }, "command is not exactly [gt]"},
		{"extra args", func(d map[string]any) {
			csrApproverContainer(d)["args"] = []any{"town", "deployer", "approve", "--force"}
		}, "args are not exactly [town deployer approve]"},
		{"an image from another registry", func(d map[string]any) {
			csrApproverContainer(d)["image"] = "docker.io/bot-registry/gastown-daemon@sha256:REPLACE-WITH-DAEMON-DIGEST"
		}, "image is not from forgejo:3000/bot-registry/gastown-daemon"},
		{"an image by tag", func(d map[string]any) {
			csrApproverContainer(d)["image"] = "forgejo:3000/bot-registry/gastown-daemon:latest"
		}, "image is not pinned by a sha256 digest or the placeholder"},
		{"an extra env name", func(d map[string]any) {
			c := csrApproverContainer(d)
			c["env"] = append(c["env"].([]any), map[string]any{"name": "EXTRA", "value": "1"})
		}, "env name is not HOME or XDG_CONFIG_HOME"},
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
