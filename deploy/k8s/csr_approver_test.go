package k8s

import "testing"

const csrApproverFile = "csr-approver.yaml"

// csrApproverProblem returns the first fault in doc, or "" when doc is valid.
func csrApproverProblem(doc map[string]any) string {
	m := func(v any) map[string]any { x, _ := v.(map[string]any); return x }
	spec := m(doc["spec"])
	js := m(m(spec["jobTemplate"])["spec"])
	var c map[string]any
	if cs, _ := m(m(js["template"])["spec"])["containers"].([]any); len(cs) == 1 {
		c = m(cs[0])
	}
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
	case m(c["securityContext"])["allowPrivilegeEscalation"] != false || len(drop) != 1 || drop[0] != "ALL":
		return "securityContext does not set allowPrivilegeEscalation false and drop ALL"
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
