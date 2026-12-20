package doctor

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

func TestRigNamepoolCheck(t *testing.T) {
	t.Parallel()
	const hint = "Set it with gt rig settings set <rig> namepool.max_before_numbering <n> (gastown 24, devops 16, other rigs 12) and give the rig its own theme (/onboard-repo section 4). This check only reads."
	allSet, missing := &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max", MaxBeforeNumbering: 24}}, &config.RigSettings{Namepool: &config.NamepoolConfig{Style: "mad-max"}}
	cases := []struct {
		name string
		rd   rigConfigReader
		want CheckStatus
	}{
		{"all set", rigConfigReader{rigs: func(string) ([]string, error) { return []string{"gastown"}, nil }, park: unparkedPark, settings: func(string) (*config.RigSettings, error) { return allSet, nil }}, StatusOK},
		{"one missing limit", rigConfigReader{rigs: func(string) ([]string, error) { return []string{"gastown"}, nil }, park: unparkedPark, settings: func(string) (*config.RigSettings, error) { return missing, nil }}, StatusError},
		{"registry read fails", rigConfigReader{rigs: func(string) ([]string, error) { return nil, errors.New("bad rigs.json") }, park: unparkedPark}, StatusWarning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := (&RigNamepoolCheck{reader: tc.rd}).Run(&CheckContext{TownRoot: t.TempDir()})
			if res.Status != tc.want {
				t.Fatalf("status = %s, want %s", res.Status, tc.want)
			}
			if tc.want == StatusError && !slices.Contains(res.Details, "rig gastown: settings lack namepool.max_before_numbering") {
				t.Errorf("details = %q, want the rig named", res.Details)
			}
			if tc.want != StatusOK && res.FixHint != hint {
				t.Errorf("fix hint = %q, want %q", res.FixHint, hint)
			}
		})
	}
}
