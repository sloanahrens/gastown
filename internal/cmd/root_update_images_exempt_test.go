package cmd

import (
	"testing"
)

// TestUpdateImagesCommandsAreBeadsExempt pins that `gt update images` and its
// prune subcommand skip the root bd version probe. The registry prune Job runs
// them where bd cannot report a version, and no command under them calls bd.
// The parent update command keeps the check.
func TestUpdateImagesCommandsAreBeadsExempt(t *testing.T) {
	t.Parallel()

	prune, _, err := rootCmd.Find([]string{"update", "images", "prune"})
	if err != nil {
		t.Fatalf("find update images prune: %v", err)
	}
	if prune.Name() != "prune" {
		t.Fatalf("find update images prune returned %q, want prune", prune.Name())
	}
	images, _, err := rootCmd.Find([]string{"update", "images"})
	if err != nil {
		t.Fatalf("find update images: %v", err)
	}
	if images.Name() != "images" {
		t.Fatalf("find update images returned %q, want images", images.Name())
	}
	update, _, err := rootCmd.Find([]string{"update"})
	if err != nil {
		t.Fatalf("find update: %v", err)
	}
	if update.Name() != "update" {
		t.Fatalf("find update returned %q, want update", update.Name())
	}
	if !isCommandOrAncestorExempt(images, beadsExemptCommands) {
		t.Error("gt update images must skip the bd version check: the prune Job runs it where bd cannot report a version")
	}
	if !isCommandOrAncestorExempt(prune, beadsExemptCommands) {
		t.Error("gt update images prune must skip the bd version check: the prune Job runs it where bd cannot report a version")
	}
	if isCommandOrAncestorExempt(update, beadsExemptCommands) {
		t.Error("gt update must keep the bd version check")
	}
}
