package session

import (
	"context"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestSandboxOutboxResultPresent: present/absent are true/false; a failed exec or unknown answer is an error.
func TestSandboxOutboxResultPresent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		stdout  string
		runErr  error
		want    bool
		wantErr bool
	}{
		{name: "result_is_present", stdout: "present\n", want: true},
		{name: "result_is_absent", stdout: "absent\n", want: false},
		{name: "exec_fails_is_an_error", runErr: context.Canceled, wantErr: true},
		{name: "unknown_answer_is_an_error", stdout: "maybe\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var argv []string
			cli := &sandbox.CLI{Run: func(_ context.Context, a []string, _ []byte, _ []string) ([]byte, []byte, error) {
				argv = append([]string(nil), a...)
				return []byte(tt.stdout), nil, tt.runErr
			}}
			got, err := sandboxOutboxResultPresentWith(cli, "gt-capable")
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("outbox result present = %v, want %v", got, tt.want)
			}
			if want := sandboxOutboxDir + "/" + sandboxOutboxResult; !strings.Contains(strings.Join(argv, " "), want) {
				t.Errorf("exec argv %q does not test %s", argv, want)
			}
		})
	}
}
