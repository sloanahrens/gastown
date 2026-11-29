package daemon

import (
	"bytes"
	"os"
	"testing"
)

// TestSecretsManifestEmbedded holds the embedded manifest to secrets.yaml on
// disk: an embed directive that names another file fails here (gt-fe2e9b).
// The second row checks the comparison can come out unequal, so a manifest
// that matched nothing cannot pass the first row by accident.
func TestSecretsManifestEmbedded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file string
		wantEqual  bool
	}{
		{name: "secrets.yaml is the embedded manifest", file: "secrets.yaml", wantEqual: true},
		{name: "doc.go is not the embedded manifest", file: "doc.go", wantEqual: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			disk, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("read %s: %v", tc.file, err)
			}
			if got := bytes.Equal(SecretsManifest, disk); got != tc.wantEqual {
				t.Fatalf("SecretsManifest equal to %s = %v, want %v (manifest %d bytes, %s %d bytes)",
					tc.file, got, tc.wantEqual, len(SecretsManifest), tc.file, len(disk))
			}
		})
	}
}
