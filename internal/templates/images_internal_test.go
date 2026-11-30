package templates

import (
	"strings"
	"testing"
)

// TestImagePinDurabilityDindImagesArePinned is a table over the engine
// references: each equals the full reference its own repository and digest
// name. The daemon's engine and the sweep sidecar are the town's mirror
// reference, while the scratch forge's own engine runs Docker Hub's image, so
// its stack names no forge host (gt-1mhhh8, gt-52wb33).
//
// Mutation: point any reference at another repository or digest, and its row
// goes red; split DindImage from SweepDindImage and the equality check goes
// red.
func TestImagePinDurabilityDindImagesArePinned(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ref  string
		want string
	}{
		{
			name: "DindImage",
			ref:  DindImage,
			want: "forgejo:3000/bot-registry/docker-mirror@sha256:4841370c4591cb771614a7766d4a539ea0d36ea437a960f652e947c1b13962fc",
		},
		{
			name: "SweepDindImage",
			ref:  SweepDindImage,
			want: "forgejo:3000/bot-registry/docker-mirror@sha256:4841370c4591cb771614a7766d4a539ea0d36ea437a960f652e947c1b13962fc",
		},
		{
			name: "ScratchForgeDindImage",
			ref:  ScratchForgeDindImage,
			want: "registry-1.docker.io/library/docker:28.5-dind@sha256:2a232a42256f70d78e3cc5d2b5d6b3276710a0de0596c145f627ecfae90282ac",
		},
	}
	for _, tt := range tests {
		if tt.ref != tt.want {
			t.Errorf("%s = %q, want the pinned reference %q", tt.name, tt.ref, tt.want)
		}
	}
	for _, ref := range DigestPinnedImages() {
		if strings.HasPrefix(ref, "docker.io/") {
			t.Errorf("pin %q names docker.io, which redirects and the pin check refuses", ref)
		}
	}
	if DindImage != SweepDindImage {
		t.Errorf("DindImage = %q, SweepDindImage = %q, want the one mirror reference", DindImage, SweepDindImage)
	}
}
