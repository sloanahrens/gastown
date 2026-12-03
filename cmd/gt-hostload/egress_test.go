package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// egressAt is the fixed reading time; UTC keeps the day file's name and stamp in step.
var egressAt = time.Date(2026, 11, 20, 16, 24, 0, 0, time.UTC)

// fakeDialer answers each dial from its maps and records every call.
type fakeDialer struct {
	took     map[string]time.Duration
	fail     map[string]bool
	addrs    []string
	timeouts []time.Duration
}

func (f *fakeDialer) dial(timeout time.Duration, addr string) (time.Duration, error) {
	f.addrs, f.timeouts = append(f.addrs, addr), append(f.timeouts, timeout)
	if f.fail[addr] {
		return 0, errors.New("connect: i/o timeout")
	}
	return f.took[addr], nil
}

// readEgress returns the text appendEgress wrote to dir's egress day file.
func readEgress(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "egress", egressAt.Format("2006-01-02")+".log"))
	if err != nil {
		t.Fatalf("reading the egress day file under %s: %v", dir, err)
	}
	return string(b)
}

func TestAppendEgressWritesEveryAddressInOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &fakeDialer{took: map[string]time.Duration{"a:443": 1250 * time.Millisecond, "b:443": 42 * time.Millisecond}}
	if step, err := appendEgress(f.dial, dir, egressAt, []string{"a:443", "b:443"}); step != "" || err != nil {
		t.Fatalf("appendEgress() = %q, %v; want no step and no error", step, err)
	}
	if want, got := "2026-11-20T16:24:00Z a:443=1250ms b:443=42ms\n", readEgress(t, dir); got != want {
		t.Errorf("egress day file = %q, want %q", got, want)
	}
}

func TestAppendEgressDialsPastAFailedDial(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &fakeDialer{
		took: map[string]time.Duration{"b:443": 42 * time.Millisecond, "c:443": 88 * time.Millisecond},
		fail: map[string]bool{"a:443": true},
	}
	if _, err := appendEgress(f.dial, dir, egressAt, []string{"a:443", "b:443", "c:443"}); err != nil {
		t.Fatalf("appendEgress() error = %v; a failed dial must not be an error return", err)
	}
	if want := []string{"a:443", "b:443", "c:443"}; !slices.Equal(f.addrs, want) {
		t.Errorf("dialed %v, want every address in order %v", f.addrs, want)
	}
	if want, got := "2026-11-20T16:24:00Z a:443=err b:443=42ms c:443=88ms\n", readEgress(t, dir); got != want {
		t.Errorf("egress day file = %q, want %q", got, want)
	}
}

func TestAppendEgressBoundsEachDialAtFiveSeconds(t *testing.T) {
	t.Parallel()
	f := &fakeDialer{}
	if _, err := appendEgress(f.dial, t.TempDir(), egressAt, []string{"a:443", "b:443"}); err != nil {
		t.Fatalf("appendEgress() error = %v", err)
	}
	if want := []time.Duration{5 * time.Second, 5 * time.Second}; !slices.Equal(f.timeouts, want) {
		t.Errorf("dial timeouts = %v, want %v", f.timeouts, want)
	}
}

func TestAppendEgressAppendFailureNamesStep(t *testing.T) {
	t.Parallel()
	// A regular file where the dir should be: the egress directory cannot be made under it.
	notADir := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatalf("writing the regular file: %v", err)
	}
	f := &fakeDialer{}
	if step, err := appendEgress(f.dial, notADir, egressAt, []string{"a:443"}); step != "egress append" || err == nil {
		t.Errorf("appendEgress() = %q, %v; want step %q and an error", step, err, "egress append")
	}
}

func TestAppendEgressEmptyAddressListAppendsDash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &fakeDialer{}
	if step, err := appendEgress(f.dial, dir, egressAt, nil); step != "" || err != nil {
		t.Fatalf("appendEgress() = %q, %v; want no step and no error", step, err)
	}
	if len(f.addrs) != 0 {
		t.Errorf("dialed %v with no addresses, want none", f.addrs)
	}
	if want, got := "2026-11-20T16:24:00Z -\n", readEgress(t, dir); got != want {
		t.Errorf("egress day file = %q, want %q", got, want)
	}
}
