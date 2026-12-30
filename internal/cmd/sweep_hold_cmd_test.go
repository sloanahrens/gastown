package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/update"
)

type sweepHoldDriver struct {
	town    string
	rootErr error
	now     time.Time
	actor   string
}

func (d sweepHoldDriver) run(t *testing.T, release bool, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := newSweepHoldCmd(sweepHoldSeams{
		FindTownRoot: func() (string, error) { return d.town, d.rootErr },
		Environ:      func(string) string { return d.actor },
		Now:          func() time.Time { return d.now },
	}, release)
	c.SetOut(&out)
	c.SetArgs(args)
	c.SilenceErrors = true
	err := c.Execute()
	return out.String(), err
}

func TestSweepHoldCmd(t *testing.T) {
	t.Parallel()
	t.Run("hold writes owner, reason and end", func(t *testing.T) {
		t.Parallel()
		d := sweepHoldDriver{town: t.TempDir(), now: time.Now(), actor: "operator"}
		out, err := d.run(t, false, "--reason", "deployer sitting", "--for", "30m")
		h, ok, rerr := update.ReadSweepHold(d.town, d.now)
		want := "sweep hold set by operator until " + d.now.Add(30*time.Minute).Format(time.RFC3339) + ": deployer sitting\n"
		if err != nil || rerr != nil || !ok || h.Owner != "operator" || h.Reason != "deployer sitting" ||
			!h.Since.Equal(d.now) || !h.Until.Equal(d.now.Add(30*time.Minute)) || out != want {
			t.Fatalf("hold = (%q, %v), record (%+v, %v, %v), want %q", out, err, h, ok, rerr, want)
		}
	})
	t.Run("release lifts the hold", func(t *testing.T) {
		t.Parallel()
		d := sweepHoldDriver{town: t.TempDir(), now: time.Now(), actor: "operator"}
		if _, err := d.run(t, false, "--reason", "r", "--for", "30m"); err != nil {
			t.Fatalf("hold: %v", err)
		}
		out, err := d.run(t, true)
		_, ok, rerr := update.ReadSweepHold(d.town, d.now)
		if err != nil || rerr != nil || ok || !strings.Contains(out, "sweep hold released") {
			t.Fatalf("release = (%q, %v), record ok %v err %v, want released", out, err, ok, rerr)
		}
	})
	t.Run("release with none says none", func(t *testing.T) {
		t.Parallel()
		out, err := (sweepHoldDriver{town: t.TempDir(), now: time.Now()}).run(t, true)
		if err != nil || !strings.Contains(out, "no sweep hold was set") {
			t.Fatalf("release with none = (%q, %v), want none reported", out, err)
		}
	})
	for _, bad := range []struct {
		name, actor, want string
		args              []string
	}{
		{"missing actor", "", "empty owner", []string{"--reason", "r", "--for", "30m"}},
		{"missing reason", "operator", "empty reason", []string{"--for", "30m"}},
		{"missing duration", "operator", `required flag(s) "for"`, []string{"--reason", "r"}},
		{"invalid duration", "operator", `time: invalid duration "soon"`, []string{"--reason", "r", "--for", "soon"}},
		{"duration over 4h", "operator", "window exceeds", []string{"--reason", "r", "--for", "5h"}},
	} {
		t.Run(bad.name, func(t *testing.T) {
			t.Parallel()
			d := sweepHoldDriver{town: t.TempDir(), now: time.Now(), actor: bad.actor}
			_, err := d.run(t, false, bad.args...)
			_, ok, rerr := update.ReadSweepHold(d.town, d.now)
			if err == nil || !strings.Contains(err.Error(), bad.want) || rerr != nil || ok {
				t.Fatalf("err = %v, record ok %v err %v, want %q refusal and no record", err, ok, rerr, bad.want)
			}
		})
	}
	t.Run("unremovable hold refuses release", func(t *testing.T) {
		t.Parallel()
		d := sweepHoldDriver{town: t.TempDir(), now: time.Now()}
		path := filepath.Join(update.Dir(d.town), "sweep-hold.json")
		if err := os.MkdirAll(filepath.Join(path, "child"), 0o700); err != nil {
			t.Fatalf("make the hold a directory: %v", err)
		}
		if _, err := d.run(t, true); err == nil || !strings.Contains(err.Error(), "remove sweep hold") {
			t.Fatalf("release of an unremovable hold = %v, want removal refusal", err)
		}
	})
	t.Run("outside a town refuses", func(t *testing.T) {
		t.Parallel()
		d := sweepHoldDriver{town: t.TempDir(), rootErr: os.ErrNotExist, now: time.Now(), actor: "operator"}
		if _, err := d.run(t, false, "--reason", "r", "--for", "30m"); err == nil || !strings.Contains(err.Error(), "town root") {
			t.Fatalf("hold outside a town = %v, want town root refusal", err)
		}
	})
	t.Run("help names the daemon host", func(t *testing.T) {
		t.Parallel()
		d := sweepHoldDriver{town: t.TempDir(), now: time.Now()}
		for _, release := range []bool{false, true} {
			if out, err := d.run(t, release, "--help"); err != nil || !strings.Contains(out, "where the daemon runs") {
				t.Fatalf("release=%v help = (%q, %v), want the daemon host named", release, out, err)
			}
		}
	})
}

func TestSweepHoldHelpSaysTheSweepObeysTheHold(t *testing.T) {
	t.Parallel()
	d := sweepHoldDriver{town: t.TempDir(), now: time.Now()}
	out, err := d.run(t, false, "--help")
	if err != nil {
		t.Fatalf("hold --help: %v", err)
	}
	for _, want := range []string{
		"While the hold is set the daemon's tier sweep starts no cycle, due or early",
		"a cycle already running finishes",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("hold help = %q, want it to contain %q", out, want)
		}
	}
	if strings.Contains(out, "does not read the hold") {
		t.Errorf("hold help = %q; it still says the daemon does not read the hold", out)
	}
}
