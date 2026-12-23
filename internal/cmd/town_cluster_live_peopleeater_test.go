package cmd

import (
	"strings"
	"testing"
)

// TestLivePeopleEaterImage holds the reader to its image, absence and refusals.
func TestLivePeopleEaterImage(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, deploy, want, wantErr string }{
		{name: "no object", deploy: `null`},
		{name: "the container's image", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"people-eater","image":"pe@sha256:1"}]}}}}`, want: "pe@sha256:1"},
		{name: "no people-eater container", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon","image":"d@sha256:1"}]}}}}`, wantErr: `"people-eater" container is absent`},
		{name: "a container with no image", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"people-eater"}]}}}}`, wantErr: `"people-eater" container is absent, or has no image string`},
		{name: "a container with an empty image", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"people-eater","image":""}]}}}}`, wantErr: `"people-eater" container is absent, or has no image string`},
		{name: "a container with a non-string image", deploy: `{"spec":{"template":{"spec":{"containers":[{"name":"people-eater","image":7}]}}}}`, wantErr: `"people-eater" container is absent, or has no image string`},
		{name: "a malformed containers field", deploy: `{"spec":{"template":{"spec":{"containers":"people-eater"}}}}`, wantErr: "spec.template.spec.containers is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := livePeopleEaterImage(liveDecoded(t, tc.deploy))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != "" {
					t.Fatalf("livePeopleEaterImage() = %q, %v; want an error containing %q and no image", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("livePeopleEaterImage() = %q, %v; want %q, no error", got, err, tc.want)
			}
		})
	}
}
