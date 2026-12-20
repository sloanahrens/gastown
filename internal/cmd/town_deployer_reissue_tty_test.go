package cmd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

// ttyFake is an in-memory controlling terminal: it reads answer and records writes.
type ttyFake struct {
	io.Reader
	out    strings.Builder
	closed bool
}

func (f *ttyFake) Write(p []byte) (int, error) { return f.out.Write(p) }
func (f *ttyFake) Close() error                { f.closed = true; return nil }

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

func TestTownDeployerReissueConfirm(t *testing.T) {
	t.Parallel()
	boom := errors.New("terminal failed")
	const summary = "reissue alice: CN=alice"
	rows := []struct {
		name, answer     string
		openErr, readErr error
		want             bool
	}{
		{"yes", "yes\n", nil, nil, true}, {"y", "y\n", nil, nil, false},
		{"YES", "YES\n", nil, nil, false}, {"yes please", "yes please\n", nil, nil, false},
		{"empty", "\n", nil, nil, false}, {"no", "no\n", nil, nil, false},
		{"open error", "", boom, nil, false}, {"read error", "", nil, boom, false},
		{"summary to terminal", "no\n", nil, nil, false},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tty := &ttyFake{Reader: strings.NewReader(tt.answer)}
			if tt.readErr != nil {
				tty.Reader = iotest.ErrReader(tt.readErr)
			}
			got, err := ttyConfirm(func() (io.ReadWriteCloser, error) { return tty, tt.openErr })(summary)
			if tt.openErr != nil || tt.readErr != nil {
				if !errors.Is(err, boom) || got {
					t.Fatalf("ttyConfirm = %v, %v; want false, %v", got, err, boom)
				}
			} else if err != nil || got != tt.want {
				t.Fatalf("ttyConfirm = %v, %v; want %v, nil", got, err, tt.want)
			}
			if tt.openErr == nil && (!tty.closed || !strings.Contains(tty.out.String(), summary)) {
				t.Fatalf("closed=%v, terminal=%q; want closed with the summary", tty.closed, tty.out.String())
			}
		})
	}
}
