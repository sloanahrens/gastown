package townreboot

import "testing"

// TestSandboxGatewayHealthy pins the status line the sandbox gateway row reads:
// only a whole line `Status: healthy`, after trimming spaces, counts; a line that
// merely contains it does not (gt-wnqu38).
func TestSandboxGatewayHealthy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{name: "healthy among other lines", out: "Gateway: sbx\n  Status: healthy\n  Version: 0.4.1\n", want: true},
		{name: "unhealthy", out: "Gateway: sbx\nStatus: unhealthy\n", want: false},
		{name: "healthy with a suffix", out: "Status: healthy-ish\n", want: false},
		{name: "healthy with a prefix", out: "xStatus: healthy\n", want: false},
		{name: "empty output", out: "", want: false},
		{name: "no status line", out: "Gateway: sbx\nVersion: 0.4.1\n", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sandboxGatewayHealthy([]byte(tc.out)); got != tc.want {
				t.Errorf("sandboxGatewayHealthy(%q) = %v, want %v", tc.out, got, tc.want)
			}
		})
	}
}
