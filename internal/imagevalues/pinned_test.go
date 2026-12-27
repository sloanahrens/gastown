package imagevalues_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// TestPinned holds the reference a sandbox creates for the polecat image: a
// tagged polecat ref is pinned to the digest recorded for the running pod,
// keeping its registry host and port, and every refusal answers an empty
// reference naming its inputs.
func TestPinned(t *testing.T) {
	t.Parallel()
	repo := testRegistry.Repo(imagevalues.PolecatImage)
	tagged, digestRef := repo+":dev", repo+"@"+testDigest
	other := testRegistry.Repo(imagevalues.DaemonImage) + ":dev"
	recorded := testRegistry.Ref(imagevalues.PolecatImage, testDigest)
	notDigest := "not a digest reference of the polecat image"
	rows := []struct {
		name, recorded, ref, want, errPart string
	}{
		{"tagged polecat with host and port", recorded, tagged, digestRef, ""},
		{"trailing newline", recorded + "\n", tagged, digestRef, ""},
		{"digest ref", recorded, digestRef, digestRef, ""},
		{"another image", recorded, other, other, ""},
		{"empty recorded", "", tagged, "", "the recorded reference is empty"},
		{"no digest", repo, tagged, "", notDigest},
		{"another image recorded", testRegistry.Ref(imagevalues.DaemonImage, testDigest), tagged, "", notDigest},
		{"bad digest", repo + "@sha256:short", tagged, "", notDigest},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := imagevalues.Pinned(row.recorded, row.ref)
			if row.errPart == "" {
				if err != nil || got != row.want {
					t.Fatalf("Pinned = (%q, %v), want %q", got, err, row.want)
				}
				return
			}
			if err == nil || got != "" {
				t.Fatalf("Pinned = (%q, %v), want an error and an empty reference", got, err)
			}
			for _, part := range []string{strconv.Quote(row.ref), row.errPart} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("Pinned error = %q, want it to name %s", err, part)
				}
			}
		})
	}
}
