package dashboard

import (
	"fmt"
	"slices"
	"time"

	"github.com/steveyegge/gastown/internal/townhealth"
)

// DoltLatencyFromHealth draws the Dolt latency section from the daemon's
// health report: one row with the dolt field's value, verdict and age. A
// report staleAfter old or older says "stale" in the verdict cell and keeps
// value and age; otherwise a detail follows. No dolt field is an error naming it.
func DoltLatencyFromHealth(r townhealth.Report, now time.Time, staleAfter time.Duration) (DoltSection, error) {
	i := slices.IndexFunc(r.Fields, func(f townhealth.Field) bool { return f.Name == townhealth.FieldDolt })
	if i < 0 {
		return DoltSection{}, fmt.Errorf("the health report has no %s field", townhealth.FieldDolt)
	}
	f := r.Fields[i]
	age := now.Sub(r.At)
	verdict := string(f.Verdict)
	if f.Detail != "" {
		verdict += ": " + f.Detail
	}
	if age >= staleAfter {
		verdict = "stale"
	}
	return DoltSection{
		Title: "Dolt: query latency",
		Note:  "the daemon's ping p50 from its health report",
		Head:  []string{"value", "verdict", "age"},
		Rows:  [][]string{{f.Value, verdict, townhealth.Short(age)}},
	}, nil
}
