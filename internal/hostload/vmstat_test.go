package hostload

import (
	"strings"
	"testing"
)

// TestHostVMStat reads both counts and refuses each missing line or bad count.
func TestHostVMStat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ why, text, want string }{
		{"sample", "Pages free:      12345.\nCompressions:    1686967855.\nDecompressions:  234567890.\n", ""},
		{"missing Compressions line", "Decompressions: 234567890.\n", "no Compressions line"},
		{"missing Decompressions line", "Compressions: 1686967855.\n", "no Decompressions line"},
		{"not a number", "Compressions: many.\nDecompressions: 234567890.\n", "not a non-negative integer"},
		{"beyond int64", "Compressions: 99999999999999999999.\nDecompressions: 1.\n", "not a non-negative integer"},
	} {
		comp, decomp, err := ParseVMStat(c.text)
		badSample := c.want == "" && (err != nil || comp != 1686967855 || decomp != 234567890)
		badRefusal := c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want))
		if badSample || badRefusal {
			t.Errorf("%s: ParseVMStat = %d, %d, %v: want %q or 1686967855, 234567890", c.why, comp, decomp, err, c.want)
		}
	}
}
