package cmd

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/update"
)

func TestUpdateRollHoldCommands(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	actor, townErr := "", error(nil)
	seams := updateRollHoldSeams{
		FindTownRoot: func() (string, error) { return town, townErr },
		Environ:      func(string) string { return actor },
	}
	run := func(release bool, args ...string) (string, error) {
		var out bytes.Buffer
		c := newUpdateRollHoldCmd(seams, release)
		c.SetOut(&out)
		c.SetArgs(args)
		c.SilenceErrors = true
		return out.String(), c.Execute()
	}
	actor = "operator"
	_, err := run(false, "--reason", "deployer sitting")
	h, ok, rerr := update.ReadRollHold(town)
	if err != nil || rerr != nil || !ok || h.Owner != "operator" || h.Reason != "deployer sitting" {
		t.Fatalf("hold = %v, record (%+v, %v, %v), want owner and reason", err, h, ok, rerr)
	}
	if out, err := run(true); err != nil || !strings.Contains(out, "released") {
		t.Fatalf("release = (%q, %v), want released", out, err)
	} else if _, ok, _ := update.ReadRollHold(town); ok {
		t.Fatal("release left the hold in place")
	}
	if out, err := run(true); err != nil || !strings.Contains(out, "no roll hold") {
		t.Fatalf("release with none = (%q, %v), want none reported", out, err)
	}
	for _, tc := range []struct{ actor, reason string }{{"", "x"}, {"operator", " "}} {
		actor = tc.actor
		if _, err := run(false, "--reason", tc.reason); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("hold by %q with reason %q = %v, want empty refusal", tc.actor, tc.reason, err)
		}
	}
	if _, ok, _ := update.ReadRollHold(town); ok {
		t.Error("a refused hold wrote the record")
	}
	if err := os.MkdirAll(update.Dir(town)+"/roll-hold.json/child", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := run(true); err == nil {
		t.Error("release of an unremovable hold succeeded")
	}
	townErr = os.ErrNotExist
	if _, err := run(false, "--reason", "x"); err == nil {
		t.Error("hold outside a town succeeded")
	}
	if _, err := run(true); err == nil {
		t.Error("release outside a town succeeded")
	}
}
