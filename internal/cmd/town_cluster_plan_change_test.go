package cmd

import (
	"slices"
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
	// adoptedHeader and adoptedBlock make a diff that adds an annotations map holding
	// only the last-applied block, as an object with no annotations gains when adopted.
	adoptedHeader := "--- a/np.yaml\n+++ b/np.yaml\n@@ -3,2 +3,5 @@\n   labels:\n+  annotations:\n"
	adoptedBlock := "+    kubectl.kubernetes.io/last-applied-configuration: |\n+      {\"metadata\":{\"labels\":{\"rev\":\"2\"}}}"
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
		{"an added annotations header holding only the last-applied block", adoptedHeader + adoptedBlock, "", 1, planChangeAnnotation},
		{"an added annotations header also holding a sibling key", adoptedHeader + adoptedBlock + "\n+    note: x", "", 1, planChangeSpec},
		{"an added annotations header followed by another key", adoptedHeader + "+    note: x\n" + adoptedBlock, "", 1, planChangeSpec},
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

func TestClusterShapePlanImageChanges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, diff string
		want       []string
	}{
		{"a container image change", "-        image: registry.example/gt:old\n+        image: registry.example/gt:new", []string{"- image: registry.example/gt:old", "+ image: registry.example/gt:new"}},
		{"an image list item", "+\t- image: registry.example/gt:new\n-\t- image: registry.example/gt:old", []string{"+ - image: registry.example/gt:new", "- - image: registry.example/gt:old"}},
		{"an image change beside an env change", "-        image: registry.example/gt:old\n+        image: registry.example/gt:new\n-          value: secret-old\n+          value: secret-new", []string{"- image: registry.example/gt:old", "+ image: registry.example/gt:new"}},
		{"a digest image change", "-        image: registry.example/gt@sha256:old\n+        image: registry.example/gt@sha256:new", []string{"- image: registry.example/gt@sha256:old", "+ image: registry.example/gt@sha256:new"}},
		{"a value that is one word with no colon", "-        image: plain\n+        image: registry.example/gt:new", []string{"+ image: registry.example/gt:new"}},
		{"a value that is not one word", "-        image: registry.example/gt:old\n+        image: registry.example/gt:new default\n+        image: two: words", []string{"- image: registry.example/gt:old"}},
		{"no image line", "--- a/deploy.yaml\n+++ b/deploy.yaml\n@@ -1,2 +1,2 @@\n-  replicas: 1\n+  replicas: 2\n-        imagePullPolicy: Always\n+        imagePullPolicy: IfNotPresent\n         image: registry.example/gt:same", nil},
		{"trailing spaces are trimmed", "-        image: registry.example/gt:old  \r\n+        image: registry.example/gt:new  ", []string{"- image: registry.example/gt:old", "+ image: registry.example/gt:new"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := planImageChanges(tt.diff); !slices.Equal(got, tt.want) {
				t.Fatalf("planImageChanges() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestClusterShapePlanResourceChanges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, diff string
		want       []string
	}{
		{"a memory and cpu change", "-          memory: 512Mi\n+          memory: 1Gi\n-          cpu: 250m\n+          cpu: 500m",
			[]string{"- memory: 512Mi", "+ memory: 1Gi", "- cpu: 250m", "+ cpu: 500m"}},
		{"a quoted memory and cpu change", "-          memory: \"512Mi\"\n+          memory: \"1Gi\"\n-          cpu: \"250m\"\n+          cpu: \"500m\"",
			[]string{`- memory: "512Mi"`, `+ memory: "1Gi"`, `- cpu: "250m"`, `+ cpu: "500m"`}},
		{"decimal, bare and storage quantities", "-          ephemeral-storage: 1Gi\n+          ephemeral-storage: 1.5Gi\n+          storage: 10\n+          cpu: 0.5\n-          memory: 256k\n+          memory: 2T",
			[]string{"- ephemeral-storage: 1Gi", "+ ephemeral-storage: 1.5Gi", "+ storage: 10", "+ cpu: 0.5", "- memory: 256k", "+ memory: 2T"}},
		{"a memory whose value is one word", "-          memory: unlimited\n+          memory: high", nil},
		{"a memory whose value is two words", "-          memory: plenty of memory\n+          memory: two words", nil},
		{"an env value line", "-          value: 512Mi\n+          value: 1Gi", nil},
		{"an unchanged context line", "           memory: 512Mi\n           cpu: 250m", nil},
		{"a diff header line", "--- a/deploy.yaml\n+++ b/deploy.yaml", nil},
		{"a value with a trailing token", "-          memory: 512Mi # note\n+          memory: 1Gi token", nil},
		{"a key that merely holds memory", "-          notmemory: 512Mi\n+          memory-x: 1Gi", nil},
		{"trailing spaces are trimmed", "-          memory: 512Mi \r\n+          cpu: 500m  ",
			[]string{"- memory: 512Mi", "+ cpu: 500m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := planResourceChanges(tt.diff); !slices.Equal(got, tt.want) {
				t.Fatalf("planResourceChanges() = %q, want %q", got, tt.want)
			}
		})
	}
}
