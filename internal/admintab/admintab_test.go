package admintab

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func exit(n int) *int { return &n }

// TestClassify covers the prompt rules: password, confirmation, idle with
// exit codes, and everything else Running.
func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		screen string
		kind   Kind
		exit   *int
	}{
		{"password", "Password:", NeedsPassword, nil},
		{"sudo password", "[sudo] password for x:", NeedsPassword, nil},
		{"password url one line", "Password for 'http://bot@forgejo:3000':", NeedsPassword, nil},
		{"password url wrapped", "Password for 'http://bot@forgejo:3000\n':", NeedsPassword, nil},
		{"passphrase", "Enter passphrase for key '/x/.ssh/id':", NeedsPassword, nil},
		{"verification code", "Verification code:", NeedsPassword, nil},
		{"authorization code", "Authorization code:", NeedsPassword, nil},
		{"username for", "Username for 'http://forgejo:3000':", NeedsPassword, nil},
		{"token", "Enter token:", NeedsPassword, nil},
		{"password trailing spaces", "Password:   \n\n  \n", NeedsPassword, nil},
		{"type exactly yes", "Type exactly 'yes' to run it:", NeedsYes, nil},
		{"type yes", "Type yes to enable a on b and run Pulumi again:", NeedsYes, nil},
		{"continue y/n", "Continue? [y/N]", NeedsYes, nil},
		{"continue yes/no", "Continue (yes/no)", NeedsYes, nil},
		{"answered yes", "Type exactly 'yes' to run it: yes", Running, nil},
		{"answered y/n", "Continue? [y/N] y", Running, nil},
		{"idle exit 0", "some output\nEXIT=0\nme@host:~$ ", Idle, exit(0)},
		{"idle exit 2", "me@host:~$ deploy\nEXIT=2\nme@host:~$", Idle, exit(2)},
		{"idle last exit wins", "EXIT=0\nEXIT=2\nme@host:~$", Idle, exit(2)},
		{"idle ignores old exit", "EXIT=7\none\ntwo\nthree\nme@host:~$", Idle, nil},
		{"idle overflow exit ignored", "EXIT=99999999999999999999\nme@host:~$", Idle, nil},
		{"idle bare prompt", "me@host:~$", Idle, nil},
		{"idle percent prompt", "host%", Idle, nil},
		{"progress percent", "Downloading 45%", Running, nil},
		{"log line", "2026-12-26T12:00:00Z INFO running admin command", Running, nil},
		{"empty screen", "", Running, nil},
		{"blank screen", " \n\t\n", Running, nil},
		{"answered password followed by output", "Password:\nVerifying...", Running, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Classify(tc.screen)
			if got.Kind != tc.kind {
				t.Errorf("Classify(%q).Kind = %q, want %q", tc.screen, got.Kind, tc.kind)
			}
			switch {
			case tc.exit == nil && got.Exit != nil:
				t.Errorf("Classify(%q).Exit = %d, want none", tc.screen, *got.Exit)
			case tc.exit != nil && got.Exit == nil:
				t.Errorf("Classify(%q).Exit = none, want %d", tc.screen, *tc.exit)
			case tc.exit != nil && *got.Exit != *tc.exit:
				t.Errorf("Classify(%q).Exit = %d, want %d", tc.screen, *got.Exit, *tc.exit)
			}
		})
	}
}

func runWatch(t *testing.T, screens []string) string {
	t.Helper()
	ticks := make(chan time.Time, len(screens))
	for n := 1; n < len(screens); n++ {
		ticks <- time.Time{}
	}
	close(ticks)
	i := 0
	var out bytes.Buffer
	Watch(t.Context(), func() string {
		s := screens[i]
		i = min(i+1, len(screens)-1)
		return s
	}, &out, ticks)
	return out.String()
}

func TestWatch(t *testing.T) {
	t.Parallel()
	const marker = "MARKER-7f2a"
	yes := "Type exactly 'yes' to run it:"
	for _, tc := range []struct {
		want    string
		screens []string
	}{
		{"WATCHING Idle\nNEEDS THE OPERATOR: password\nANSWERED: running\nFINISHED: at the shell EXIT=0\n",
			[]string{"me@host:~$ ", marker + " password:", "installing", "installing\nEXIT=0\nme@host:~$"}},
		{"WATCHING Idle\nNEEDS THE OPERATOR: typed yes\nANSWERED: running\nFINISHED: at the shell\n",
			[]string{"me@host:~$ ", yes, yes, "working", "me@host:~$ "}},
		{"WATCHING Idle\nFINISHED: at the shell EXIT=2\n",
			[]string{"EXIT=0\nme@host:~$", "EXIT=0\nme@host:~$", "EXIT=2\nme@host:~$"}},
	} {
		got := runWatch(t, tc.screens)
		if got != tc.want {
			t.Fatalf("Watch wrote %q, want %q", got, tc.want)
		}
		if strings.Contains(got, marker) {
			t.Errorf("Watch wrote screen text: %q", got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	Watch(ctx, func() string { return "me@host:~$ " }, &out, make(chan time.Time))
	if out.String() != "WATCHING Idle\n" {
		t.Errorf("Watch after context end wrote %q, want the WATCHING line", out.String())
	}
}
