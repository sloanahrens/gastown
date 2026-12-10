package cmd

import (
	"strings"
	"testing"
)

func TestClassifyDiff(t *testing.T) {
	t.Parallel()
	annotationOnly := `--- a/deploy.yaml
+++ b/deploy.yaml
@@ -2,2 +2,2 @@
-    kubectl.kubernetes.io/last-applied-configuration: |
-      {"metadata":{"labels":{"rev":"1"}}}
+    kubectl.kubernetes.io/last-applied-configuration: |
+      {"metadata":{"labels":{"rev":"2"}}}`
	tests := []struct {
		name    string
		out     string
		wantErr string
		exit    int
		want    planChange
	}{
		{"exit 0 with no output", "", "", 0, planChangeNone},
		{"exit 0 reads no output", "ignored", "", 0, planChangeNone},
		{"only last-applied blocks", annotationOnly, "", 1, planChangeAnnotation},
		{"a replicas change", annotationOnly + "\n-  replicas: 1\n+  replicas: 2", "", 1, planChangeSpec},
		{"an image change in its own hunk", annotationOnly + "\n@@ -20,3 +20,3 @@\n-        image: old\n+        image: new", "", 1, planChangeSpec},
		{"a sibling annotation key", annotationOnly + "\n-    note: old\n+    note: new", "", 1, planChangeSpec},
		{"headers and context only", "--- a/deploy.yaml\n+++ b/deploy.yaml\n@@ -1,3 +1,3 @@\n metadata:\n   name: daemon", "", 1, planChangeSpec},
		{"exit 1 with no output", "", "", 1, planChangeSpec},
		{"a failed diff", "boom from kubectl", "exited 2", 2, ""},
		{"a NUL in the output", "a\x00b", "NUL", 1, ""},
		{"output that is not UTF-8", "a\xffb", "UTF-8", 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := classifyDiff(tt.exit, tt.out)
			if tt.wantErr == "" {
				if err != nil || got != tt.want {
					t.Fatalf("exit %d: got (%q, %v), want %q", tt.exit, got, err, tt.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || got != "" || strings.Contains(err.Error(), tt.out) {
				t.Fatalf("exit %d: got (%q, %v), want an error holding %q, no class and no output", tt.exit, got, err, tt.wantErr)
			}
		})
	}
}
