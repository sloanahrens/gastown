package cmd

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

var skipGateRefusal = errors.New("bd handshake refused")

// skipGateOver is a gate over a fixed town whose config parses.
func skipGateOver(skip bool, out *bytes.Buffer, handshake func(context.Context, string) error) *townStartGate {
	return &townStartGate{townRoot: func() string { return "/town" }, config: func(string) error { return nil }, handshake: handshake, skipHandshake: skip, out: out}
}

func TestSkipGatePrintsOnceAndNeverHandshakes(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	calls := 0
	g := skipGateOver(true, &out, func(context.Context, string) error { calls++; return skipGateRefusal })
	for range 3 {
		if err := g.require(); err != nil {
			t.Fatalf("require on a skipping gate = %v, want nil", err)
		}
	}
	if got, want := out.String(), skipBDHandshakeLine+"\n"; calls != 0 || got != want {
		t.Errorf("handshake calls = %d and skip output = %q, want 0 calls and %q", calls, got, want)
	}
}

func TestSkipGateStillChecksTheConfig(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	calls := 0
	configErr := brokenTownConfig()
	g := skipGateOver(true, &out, func(context.Context, string) error { calls++; return skipGateRefusal })
	g.config = func(string) error { return configErr }
	if err := g.require(); !errors.Is(err, configErr) {
		t.Fatalf("require with a broken town config = %v, want the config refusal", err)
	}
	if calls != 0 || out.Len() != 0 {
		t.Errorf("a refused config ran the handshake %d times and wrote %q", calls, out.String())
	}
}

func TestSkipGateIsNotAPass(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	g := skipGateOver(true, &out, func(context.Context, string) error { return skipGateRefusal })
	if err := g.require(); err != nil {
		t.Fatalf("skipping require = %v, want nil", err)
	}
	g.skipHandshake = false
	if err := g.require(); !errors.Is(err, skipGateRefusal) {
		t.Fatalf("require after the skip was cleared = %v, want the handshake's refusal", err)
	}
}

func TestSkipGateZeroValueHandshakes(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	g := skipGateOver(false, &out, func(context.Context, string) error { return skipGateRefusal })
	if err := g.require(); !errors.Is(err, skipGateRefusal) {
		t.Fatalf("require with the skip off = %v, want the handshake's refusal", err)
	}
	if out.Len() != 0 {
		t.Errorf("a gate with the skip off wrote %q, want nothing", out.String())
	}
}
