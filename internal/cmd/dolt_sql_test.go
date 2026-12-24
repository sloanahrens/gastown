package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// TestDoltSQLMode drives the client, embedded and refusal answers from what
// doltserver.IsRunning returned and whether this host runs the server, with no
// process and no server (gt-p2pafd, gt-aaxe8r).
func TestDoltSQLMode(t *testing.T) {
	t.Parallel()
	errPing := errors.New("SQL ping failed")
	const refused = "Dolt server state unknown; not opening the data directory"
	local := &doltserver.Config{}
	remote := doltserver.DefaultConfig(townRootWithDoltEndpoint(t, "203.0.113.5", 3307))
	container := doltserver.DefaultConfig(externalContainerTownRoot(t, "gt-dolt"))
	badContainer := doltserver.DefaultConfig(externalContainerTownRoot(t, "-v"))
	_, badContainerErr := badContainer.ExternalContainerSetting()
	cases := []struct {
		name    string
		running bool
		err     error
		config  *doltserver.Config
		wraps   error
		want    doltSQLMode
		wantErr string
	}{
		{name: "running picks the client", running: true, config: local, want: doltSQLClient},
		{name: "not running picks embedded", config: local, want: doltSQLEmbedded},
		{name: "state unknown refuses", err: errPing, config: local, wraps: errPing, want: doltSQLModeUnknown, wantErr: refused},
		{name: "error takes precedence over running", running: true, err: errPing, config: local, wraps: errPing, want: doltSQLModeUnknown, wantErr: refused},
		{name: "remote not running refuses", config: remote, want: doltSQLModeUnknown, wantErr: "203.0.113.5:3307"},
		{name: "container not running refuses", config: container, want: doltSQLModeUnknown, wantErr: "127.0.0.1:3307"},
		{name: "unreadable container setting refuses", config: badContainer, wraps: badContainerErr, want: doltSQLModeUnknown, wantErr: "reading dolt.external_container"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := doltSQLModeFor(tc.running, 0, tc.err, tc.config)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("doltSQLModeFor = %v, %v; want %v, nil", got, err, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("doltSQLModeFor = %v, nil; want an error", got)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}
			if tc.wraps != nil && !errors.Is(err, tc.wraps) {
				t.Errorf("error = %v, want it to wrap %v", err, tc.wraps)
			}
			if got != tc.want {
				t.Errorf("doltSQLModeFor = %v, %v; want %v", got, err, tc.want)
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
