package k8s

import (
	"regexp"
	"strings"
	"testing"
)

const csrApproverFile = "csr-approver.yaml"

// csrApproverImage matches the daemon image pinned by a sha256 digest, or by the placeholder the shipped file holds.
var csrApproverImage = regexp.MustCompile(`^forgejo:3000/bot-registry/gastown-daemon@sha256:([0-9a-f]{64}|REPLACE-WITH-DAEMON-DIGEST)$`)

// csrApproverProblem returns the first fault in doc, or "" when doc is valid.
func csrApproverProblem(doc map[string]any) string {
	m := func(v any) map[string]any { x, _ := v.(map[string]any); return x }
	exact := func(v any, want ...string) bool {
		l, _ := v.([]any)
		if len(l) != len(want) {
			return false
		}
		for i := range want {
			if l[i] != want[i] {
				return false
			}
		}
		return true
	}
	envNamesOK := func(v any) bool {
		l, _ := v.([]any)
		for _, e := range l {
			if n := m(e)["name"]; n != "HOME" && n != "XDG_CONFIG_HOME" {
				return false
			}
		}
		return true
	}
	anyHas := func(v any, key string) bool {
		l, _ := v.([]any)
		for _, e := range l {
			if _, ok := m(e)[key]; ok {
				return true
			}
		}
		return false
	}
	hostFlag := func(v any) bool { return v != nil && v != false }
	// secretRef reports a secretRef or secretKeyRef key at any depth of v.
	var secretRef func(v any) bool
	secretRef = func(v any) bool {
		if x, ok := v.(map[string]any); ok {
			for k, e := range x {
				if k == "secretRef" || k == "secretKeyRef" || secretRef(e) {
					return true
				}
			}
		}
		l, _ := v.([]any)
		for _, e := range l {
			if secretRef(e) {
				return true
			}
		}
		return false
	}
	spec := m(doc["spec"])
	js := m(m(spec["jobTemplate"])["spec"])
	pod := m(m(js["template"])["spec"])
	cs, _ := pod["containers"].([]any)
	var c map[string]any
	if len(cs) == 1 {
		c = m(cs[0])
	}
	image, _ := c["image"].(string)
	drop, _ := m(m(c["securityContext"])["capabilities"])["drop"].([]any)
	switch {
	case doc["kind"] != "CronJob" || m(doc["metadata"])["name"] != "gt-csr-approver" || m(doc["metadata"])["namespace"] != "gt":
		return "kind or metadata is not CronJob gt-csr-approver in namespace gt"
	case spec["suspend"] != true:
		return "spec.suspend is not true"
	case spec["schedule"] != "*/5 * * * *" || spec["startingDeadlineSeconds"] != 120 || js["activeDeadlineSeconds"] != 120 || js["backoffLimit"] != 0:
		return "schedule, startingDeadlineSeconds, activeDeadlineSeconds or backoffLimit is wrong"
	case spec["concurrencyPolicy"] != "Forbid":
		return "concurrencyPolicy is not Forbid"
	case pod["serviceAccountName"] != "csr-approver":
		return "serviceAccountName is not csr-approver"
	case pod["automountServiceAccountToken"] != true:
		return "automountServiceAccountToken is not true"
	case len(cs) > 1:
		return "more than one container"
	case len(cs) == 0:
		return "no container"
	case pod["initContainers"] != nil:
		return "initContainers is set"
	case c["name"] != "approve":
		return "container is not named approve"
	case !exact(c["command"], "gt"):
		return "command is not exactly [gt]"
	case !exact(c["args"], "town", "deployer", "approve"):
		return "args are not exactly [town deployer approve]"
	case !strings.HasPrefix(image, "forgejo:3000/bot-registry/gastown-daemon"):
		return "image is not from forgejo:3000/bot-registry/gastown-daemon"
	case !csrApproverImage.MatchString(image):
		return "image is not pinned by a sha256 digest or the placeholder"
	case c["envFrom"] != nil:
		return "container has envFrom"
	case anyHas(c["env"], "valueFrom"):
		return "an env entry has valueFrom"
	case !envNamesOK(c["env"]):
		return "env name is not HOME or XDG_CONFIG_HOME"
	case m(c["securityContext"])["allowPrivilegeEscalation"] != false || len(drop) != 1 || drop[0] != "ALL":
		return "securityContext does not set allowPrivilegeEscalation false and drop ALL"
	case c["volumeMounts"] != nil:
		return "container has a volumeMount"
	case anyHas(pod["volumes"], "hostPath"):
		return "a volume is a hostPath"
	case pod["volumes"] != nil:
		return "pod has a volume"
	case hostFlag(pod["hostNetwork"]):
		return "hostNetwork is not false"
	case hostFlag(pod["hostPID"]):
		return "hostPID is not false"
	case hostFlag(pod["hostIPC"]):
		return "hostIPC is not false"
	case pod["imagePullSecrets"] != nil:
		return "imagePullSecrets is set"
	case secretRef(doc): // backstop: a secret reference outside envFrom and valueFrom
		return "a secretRef or secretKeyRef is set"
	}
	return ""
}
func TestCSRApproverCronJob(t *testing.T) {
	t.Parallel()
	if docs := decodeDocs(t, csrApproverFile); len(docs) != 1 {
		t.Fatalf("%s holds %d documents, want 1", csrApproverFile, len(docs))
	}
	for _, tc := range []struct{ name, mut, want any }{
		{"shipped file has no fault", func(map[string]any) {}, ""},
		{"not suspended", func(d map[string]any) { d["spec"].(map[string]any)["suspend"] = false }, "spec.suspend is not true"},
		{"concurrency allowed", func(d map[string]any) { d["spec"].(map[string]any)["concurrencyPolicy"] = "Allow" }, "concurrencyPolicy is not Forbid"},
		{"no activeDeadlineSeconds", func(d map[string]any) {
			delete(d["spec"].(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any), "activeDeadlineSeconds")
		}, "schedule, startingDeadlineSeconds, activeDeadlineSeconds or backoffLimit is wrong"},
	} {
		t.Run(tc.name.(string), func(t *testing.T) {
			t.Parallel()
			doc := decodeDocs(t, csrApproverFile)[0]
			tc.mut.(func(map[string]any))(doc)
			if p := csrApproverProblem(doc); p != tc.want {
				t.Fatalf("%s (%s): problem = %q, want %q", csrApproverFile, tc.name, p, tc.want)
			}
		})
	}
}
