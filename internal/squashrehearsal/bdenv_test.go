package squashrehearsal

import (
	"slices"
	"strings"
	"testing"
)

// TestSquashRehearseBDEnv holds BDEnv to the exact environment a rehearsal's
// bd child gets, so nothing inherited from this process can reach it.
func TestSquashRehearseBDEnv(t *testing.T) {
	t.Parallel()
	const workspace = "/scratch/ws"
	cases := []struct {
		name       string
		target     Target
		host, port string
	}{
		{"loopback v4", Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1"}, "127.0.0.1", "3308"},
		{"loopback v6", Target{Addr: "[::1]:13308", Database: "rehearsal_2"}, "::1", "13308"},
	}
	for _, tc := range cases {
		got, err := BDEnv(tc.target, workspace)
		if want := bdEnvWant(workspace, tc.target.Database, tc.host, tc.port); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: got %q, %v; want %q", tc.name, got, err, want)
		}
	}
	if _, err := BDEnv(Target{Addr: "127.0.0.1"}, workspace); err == nil || !strings.Contains(err.Error(), "is not host:port") {
		t.Fatalf("BDEnv(127.0.0.1) error = %v, want one naming host:port", err)
	}
}

// bdEnvWant is the whole ordered list BDEnv must return.
func bdEnvWant(workspace, database, host, port string) []string {
	return []string{
		"HOME=" + workspace,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"BEADS_DIR=" + workspace + "/.beads",
		"BEADS_DOLT_SERVER_MODE=1",
		"BEADS_DOLT_SERVER_HOST=" + host,
		"BEADS_DOLT_SERVER_PORT=" + port,
		"BEADS_DOLT_PORT=" + port,
		"BEADS_DOLT_SERVER_DATABASE=" + database,
		"BEADS_DOLT_SERVER_USER=root",
		"BEADS_DOLT_AUTO_START=0",
		"BD_NO_REMOTE_ADOPT=1",
		"BEADS_ACTOR=squash-rehearsal",
		"BD_ACTOR=squash-rehearsal",
	}
}
