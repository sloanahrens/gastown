package cmd

import (
	"bytes"
	"errors"
	"testing"
)

type renewFailingWriter struct{ writes int }

func (w *renewFailingWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("pipe closed")
}
func TestTownDeployerServeReportApplyRenewal(t *testing.T) {
	t.Parallel()
	names := []string{"an error prints one line", "a multi-line error is folded onto one line", "a nil error prints nothing"}
	errs := []error{errors.New("renew failed"), errors.New("renew failed:\n  token expired"), nil}
	wants := []string{"deployer: apply certificate renewal failed: renew failed\n", "deployer: apply certificate renewal failed: renew failed: token expired\n", ""}
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			reportApplyRenewal(&out, errs[i])
			if out.String() != wants[i] {
				t.Errorf("reportApplyRenewal = %q, want %q", out.String(), wants[i])
			}
		})
	}
}
func TestTownDeployerServeReportApplyRenewalFailedWriter(t *testing.T) {
	t.Parallel()
	out := &renewFailingWriter{}
	reportApplyRenewal(out, errors.New("renew failed"))
	if out.writes != 1 {
		t.Errorf("writes = %d, want 1", out.writes)
	}
}
