package cmd

import (
	"errors"
	"strings"
	"testing"
)

// TestDoltSQLMode drives the client, embedded and refusal answers from what
// doltserver.IsRunning returned, with no process and no server (gt-p2pafd).
func TestDoltSQLMode(t *testing.T) {
	t.Parallel()
	errPing := errors.New("SQL ping failed")
	const refused = "Dolt server state unknown; not opening the data directory"
	cases := []struct {
		name    string
		running bool
		err     error
		want    doltSQLMode
	}{
		{name: "running picks the client", running: true, want: doltSQLClient},
		{name: "not running picks embedded", want: doltSQLEmbedded},
		{name: "state unknown refuses", err: errPing, want: doltSQLModeUnknown},
		{name: "error takes precedence over running", running: true, err: errPing, want: doltSQLModeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := doltSQLModeFor(tc.running, 0, tc.err)
			if tc.err == nil {
				if err != nil || got != tc.want {
					t.Fatalf("doltSQLModeFor = %v, %v; want %v, nil", got, err, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("doltSQLModeFor = %v, nil; want an error", got)
			}
			if !strings.Contains(err.Error(), refused) || !errors.Is(err, tc.err) || got != doltSQLModeUnknown {
				t.Errorf("doltSQLModeFor = %v, %v; want unknown mode and %q wrapping %v", got, err, refused, tc.err)
			}
		})
	}
}

// TestDoltSQLRefusesUnknownServerState: gt dolt sql returns the IsRunning
// error before it lists databases or starts dolt. An unusable
// dolt.external_container fails IsRunning in-process with no server (gt-p2pafd).
func TestDoltSQLRefusesUnknownServerState(t *testing.T) {
	t.Parallel()
	err := runDoltSQLInTown(externalContainerTownRoot(t, "-v"))
	if err == nil {
		t.Fatal("runDoltSQLInTown with an unusable dolt.external_container succeeded, want the IsRunning error")
	}
	for _, want := range []string{"Dolt server state unknown; not opening the data directory", "dolt.external_container"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
}
