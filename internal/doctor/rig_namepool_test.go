package doctor

import (
	"errors"
	"fmt"
	"path/filepath"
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

func unparkedPark(string, string) (*config.RigParked, error) { return nil, nil }

func TestNamepoolFindings(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	bothSet := &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max", MaxBeforeNumbering: 50}}
	missing := &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max"}}
	twoRigs := func(string) ([]string, error) { return []string{"alpha", "beta"}, nil }
	cases := []struct {
		name         string
		rigs         func(string) ([]string, error)
		park         func(string, string) (*config.RigParked, error)
		settings     func(string) (*config.RigSettings, error)
		wantP, wantW []string
	}{
		{"both set", twoRigs, unparkedPark, func(string) (*config.RigSettings, error) { return bothSet, nil }, nil, nil},
		{"one missing limit", twoRigs, unparkedPark, func(p string) (*config.RigSettings, error) {
			if p == filepath.Join(townRoot, "beta") {
				return missing, nil
			}
			if p == filepath.Join(townRoot, "alpha") {
				return bothSet, nil
			}
			return nil, fmt.Errorf("unexpected settings path %q", p)
		}, []string{"rig beta: settings lack namepool.max_before_numbering"}, nil},
		{"registry fails", func(string) ([]string, error) { return nil, errors.New("bad rigs.json") }, unparkedPark, nil, nil, []string{"cannot read the rig registry: bad rigs.json"}},
		{"refused rig name", func(string) ([]string, error) { return []string{"../evil"}, nil }, unparkedPark, nil, nil, []string{`registry names "../evil", which is not a rig directory name; not checked`}},
		{"parked rig missing both keys", func(string) ([]string, error) { return []string{"alpha"}, nil },
			func(string, string) (*config.RigParked, error) { return &config.RigParked{By: "op"}, nil },
			func(string) (*config.RigSettings, error) { return &config.RigSettings{}, nil }, nil, nil},
		{"park read error warns", twoRigs,
			func(_, rig string) (*config.RigParked, error) {
				if rig == "alpha" {
					return nil, errors.New("park boom")
				}
				return nil, nil
			},
			func(p string) (*config.RigSettings, error) {
				if p == filepath.Join(townRoot, "alpha") {
					return nil, errors.New("settings read for rig with unreadable park state")
				}
				return bothSet, nil
			},
			nil, []string{"rig alpha: park state unreadable, not checked"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, w := namepoolFindings(townRoot, rigConfigReader{rigs: tc.rigs, park: tc.park, settings: tc.settings})
			if !slices.Equal(p, tc.wantP) || !slices.Equal(w, tc.wantW) {
				t.Fatalf("problems = %q, warnings = %q; want %q, %q", p, w, tc.wantP, tc.wantW)
			}
		})
	}
}
