package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestSandboxOutboxResultPresent: present and absent answer true and false; a
// failed exec or an unknown answer is an error.
func TestSandboxOutboxResultPresent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, stdout, stderr string
		runErr               error
		want, wantErr        bool
	}{
		{name: "result_is_present", stdout: "present\n", want: true},
		{name: "result_is_absent", stdout: "absent\n", want: false},
		{name: "exec_fails_is_an_error", stderr: "STDERR-MARKER", runErr: errors.New("exit status 1: STDERR-MARKER"), wantErr: true},
		{name: "unknown_answer_is_an_error", stdout: "maybe\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli := &sandbox.CLI{Run: func(_ context.Context, _ []string, _ []byte, _ []string) ([]byte, []byte, error) {
				return []byte(tt.stdout), []byte(tt.stderr), tt.runErr
			}}
			got, err := sandboxOutboxResultPresentWith(cli, "gt-capable")
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("outbox result present = %v, want %v", got, tt.want)
			}
			if strings.Contains(fmt.Sprint(err), "STDERR-MARKER") {
				t.Errorf("returned error %v carries the exec's stderr", err)
			}
		})
	}
}
