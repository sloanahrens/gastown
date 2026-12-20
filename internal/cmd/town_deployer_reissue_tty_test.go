package cmd

import (
	"errors"
	"io"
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
	const summary = "reissue alice: CN=alice"
	var out strings.Builder
	got, err := acceptedByPassword(&out)(summary)
	if want := summary + "\nApproved by the sudo password entered at the start of this run.\n"; err != nil || !got || out.String() != want {
		t.Errorf("acceptedByPassword = %v, %v, output %q; want true, nil, output %q", got, err, out.String(), want)
	}
	if got, err := acceptedByPassword(failWriter{})(summary); err == nil || got {
		t.Errorf("acceptedByPassword over a failed write = %v, %v; want false and the print error", got, err)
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
