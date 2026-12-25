package rehearsal

import (
	"fmt"
	"io"
	"strings"
)

// Finish prints the Judge's verdict on r to out, one line reading pass or fail,
// then one line per reason, then the landing CI p90 line marked "(not judged)",
// and returns 0 on a pass and 1 on a fail or a write error.
func Finish(r Record, out io.Writer) int {
	v := Judge(r)
	verdict := "fail"
	if v.Pass {
		verdict = "pass"
	}
	lines := append([]string{verdict}, v.Reasons...)
	lines = append(lines, "landing CI p90: "+ciP90Label(r, " s")+" (not judged)")
	if _, err := io.WriteString(out, strings.Join(lines, "\n")+"\n"); err != nil {
		return 1
	}
	if v.Pass {
		return 0
	}
	return 1
}

// ciP90Label renders r's landing CI p90: "unmeasured" when the record never
// read CI walls, "none" when it read them and held no wall, else the
// nearest-rank seconds with unit appended.
func ciP90Label(r Record, unit string) string {
	if !r.CIMeasured {
		return "unmeasured"
	}
	if p, ok := nearestRankP90(r.CIWalls); ok {
		return fmt.Sprintf("%g%s", p, unit)
	}
	return "none"
}
