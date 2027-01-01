package hostload

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestHostBusyLine renders each whole line: processes of one name add up, a
// space becomes an underscore, equal sums sort by name, a 0.00 name is left
// out, and only the 15 largest names are named while cores counts them all.
// Refused texts return an error.
func TestHostBusyLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 20, 12, 0, 0, time.UTC)
	var many strings.Builder
	for i := 1; i <= 17; i++ {
		fmt.Fprintf(&many, "%d.0 n%02d\n", i*10, i)
	}
	for _, c := range []struct{ name, text, want string }{
		{"two processes of one name add", "  50.0 /usr/bin/foo\n  25.0 /usr/bin/foo\n   5.0 /usr/bin/bar\n", "2026-12-31T20:12:00Z cores=0.80 foo=0.75 bar=0.05"},
		{"a command name with a space", " 30.0 /Applications/Some App/Helper Tool\n", "2026-12-31T20:12:00Z cores=0.30 Helper_Tool=0.30"},
		{"equal sums in name order", "10.0 zeta\n10.0 alpha\n", "2026-12-31T20:12:00Z cores=0.20 alpha=0.10 zeta=0.10"},
		{"a name printing 0.00 is left out", "0.4 tiny\n50.0 big\n", "2026-12-31T20:12:00Z cores=0.50 big=0.50"},
		{"more than 15 names keep the 15 largest", many.String(),
			"2026-12-31T20:12:00Z cores=15.30 n17=1.70 n16=1.60 n15=1.50 n14=1.40 n13=1.30 n12=1.20 n11=1.10 n10=1.00 n09=0.90 n08=0.80 n07=0.70 n06=0.60 n05=0.50 n04=0.40 n03=0.30"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, err := BusyLine(at, c.text); err != nil || got != c.want {
				t.Errorf("BusyLine = %q, %v: want %q", got, err, c.want)
			}
		})
	}
	for _, c := range []struct{ name, text string }{
		{"empty text", ""},
		{"a line with no command", "12.5\n"},
		{"a negative percentage", "-1.0 foo\n"},
		{"a NaN percentage", "NaN foo\n"},
		{"an infinite percentage", "Inf foo\n"},
		{"a cpu total that overflows", "1e308 a\n1e308 b\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got, err := BusyLine(at, c.text); err == nil {
				t.Errorf("BusyLine(%q) = %q, nil: want an error", c.text, got)
			}
		})
	}
}
