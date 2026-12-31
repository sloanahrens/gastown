package cmd

import "testing"

// TestJevHasSpendAndNoRetiredSubcommands holds that the retired scorecard and
// requests subcommands are gone while spend stays. Requests has no writer left,
// so its reader went with it.
//
//testpolicy:allow parallel — it reads the shared cobra tree, whose first Commands() call sorts it in place.
func TestJevHasSpendAndNoRetiredSubcommands(t *testing.T) {
	names := map[string]bool{}
	for _, sub := range jevCmd.Commands() {
		names[sub.Name()] = true
	}
	for _, retired := range []string{"scorecard", "requests"} {
		if names[retired] {
			t.Errorf("gt jev still registers the retired %s subcommand", retired)
		}
	}
	if !names["spend"] {
		t.Error(`gt jev no longer registers "spend"`)
	}
}
