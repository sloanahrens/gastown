package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAcceptedByPassword: the approval prints the summary and the sentence and returns true; a failed print refuses.
func TestAcceptedByPassword(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	got, err := acceptedByPassword(&out)("reissue alice: CN=alice")
	if want := "reissue alice: CN=alice\nApproved by the sudo password entered at the start of this run.\n"; err != nil || !got || out.String() != want {
		t.Errorf("acceptedByPassword = %v, %v, output %q; want true, nil, output %q", got, err, out.String(), want)
	}
	if got, err := acceptedByPassword(failWriter{})("reissue alice: CN=alice"); err == nil || got {
		t.Errorf("acceptedByPassword over a failed write = %v, %v; want false and the print error", got, err)
	}
}

// TestReissueSudoRunRefusesOtherPrograms: sudoRun refuses an argv that starts with another program and runs nothing.
func TestReissueSudoRunRefusesOtherPrograms(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "ran")
	err := sudoRun([]string{"/usr/bin/touch", marker})
	if _, statErr := os.Stat(marker); err == nil || !strings.Contains(err.Error(), "/usr/bin/touch") || !os.IsNotExist(statErr) {
		t.Errorf("sudoRun(touch) = %v, marker stat %v; want a refusal naming /usr/bin/touch and touch not run", err, statErr)
	}
	if err := sudoRun(nil); err == nil || !strings.Contains(err.Error(), "/usr/bin/sudo") {
		t.Errorf("sudoRun(nil) = %v; want a refusal naming /usr/bin/sudo", err)
	}
}
