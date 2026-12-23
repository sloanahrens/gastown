package metrics

import (
	"strings"
	"testing"
)

func TestCorpusCellsKeepPlainIdsAndTimestampsOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, in, want string
		fn             func(string) string
	}{
		{"plainCell", "polecat", "polecat", plainCell},
		{"plainCell", "gastown/polecats/furiosa", "gastown/polecats/furiosa", plainCell},
		{"plainCell", "deepseek-v4-flash:1m", "deepseek-v4-flash:1m", plainCell},
		{"plainCell", strings.Repeat("a", 80), strings.Repeat("a", 80), plainCell},
		{"plainCell", "a sentence with spaces", "", plainCell},
		{"plainCell", "", "", plainCell},
		{"plainCell", strings.Repeat("a", 81), "", plainCell},
		{"timeCell", "2026-12-23T13:12:00Z", "2026-12-23T13:12:00Z", timeCell},
		{"timeCell", "2026-12-23T07:12:00-06:00", "2026-12-23T07:12:00-06:00", timeCell},
		{"timeCell", "2026-12-23", "", timeCell},
		{"timeCell", "", "", timeCell},
		{"timeCell", "a sentence", "", timeCell},
	} {
		if got := tc.fn(tc.in); got != tc.want {
			t.Errorf("%s(%q) = %q; want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestCorpusCellsPlainCellRefusesAMultibyteRune(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"café", "a\u2028b"} {
		if got := plainCell(in); got != "" {
			t.Errorf("plainCell(%q) = %q; want \"\"", in, got)
		}
	}
}
