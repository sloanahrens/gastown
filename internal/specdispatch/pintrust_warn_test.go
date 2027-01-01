package specdispatch

import (
	"strings"
	"testing"
)

// TestPinTrustWarnings checks the warning rows and the exempt rows.
func TestPinTrustWarnings(t *testing.T) {
	t.Parallel()
	const file = "cmd/gt-host/build.go"
	const warn = "cannot copy the pin digests, so the Gate should say the overseer runs `gt-host pin --write`"
	tests := []struct {
		name, description, constraints string
		trust                          []string
		trustErr                       string
		want                           string
	}{
		{"trust path file", "", "Edit " + file + ".", []string{file}, "", warn},
		{"file under trust dir", "", "Edit " + file + ".", []string{"cmd/gt-host"}, "", warn},
		{"_test.go skipped", "", "Edit cmd/gt-host/build_test.go.", []string{"cmd/gt-host"}, "", ""},
		{"sibling prefix skipped", "", "Edit cmd/gt-hostx/build.go.", []string{"cmd/gt-host"}, "", ""},
		{"description names gt-host pin", "Run gt-host pin --write.", "Edit " + file + ".", []string{"cmd/gt-host"}, "", ""},
		{"empty trust list", "", "Edit " + file + ".", nil, "", ""},
		{"unreadable config", "", "Edit " + file + ".", nil, "cannot read settings/config.json", "the pin-trust check did not run: cannot read settings/config.json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := pinTrustWarnings(tc.description, tc.constraints, &TargetTree{PinTrustPaths: tc.trust, PinTrustErr: tc.trustErr})
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("pinTrustWarnings = %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) || (tc.trustErr == "" && !strings.Contains(got[0], file)) {
				t.Errorf("pinTrustWarnings = %q, want one line holding %q", got, tc.want)
			}
		})
	}
}

// TestPinTrustWarningKeepsTheRouteAlone drives the warning through Lint: the
// pin-trust line joins Warnings and the route stays dispatch.
func TestPinTrustWarningKeepsTheRouteAlone(t *testing.T) {
	t.Parallel()
	const file = "cmd/gt-host/build.go"
	s := gateCoversSpec("Edit "+file+".", "go test ./cmd/gt-host", file)
	s.Target.PinTrustPaths = []string{"cmd/gt-host"}
	v := Lint(s, defaultTemplate())
	if got := strings.Join(v.Warnings, "\n"); v.Route != RouteDispatch || !strings.Contains(got, "cannot copy the pin digests") {
		t.Errorf("Route = %s, Warnings = %q; want dispatch and the pin-trust line", v.Route, v.Warnings)
	}
}
