package config

import (
	"testing"
)

// bead_access names where a seat's task lives: dolt is the bead store, files is
// the no-bead-access mode, unset is valid (WithDefaults fills it as files), and
// any other value is refused with an error naming the profile and the key
// (gt-1m0kb).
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
			name:    "dolt validates",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessDolt},
		},
		{
			name:    "files validates",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessFiles},
		},
		{
			name:    "an unknown value is refused naming the profile and the key",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "beads"},
			wantErr: `sandboxes.gastown.bead_access "beads": want dolt or files`,
		},
		{
			name:    "the value is case-sensitive",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "Files"},
			wantErr: `sandboxes.gastown.bead_access "Files": want dolt or files`,
		},
		{
			name:    "a near miss is refused",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: "file"},
			wantErr: `sandboxes.gastown.bead_access "file": want dolt or files`,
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

// A reader that takes BeadAccess after WithDefaults always sees a mode: unset
// arrives as the files default and a set value survives, so no read can carry
// the empty string into a session profile (gt-jwg5ff).
func TestSandboxProfileWithDefaultsFillsBeadAccess(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  string
	}{
		{name: "unset becomes the files default"},
		{name: "dolt survives", set: SandboxBeadAccessDolt},
		{name: "files survives", set: SandboxBeadAccessFiles},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.set
			if want == "" {
				want = SandboxBeadAccessFiles
			}
			if got := (SandboxProfile{BeadAccess: tc.set}).WithDefaults().BeadAccess; got != want {
				t.Fatalf("WithDefaults().BeadAccess = %q, want %q", got, want)
			}
		})
	}
}

// A profile that names no bead_access gets file mode from WithDefaults, and the
// defaulted profile is valid (gt-dy02ob). It fails if WithDefaults fills dolt.
func TestNoBeadAccessUnsetProfileValidatesAsFiles(t *testing.T) {
	t.Parallel()
	profile := SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s"}
	defaulted := profile.WithDefaults()
	if defaulted.BeadAccess != SandboxBeadAccessFiles {
		t.Fatalf("WithDefaults().BeadAccess = %q, want %q", defaulted.BeadAccess, SandboxBeadAccessFiles)
	}
	if err := defaulted.Validate("gastown"); err != nil {
		t.Fatalf("Validate of the defaulted profile: %v", err)
	}
}

// An explicit dolt is the rollback and survives WithDefaults unchanged (gt-dy02ob).
func TestNoBeadAccessExplicitDoltIsKept(t *testing.T) {
	t.Parallel()
	profile := SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessDolt}
	defaulted := profile.WithDefaults()
	if defaulted.BeadAccess != SandboxBeadAccessDolt {
		t.Fatalf("WithDefaults().BeadAccess = %q, want %q", defaulted.BeadAccess, SandboxBeadAccessDolt)
	}
	if err := defaulted.Validate("gastown"); err != nil {
		t.Fatalf("Validate of the dolt profile: %v", err)
	}
}
