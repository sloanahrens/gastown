package cmd

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestLostRecordKeys: a recorded key the join clears is named; a key that stays,
// changes or was never recorded is not.
func TestLostRecordKeys(t *testing.T) {
	t.Parallel()
	t.Run("an unlisted key lost", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		old.peopleEaterImage = "pe@sha256:3"
		joined := renderFlagsFixture()
		if got, want := lostRecordKeys(old, joined), []string{"people_eater_image"}; !slices.Equal(got, want) {
			t.Errorf("lostRecordKeys = %q, want %q", got, want)
		}
	})
	t.Run("two unlisted keys lost are sorted", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		old.peopleEaterImage = "pe@sha256:3"
		joined := renderFlagsFixture()
		joined.trackerBackupImage = ""
		if got, want := lostRecordKeys(old, joined), []string{"people_eater_image", "tracker_backup_image"}; !slices.Equal(got, want) {
			t.Errorf("lostRecordKeys = %q, want %q", got, want)
		}
	})
	t.Run("a listed key cleared is not lost", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		joined := renderFlagsFixture()
		joined.dir, joined.out = "", ""
		if got := lostRecordKeys(old, joined); len(got) != 0 {
			t.Errorf("lostRecordKeys = %q, want none: dir and out are cleared by the join", got)
		}
	})
	t.Run("a key still live is not lost", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		old.peopleEaterImage = "pe@sha256:3"
		joined := renderFlagsFixture()
		joined.peopleEaterImage = "pe@sha256:3"
		if got := lostRecordKeys(old, joined); len(got) != 0 {
			t.Errorf("lostRecordKeys = %q, want none: people_eater_image is still set", got)
		}
	})
	t.Run("a changed value is not lost", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		joined := renderFlagsFixture()
		joined.polecatImage = "registry.example.test/gastown/polecat@sha256:" + strings.Repeat("9", 64)
		if got := lostRecordKeys(old, joined); len(got) != 0 {
			t.Errorf("lostRecordKeys = %q, want none: polecat_image is set in both", got)
		}
	})
	t.Run("a key the old record never held is not lost", func(t *testing.T) {
		t.Parallel()
		old := renderFlagsFixture()
		joined := renderFlagsFixture()
		joined.peopleEaterImage = "pe@sha256:3"
		if got := lostRecordKeys(old, joined); len(got) != 0 {
			t.Errorf("lostRecordKeys = %q, want none: the old record never held people_eater_image", got)
		}
	})
}

// TestRecordLiveClearedKeysAreRecordKeys: each cleared key is a json tag of
// renderFlagsRecord and each has a reason. The tags are read, not an encode,
// because omitempty hides a zero field.
func TestRecordLiveClearedKeysAreRecordKeys(t *testing.T) {
	t.Parallel()
	recordKeys := map[string]bool{}
	typ := reflect.TypeOf(renderFlagsRecord{})
	for i := range typ.NumField() {
		if key, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ","); key != "" && key != "-" {
			recordKeys[key] = true
		}
	}
	for _, c := range recordLiveCleared {
		if !recordKeys[c.key] {
			t.Errorf("recordLiveCleared names %q, which is no json key of renderFlagsRecord", c.key)
		}
		if strings.TrimSpace(c.reason) == "" {
			t.Errorf("recordLiveCleared gives %q no reason", c.key)
		}
	}
}
