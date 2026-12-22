package townreboot

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestSandboxGatewayCheck pins the sandbox gateway row over a fake runner (gt-t0q9hs).
func TestSandboxGatewayCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, out, wantDetail, wantFix string
		err                            error
		nilRunner, wantOK              bool
	}{
		{name: "healthy", out: "Gateway: sbx\n  Status: healthy\n", wantOK: true, wantDetail: "healthy"},
		{name: "unhealthy", out: "Status: unhealthy\netcd: crash-looping\n", wantDetail: "the k8s gateway is not healthy", wantFix: sandboxGatewayFix},
		{name: "runner error", out: "connection refused by etcd\n", err: errors.New("exit status 1"), wantDetail: "gateway info: exit status 1", wantFix: sandboxGatewayFix},
		{name: "nil runner", nilRunner: true, wantDetail: "no runner configured", wantFix: sandboxGatewayFix},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			var run Runner
			if !tc.nilRunner {
				run = func(_ context.Context, name string, args ...string) ([]byte, error) {
					calls = append(calls, strings.Join(append([]string{name}, args...), " "))
					return []byte(tc.out), tc.err
				}
			}
			res := SandboxGatewayCheck(run).Run(context.Background())
			if res.OK != tc.wantOK || res.Detail != tc.wantDetail {
				t.Errorf("OK, Detail = %v, %q; want %v, %q", res.OK, res.Detail, tc.wantOK, tc.wantDetail)
			}
			if res.Fix != tc.wantFix {
				t.Errorf("Fix = %q; want %q", res.Fix, tc.wantFix)
			}
			if tc.out != "" && strings.Contains(res.Detail, strings.TrimSpace(tc.out)) {
				t.Errorf("Detail %q carries the command output %q", res.Detail, tc.out)
			}
			if got, want := strings.Join(calls, ";"), "openshell -g k8s gateway info"; !tc.nilRunner && got != want {
				t.Errorf("runner calls = %q, want exactly one call %q", got, want)
			}
		})
	}
}
