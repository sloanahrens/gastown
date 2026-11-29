package templates

import "testing"

// TestImagePinDurabilityDindImagesArePinned is a table over the two engine
// references: each equals the full reference its own repository and digest
// name. The sweep sidecar's reference is the town's mirror (gt-mkz6uw), while
// the daemon's engine keeps the upstream one until gt-1mhhh8 moves it too.
//
// Mutation: point either reference at another repository or digest, and its
// row goes red.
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
			want: "data.forgejo.org/oci/docker@sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c",
		},
		{
			name: "SweepDindImage",
			ref:  SweepDindImage,
			want: "forgejo:3000/bot-registry/docker-mirror@sha256:4841370c4591cb771614a7766d4a539ea0d36ea437a960f652e947c1b13962fc",
		},
	}
	for _, tt := range tests {
		if tt.ref != tt.want {
			t.Errorf("%s = %q, want the pinned reference %q", tt.name, tt.ref, tt.want)
		}
	}
}
