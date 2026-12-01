package presubmit

import (
	"errors"
	"strings"
	"testing"
)

// TestLandedOutput checks the text keeps order and reads as no outcome (gt-vyaa6v).
func TestLandedOutput(t *testing.T) {
	t.Parallel()
	const stream = `{"Action":"output","Test":"TestA","Output":"landed-test: PASS a TestA\n"}
not an event
{"Action":"pass","Test":"TestA"}
`
	const want = "  | landed-test: PASS a TestA\n  | not an event\n"
	got, err := LandedOutput(strings.NewReader(stream))
	if err != nil || got != want {
		t.Fatalf("LandedOutput = %q, %v; want %q", got, err, want)
	}
	if outcomes, err := ParseLandedOutcomes(got); err != nil || len(outcomes) != 0 {
		t.Fatalf("ParseLandedOutcomes = %+v, %v; want none", outcomes, err)
	}
}

// TestLandedOutputUnreadable checks an unreadable stream is an error.
func TestLandedOutputUnreadable(t *testing.T) {
	t.Parallel()
	boom := errors.New("stream gone")
	if got, err := LandedOutput(failingReader{err: boom}); !errors.Is(err, boom) || got != "" {
		t.Fatalf("LandedOutput = %q, %v; want the read error", got, err)
	}
}
