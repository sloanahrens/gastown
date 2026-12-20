package doctor

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

func TestNamepoolProblems(t *testing.T) {
	t.Parallel()
	const rig = "gastown"
	const styleLine = "rig gastown: settings lack namepool.style"
	const limitLine = "rig gastown: settings lack namepool.max_before_numbering"
	cases := []struct {
		name   string
		s      *config.RigSettings
		err    error
		want   []string
		hidden string // settings value no line may carry
	}{
		{name: "both set", s: &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max", MaxBeforeNumbering: 50}}},
		{name: "namepool nil", s: &config.RigSettings{}, want: []string{styleLine, limitLine}},
		{name: "nil settings", want: []string{styleLine, limitLine}},
		{name: "style empty", s: &config.RigSettings{Namepool: &config.NamepoolConfig{MaxBeforeNumbering: 50}}, want: []string{styleLine}},
		{name: "limit 0", s: &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max"}}, want: []string{limitLine}},
		{name: "not found counts as both missing", s: &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max", MaxBeforeNumbering: 50}}, err: fmt.Errorf("%w: settings/config.json", config.ErrNotFound), want: []string{styleLine, limitLine}},
		{name: "read error is one line", err: errors.New("permission denied"), want: []string{"rig gastown: settings cannot be read, namepool not checked"}},
		{name: "style value never printed", s: &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "dist-style-x"}}, want: []string{limitLine}, hidden: "dist-style-x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := namepoolProblems(rig, tc.s, tc.err)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("namepoolProblems lines = %q, want %q", got, tc.want)
			}
			for _, line := range got {
				if tc.hidden != "" && strings.Contains(line, tc.hidden) {
					t.Errorf("line %q carries a settings value", line)
				}
			}
		})
	}
}
