package hostload

import (
	"errors"
	"testing"
	"time"
)

func checkEgress(t *testing.T, results []EgressResult, want string) {
	t.Helper()
	now := time.Date(2026, 12, 3, 15, 4, 34, 0, time.UTC)
	if got := EgressLine(now, results); got != want {
		t.Errorf("EgressLine(%v) = %q, want %q", results, got, want)
	}
}
func TestEgressLineRendersEachAddressInOrder(t *testing.T) {
	t.Parallel()
	checkEgress(t, []EgressResult{
		{"data.forgejo.org:443", 1250 * time.Millisecond, nil},
		{"auth.docker.io:443", 42 * time.Millisecond, nil},
		{"registry-1.docker.io:443", 3007 * time.Millisecond, nil},
	}, "2026-12-03T15:04:34Z data.forgejo.org:443=1250ms auth.docker.io:443=42ms registry-1.docker.io:443=3007ms")
}
func TestEgressLineMarksAFailedDial(t *testing.T) {
	t.Parallel()
	checkEgress(t, []EgressResult{
		{"data.forgejo.org:443", 1200 * time.Millisecond, nil},
		{"auth.docker.io:443", 500 * time.Millisecond, errors.New("TLS handshake timeout")},
		{"registry-1.docker.io:443", 88 * time.Millisecond, nil},
	}, "2026-12-03T15:04:34Z data.forgejo.org:443=1200ms auth.docker.io:443=err registry-1.docker.io:443=88ms")
}
func TestEgressLinePrintsDashWhenNoHostWasDialed(t *testing.T) {
	t.Parallel()
	checkEgress(t, nil, "2026-12-03T15:04:34Z -")
	checkEgress(t, []EgressResult{}, "2026-12-03T15:04:34Z -")
}
func TestEgressLinePrintsSubMillisecondConnectAsZero(t *testing.T) {
	t.Parallel()
	checkEgress(t, []EgressResult{{"data.forgejo.org:443", 400 * time.Microsecond, nil}}, "2026-12-03T15:04:34Z data.forgejo.org:443=0ms")
}
