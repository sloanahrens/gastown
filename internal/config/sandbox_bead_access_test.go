package config

import (
	"testing"
)

// bead_access names where a seat's task lives: dolt is the bead store, files is
// the no-bead-access mode, unset is valid (WithDefaults fills it as files), and
// any other value is refused with an error naming the profile and the key. A
// valid profile's mode after WithDefaults is read with it (gt-1m0kb, gt-dy02ob).
func TestSandboxProfileBeadAccess(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		profile SandboxProfile
		want    string // BeadAccess after WithDefaults; unused when wantErr is set
		wantErr string // the exact error; "" means valid
	}{
		{
			name:    "unset validates and defaults to files",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s"},
			want:    SandboxBeadAccessFiles,
		},
		{
			name:    "dolt validates and is kept",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessDolt},
			want:    SandboxBeadAccessDolt,
		},
		{
			name:    "files validates and is kept",
			profile: SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: SandboxBeadAccessFiles},
			want:    SandboxBeadAccessFiles,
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
				if got := tc.profile.WithDefaults().BeadAccess; got != tc.want {
					t.Fatalf("WithDefaults().BeadAccess = %q, want %q", got, tc.want)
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

// A profile that names no bead_access gets file mode from WithDefaults and
// validates, and an explicit dolt, the rollback, is kept as dolt (gt-dy02ob).
// It fails if WithDefaults fills dolt for the unset row.
func TestNoBeadAccessDefaultIsFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  string
		want string
	}{
		{name: "unset profile defaults to files", want: SandboxBeadAccessFiles},
		{name: "explicit dolt is kept", set: SandboxBeadAccessDolt, want: SandboxBeadAccessDolt},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", BeadAccess: tc.set}
			defaulted := profile.WithDefaults()
			if defaulted.BeadAccess != tc.want {
				t.Fatalf("WithDefaults().BeadAccess = %q, want %q", defaulted.BeadAccess, tc.want)
			}
			if err := defaulted.Validate("gastown"); err != nil {
				t.Fatalf("Validate of the defaulted profile: %v", err)
			}
		})
	}
}
