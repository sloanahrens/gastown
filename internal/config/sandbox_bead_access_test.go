package config

import (
	"testing"
)

// bead_access: files is the only value a profile may state, and unset loads
// too. Any other value, dolt included, is refused naming the profile (gt-v25tch).
func TestSandboxProfileBeadAccess(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		profile SandboxProfile
		wantErr string // the exact error; "" means valid
	}{
		{
			name:    "unset validates",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s"},
		},
		{
			name:    "files validates",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessFiles},
		},
		{
			name:    "dolt is refused naming the profile and want files",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "dolt"},
			wantErr: `sandboxes.gastown.bead_access "dolt": want files`,
		},
		{
			name:    "an unknown value is refused naming the profile and the key",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "beads"},
			wantErr: `sandboxes.gastown.bead_access "beads": want files`,
		},
		{
			name:    "the value is case-sensitive",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "Files"},
			wantErr: `sandboxes.gastown.bead_access "Files": want files`,
		},
		{
			name:    "a near miss is refused",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "file"},
			wantErr: `sandboxes.gastown.bead_access "file": want files`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.profile.Validate("gastown")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Validate = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
