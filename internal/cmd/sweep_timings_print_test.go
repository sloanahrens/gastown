package cmd

import (
	"bytes"
	"testing"
)

func TestSweepTimingsPrint(t *testing.T) {
	t.Parallel()
	const run = "gastown-2f3a9c11-tiers"
	for _, data := range []string{"{\"tier\":\"unit\"}\n{\"tier\":\"race\"}\n", ""} {
		var out, errOut bytes.Buffer
		if err := printSweepTimings(&out, &errOut, run, []byte(data)); err != nil {
			t.Fatalf("printSweepTimings(%q): %v", data, err)
		}
		if out.String() != data {
			t.Errorf("out = %q, want the %d given bytes unchanged", out.String(), len(data))
		}
		if got, want := errOut.String(), "sweep timings: run "+run+"\n"; got != want {
			t.Errorf("errOut = %q, want one line naming %q", got, run)
		}
	}
	if err := printSweepTimings(failingWriter{}, &bytes.Buffer{}, run, []byte("x\n")); err == nil {
		t.Error("a failed write to out returned nil")
	}
	if err := printSweepTimings(&bytes.Buffer{}, failingWriter{}, run, []byte("x\n")); err == nil {
		t.Error("a failed write to the run line returned nil")
	}
}
