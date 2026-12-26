package imagevalues_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// TestPinned holds the reference a sandbox creates for the polecat image: a
// tagged polecat ref is pinned to the digest recorded for the running commit,
// and every refusal answers an empty reference naming its inputs.
func TestPinned(t *testing.T) {
	t.Parallel()
	repo := testRegistry.Repo(imagevalues.PolecatImage)
	tagged, digestRef := repo+":dev", repo+"@"+testDigest
	other := testRegistry.Repo(imagevalues.DaemonImage) + ":dev"
	badValues := testValues()
	badValues.Polecat = repo + "@sha256:short"
	commitRecorded := "commit " + strconv.Quote(testCommit)
	rows := []struct {
		name, ref, running, want, recorded string
		values                             imagevalues.Values
		found                              bool
	}{
		{"tagged polecat with host and port", tagged, testCommit[:12], digestRef, "", testValues(), true},
		{"seven-character running commit", tagged, testCommit[:7], digestRef, "", testValues(), true},
		{"digest ref", digestRef, testCommit[:12], digestRef, "", testValues(), true},
		{"digest ref with no values", digestRef, testCommit[:12], digestRef, "", imagevalues.Values{}, false},
		{"another image", other, testCommit[:12], other, "", testValues(), true},
		{"no values", tagged, testCommit[:12], "", "none recorded", imagevalues.Values{}, false},
		{"different commit", tagged, "fedcba987654", "", commitRecorded, testValues(), true},
		{"empty running commit", tagged, "", "", commitRecorded, testValues(), true},
		{"short running commit", tagged, testCommit[:6], "", commitRecorded, testValues(), true},
		{"bad recorded digest", tagged, testCommit[:12], "", commitRecorded, badValues, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := imagevalues.Pinned(row.values, row.found, row.ref, row.running)
			if row.want != "" {
				if err != nil || got != row.want {
					t.Fatalf("Pinned = (%q, %v), want %q", got, err, row.want)
				}
				return
			}
			parts := []string{strconv.Quote(row.ref), "running commit " + strconv.Quote(row.running), "recorded " + row.recorded}
			if err == nil || got != "" {
				t.Fatalf("Pinned = (%q, %v), want an error and an empty reference", got, err)
			}
			for _, part := range parts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("Pinned error = %q, want it to name %s", err, part)
				}
			}
		})
	}
}
