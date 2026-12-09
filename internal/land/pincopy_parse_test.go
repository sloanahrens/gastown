package land

import (
	"strings"
	"testing"
)

const pinAMD64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const pinARM64 = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
const pinLine = "PIN-DIGESTS sha256-amd64=" + pinAMD64 + " sha256-arm64=" + pinARM64
const pinOther = "PIN-DIGESTS sha256-amd64=" + pinARM64 + " sha256-arm64=" + pinAMD64

func TestParsePinDigests(t *testing.T) {
	t.Parallel()
	stale := "STALE: sha256-amd64 is 1111aaaa, the build of this tree is 2222bbbb: run gt-host pin --write"
	malformed := "malformed PIN-DIGESTS line"
	tests := []struct {
		name    string
		log     string
		wantErr string
		cut     string
	}{
		{"the line once", pinLine, "", ""},
		{"lines before and after", "ok   x/a 0.1s\n" + pinLine + "\ngate: FAILED at unit tier", "", ""},
		{"a trailing carriage return", pinLine + "\r", "", ""},
		{"no line", "go run ./cmd/gt-host pin\nexit status 1", "no PIN-DIGESTS line", ""},
		{"only the STALE prose", stale + "\n" + stale, "no PIN-DIGESTS line", ""},
		{"two identical lines", pinLine + "\n" + pinLine, "2 PIN-DIGESTS lines", ""},
		{"two different lines", pinLine + "\n" + pinOther, "2 PIN-DIGESTS lines", ""},
		{"uppercase hex", "PIN-DIGESTS sha256-amd64=" + strings.ToUpper(pinAMD64) + " sha256-arm64=" + pinARM64, malformed, ""},
		{"63 characters", "PIN-DIGESTS sha256-amd64=" + pinAMD64[:63] + " sha256-arm64=" + pinARM64, malformed, ""},
		{"65 characters", "PIN-DIGESTS sha256-amd64=" + pinAMD64 + "a sha256-arm64=" + pinARM64, malformed, ""},
		{"swapped keys", "PIN-DIGESTS sha256-arm64=" + pinARM64 + " sha256-amd64=" + pinAMD64, malformed, ""},
		{"a third key", pinLine + " sha256-riscv64=" + pinAMD64, malformed, ""},
		{"a prefix", "x: " + pinLine, malformed, ""},
		{"a suffix", pinLine + " done", malformed, ""},
		{"extra spaces", "PIN-DIGESTS  sha256-amd64=" + pinAMD64 + " sha256-arm64=" + pinARM64, malformed, ""},
		{"a suffix past 80 bytes", pinLine + " tail-marker" + strings.Repeat("x", 30), malformed, "tail-marker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParsePinDigests(tt.log)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ParsePinDigests(%s) error: %v", tt.name, err)
				}
				if want := (PinDigests{AMD64: pinAMD64, ARM64: pinARM64}); got != want {
					t.Errorf("ParsePinDigests(%s) = %+v, want %+v", tt.name, got, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ParsePinDigests(%s) error = %v, want one containing %q", tt.name, err, tt.wantErr)
			}
			if got != (PinDigests{}) {
				t.Errorf("ParsePinDigests(%s) = %+v with the error, want no digests", tt.name, got)
			}
			if tt.cut != "" && strings.Contains(err.Error(), tt.cut) {
				t.Errorf("ParsePinDigests(%s) error echoes the line past 80 bytes: %q", tt.name, err)
			}
		})
	}
}
