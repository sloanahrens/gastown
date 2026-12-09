package land

import (
	"strings"
	"testing"
)

// pinRewriteManifest holds pinAMD64 and pinARM64 in its [gt-apply] table, with
// other content around it and a blank line inside.
const pinRewriteManifest = "top = 1\n\n[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n\n[after]\nx = 2\n"

// pinRewriteWant is pinRewriteManifest with the two digest values swapped.
const pinRewriteWant = "top = 1\n\n[gt-apply]\nsha256-amd64 = \"" + pinARM64 + "\"\nsha256-arm64 = \"" + pinAMD64 + "\"\n\n[after]\nx = 2\n"

// pinTableLines is a [gt-apply] body holding one line of each digest key.
const pinTableLines = "sha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n"

// pinMalformedManifests is shared by both tests: each manifest has a table
// shape ReadPinLines and RewritePinLines must refuse alike.
var pinMalformedManifests = []struct {
	name     string
	manifest string
	wantErr  string
}{
	{"no table", "key = 1\n", "no [gt-apply]"},
	{"doubled header", "[gt-apply]\n" + pinTableLines + "[gt-apply]\n" + pinTableLines, "more than one [gt-apply]"},
	{"missing amd64", "[gt-apply]\nsha256-arm64 = \"" + pinARM64 + "\"\n", "no sha256-amd64"},
	{"missing arm64", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\n", "no sha256-arm64"},
	{"doubled amd64", "[gt-apply]\n" + pinTableLines + "sha256-amd64 = \"" + pinAMD64 + "\"\n", "2 sha256-amd64"},
	{"doubled arm64", "[gt-apply]\n" + pinTableLines + "sha256-arm64 = \"" + pinARM64 + "\"\n", "2 sha256-arm64"},
	{"single quotes", "[gt-apply]\nsha256-amd64 = '" + pinAMD64 + "'\nsha256-arm64 = \"" + pinARM64 + "\"\n", "sha256-amd64 line is malformed"},
	{"extra spaces", "[gt-apply]\nsha256-amd64  = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n", "sha256-amd64 line is malformed"},
	{"uppercase", "[gt-apply]\nsha256-amd64 = \"" + strings.ToUpper(pinAMD64) + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n", "sha256-amd64 line is malformed"},
	{"63 characters", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64[:63] + "\"\nsha256-arm64 = \"" + pinARM64 + "\"\n", "sha256-amd64 line is malformed"},
	{"amd64 trailing comment", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\" # stale\nsha256-arm64 = \"" + pinARM64 + "\"\n", "sha256-amd64 line is malformed"},
	{"arm64 single quotes", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = '" + pinARM64 + "'\n", "sha256-arm64 line is malformed"},
	{"arm64 extra spaces", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64  = \"" + pinARM64 + "\"\n", "sha256-arm64 line is malformed"},
	{"arm64 uppercase", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + strings.ToUpper(pinARM64) + "\"\n", "sha256-arm64 line is malformed"},
	{"arm64 63 characters", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64[:63] + "\"\n", "sha256-arm64 line is malformed"},
	{"arm64 trailing comment", "[gt-apply]\nsha256-amd64 = \"" + pinAMD64 + "\"\nsha256-arm64 = \"" + pinARM64 + "\" # stale\n", "sha256-arm64 line is malformed"},
	{"amd64 single-quoted duplicate", "[gt-apply]\n" + pinTableLines + "sha256-amd64 = '" + pinAMD64 + "'\n", "2 sha256-amd64"},
	{"amd64 uppercase duplicate", "[gt-apply]\n" + pinTableLines + "sha256-amd64 = \"" + strings.ToUpper(pinAMD64) + "\"\n", "2 sha256-amd64"},
	{"amd64 63-character duplicate", "[gt-apply]\n" + pinTableLines + "sha256-amd64 = \"" + pinAMD64[:63] + "\"\n", "2 sha256-amd64"},
	{"amd64 extra-spaces duplicate", "[gt-apply]\n" + pinTableLines + "sha256-amd64  = \"" + pinAMD64 + "\"\n", "2 sha256-amd64"},
	{"amd64 trailing-comment duplicate", "[gt-apply]\n" + pinTableLines + "sha256-amd64 = \"" + pinAMD64 + "\" # stale\n", "2 sha256-amd64"},
	{"arm64 single-quoted duplicate", "[gt-apply]\n" + pinTableLines + "sha256-arm64 = '" + pinARM64 + "'\n", "2 sha256-arm64"},
	{"arm64 uppercase duplicate", "[gt-apply]\n" + pinTableLines + "sha256-arm64 = \"" + strings.ToUpper(pinARM64) + "\"\n", "2 sha256-arm64"},
	{"arm64 63-character duplicate", "[gt-apply]\n" + pinTableLines + "sha256-arm64 = \"" + pinARM64[:63] + "\"\n", "2 sha256-arm64"},
	{"arm64 extra-spaces duplicate", "[gt-apply]\n" + pinTableLines + "sha256-arm64  = \"" + pinARM64 + "\"\n", "2 sha256-arm64"},
	{"arm64 trailing-comment duplicate", "[gt-apply]\n" + pinTableLines + "sha256-arm64 = \"" + pinARM64 + "\" # stale\n", "2 sha256-arm64"},
}

// pinRefused asserts a rewrite refused with an error naming wantErr and
// returned no bytes.
func pinRefused(t *testing.T, got []byte, err error, wantErr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("RewritePinLines error = %v, want one containing %q", err, wantErr)
	}
	if len(got) != 0 {
		t.Errorf("RewritePinLines returned %d bytes with the error, want none", len(got))
	}
}

func TestRewritePinLines(t *testing.T) {
	t.Parallel()
	newD := PinDigests{AMD64: pinARM64, ARM64: pinAMD64}
	tests := []struct {
		name    string
		in      string
		d       PinDigests
		want    string
		wantErr string
	}{
		{"both digest lines", pinRewriteManifest, newD, pinRewriteWant, ""},
		{"comment inside the table",
			strings.Replace(pinRewriteManifest, "[gt-apply]\n", "[gt-apply]\n# keep this comment\n\n", 1),
			newD,
			strings.Replace(pinRewriteWant, "[gt-apply]\n", "[gt-apply]\n# keep this comment\n\n", 1), ""},
		{"comments mention the keys",
			strings.Replace(pinRewriteManifest, "[gt-apply]\n", "[gt-apply]\n# sha256-amd64 = \""+pinAMD64+"\"\n  # sha256-arm64 = \""+pinARM64+"\"\n", 1),
			newD,
			strings.Replace(pinRewriteWant, "[gt-apply]\n", "[gt-apply]\n# sha256-amd64 = \""+pinAMD64+"\"\n  # sha256-arm64 = \""+pinARM64+"\"\n", 1), ""},
		{"CRLF line endings", strings.ReplaceAll(pinRewriteManifest, "\n", "\r\n"), newD, strings.ReplaceAll(pinRewriteWant, "\n", "\r\n"), ""},
		{"no final newline", strings.TrimSuffix(pinRewriteManifest, "\n"), newD, strings.TrimSuffix(pinRewriteWant, "\n"), ""},
		{"the same digests again", pinRewriteManifest, PinDigests{AMD64: pinAMD64, ARM64: pinARM64}, pinRewriteManifest, ""},
		{"new amd64 uppercase", pinRewriteManifest, PinDigests{AMD64: strings.ToUpper(pinAMD64), ARM64: pinARM64}, "", "new sha256-amd64"},
		{"new arm64 63 characters", pinRewriteManifest, PinDigests{AMD64: pinAMD64, ARM64: pinARM64[:63]}, "", "new sha256-arm64"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := RewritePinLines([]byte(tc.in), tc.d)
			if tc.wantErr != "" {
				pinRefused(t, got, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("RewritePinLines error: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("RewritePinLines = %q, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range pinMalformedManifests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := RewritePinLines([]byte(tc.manifest), newD)
			pinRefused(t, got, err, tc.wantErr)
		})
	}
}

func TestReadPinLines(t *testing.T) {
	t.Parallel()
	comments := strings.Replace(pinRewriteManifest, "[gt-apply]\n", "[gt-apply]\n# sha256-amd64 = \""+pinAMD64+"\"\n  # sha256-arm64 = \""+pinARM64+"\"\n", 1)
	for _, manifest := range []string{pinRewriteManifest, strings.ReplaceAll(pinRewriteManifest, "\n", "\r\n"), comments} {
		got, err := ReadPinLines([]byte(manifest))
		if err != nil || got != (PinDigests{AMD64: pinAMD64, ARM64: pinARM64}) {
			t.Errorf("ReadPinLines(%q) = %+v, %v", manifest, got, err)
		}
	}
	for _, tc := range pinMalformedManifests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadPinLines([]byte(tc.manifest))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadPinLines error = %v, want one containing %q", err, tc.wantErr)
			}
			if got != (PinDigests{}) {
				t.Errorf("ReadPinLines = %+v with the error, want no digests", got)
			}
			_, rwErr := RewritePinLines([]byte(tc.manifest), PinDigests{AMD64: pinARM64, ARM64: pinAMD64})
			if rwErr == nil || rwErr.Error() != err.Error() {
				t.Errorf("RewritePinLines error = %v, want the same as ReadPinLines' %v", rwErr, err)
			}
		})
	}
}
