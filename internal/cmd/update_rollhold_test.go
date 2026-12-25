package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/update"
)

type rollHoldDriver struct {
	town    string
	rootErr error
}

func (d rollHoldDriver) cmd(t *testing.T, actor string, release bool, args ...string) (string, error) {
	t.Helper()
	seams := updateRollHoldSeams{
		FindTownRoot: func() (string, error) { return d.town, d.rootErr },
		Environ:      func(string) string { return actor },
	}
	var out bytes.Buffer
	c := newUpdateRollHoldCmd(seams, release)
	c.SetOut(&out)
	c.SetArgs(args)
	c.SilenceErrors = true
	err := c.Execute()
	return out.String(), err
}

func TestUpdateRollHoldCommands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T, d rollHoldDriver)
	}{
		{"hold writes owner and reason", func(t *testing.T, d rollHoldDriver) {
			out, err := d.cmd(t, "operator", false, "--reason", "deployer sitting")
			h, ok, rerr := update.ReadRollHold(d.town)
			if err != nil || rerr != nil || !ok || h.Owner != "operator" || h.Reason != "deployer sitting" || !strings.Contains(out, "roll hold set by operator: deployer sitting") {
				t.Fatalf("hold = (%q, %v), record (%+v, %v, %v), want owner and reason", out, err, h, ok, rerr)
			}
		}},
		{"a second hold is refused and keeps the first record", func(t *testing.T, d rollHoldDriver) {
			if _, err := d.cmd(t, "operator", false, "--reason", "first"); err != nil {
				t.Fatalf("first hold: %v", err)
			}
			first, ok, rerr := update.ReadRollHold(d.town)
			if rerr != nil || !ok {
				t.Fatalf("first record = (%+v, %v, %v), want present", first, ok, rerr)
			}
			if _, err := d.cmd(t, "other", false, "--reason", "second"); err == nil || !strings.Contains(err.Error(), "create roll hold") {
				t.Fatalf("second hold = %v, want create refusal", err)
			}
			got, ok, rerr := update.ReadRollHold(d.town)
			if rerr != nil || !ok || got.Owner != first.Owner || got.Reason != first.Reason || !got.Since.Equal(first.Since) {
				t.Fatalf("record after second hold = (%+v, %v, %v), want %+v", got, ok, rerr, first)
			}
		}},
		{"release removes the hold and says so", func(t *testing.T, d rollHoldDriver) {
			if _, err := d.cmd(t, "operator", false, "--reason", "deployer sitting"); err != nil {
				t.Fatalf("hold: %v", err)
			}
			out, err := d.cmd(t, "", true)
			_, ok, rerr := update.ReadRollHold(d.town)
			if err != nil || rerr != nil || !strings.Contains(out, "released") || ok {
				t.Fatalf("release = (%q, %v), record ok %v err %v, want released", out, err, ok, rerr)
			}
		}},
		{"release with none says none", func(t *testing.T, d rollHoldDriver) {
			out, err := d.cmd(t, "", true)
			if err != nil || !strings.Contains(out, "no roll hold") {
				t.Fatalf("release with none = (%q, %v), want none reported", out, err)
			}
		}},
		{"empty actor refuses and writes nothing", func(t *testing.T, d rollHoldDriver) {
			_, err := d.cmd(t, "", false, "--reason", "deployer sitting")
			_, ok, rerr := update.ReadRollHold(d.town)
			if err == nil || !strings.Contains(err.Error(), "empty owner") || rerr != nil || ok {
				t.Fatalf("empty actor hold = %v, record ok %v err %v, want empty owner refusal", err, ok, rerr)
			}
		}},
		{"blank reason refuses and writes nothing", func(t *testing.T, d rollHoldDriver) {
			_, err := d.cmd(t, "operator", false, "--reason", " ")
			_, ok, rerr := update.ReadRollHold(d.town)
			if err == nil || !strings.Contains(err.Error(), "empty reason") || rerr != nil || ok {
				t.Fatalf("blank reason hold = %v, record ok %v err %v, want empty reason refusal", err, ok, rerr)
			}
		}},
		{"unremovable hold refuses release", func(t *testing.T, d rollHoldDriver) {
			if _, err := d.cmd(t, "operator", false, "--reason", "deployer sitting"); err != nil {
				t.Fatalf("hold: %v", err)
			}
			entries, err := os.ReadDir(update.Dir(d.town))
			if err != nil || len(entries) != 1 {
				t.Fatalf("update dir entries = %v, %v, want one hold file", entries, err)
			}
			path := filepath.Join(update.Dir(d.town), entries[0].Name())
			if err := os.Remove(path); err != nil {
				t.Fatalf("replace hold file: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(path, "child"), 0o700); err != nil {
				t.Fatalf("make the hold a directory: %v", err)
			}
			if _, err := d.cmd(t, "", true); err == nil || !strings.Contains(err.Error(), "remove roll hold") {
				t.Fatalf("release of an unremovable hold = %v, want removal refusal", err)
			}
		}},
		{"outside a town refuses", func(t *testing.T, d rollHoldDriver) {
			d.rootErr = os.ErrNotExist
			if _, err := d.cmd(t, "operator", false, "--reason", "x"); err == nil || !strings.Contains(err.Error(), "town root") {
				t.Fatalf("hold outside a town = %v, want town root refusal", err)
			}
			if _, err := d.cmd(t, "", true); err == nil || !strings.Contains(err.Error(), "town root") {
				t.Fatalf("release outside a town = %v, want town root refusal", err)
			}
		}},
		{"hold help says a second hold is refused", func(t *testing.T, d rollHoldDriver) {
			out, err := d.cmd(t, "", false, "--help")
			if err != nil || !strings.Contains(out, "second hold") {
				t.Fatalf("hold help = (%q, %v), want the second-hold refusal named", out, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, rollHoldDriver{town: t.TempDir()})
		})
	}
}
