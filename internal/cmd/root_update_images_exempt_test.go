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

	prune := lookupCommand(rootCmd, []string{"update", "images", "prune"})
	if prune == nil {
		t.Fatal("lookupCommand update images prune = nil, want prune")
	}
	if prune.Name() != "prune" {
		t.Fatalf("lookupCommand update images prune returned %q, want prune", prune.Name())
	}
	images := lookupCommand(rootCmd, []string{"update", "images"})
	if images == nil {
		t.Fatal("lookupCommand update images = nil, want images")
	}
	if images.Name() != "images" {
		t.Fatalf("lookupCommand update images returned %q, want images", images.Name())
	}
	update := lookupCommand(rootCmd, []string{"update"})
	if update == nil {
		t.Fatal("lookupCommand update = nil, want update")
	}
	if update.Name() != "update" {
		t.Fatalf("lookupCommand update returned %q, want update", update.Name())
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
