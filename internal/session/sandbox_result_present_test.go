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

// TestSandboxOutboxMoveAside: a plain tag moves the leftover files aside with mv
// and no rm; a tag that is not a plain name runs nothing; a failed exec is an error.
func TestSandboxOutboxMoveAside(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, tag         string
		runErr            error
		wantExec, wantErr bool
	}{
		{name: "valid_tag_moves_files_aside", tag: "hq-wisp-ovzpf", wantExec: true},
		{name: "slash_in_tag_is_refused", tag: "a/b", wantErr: true},
		{name: "space_in_tag_is_refused", tag: "a b", wantErr: true},
		{name: "leading_dot_in_tag_is_refused", tag: ".a", wantErr: true},
		{name: "65_character_tag_is_refused", tag: strings.Repeat("a", 65), wantErr: true},
		{name: "exec_fails_is_an_error", tag: "hq-wisp-ovzpf", runErr: errors.New("exit status 1: STDERR-MARKER"), wantExec: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var scripts []string
			cli := &sandbox.CLI{Run: func(_ context.Context, argv []string, _ []byte, _ []string) ([]byte, []byte, error) {
				scripts = append(scripts, argv[len(argv)-1])
				return nil, []byte("STDERR-MARKER"), tt.runErr
			}}
			err := sandboxOutboxMoveAsideWith(cli, "gt-capable", tt.tag)
			if (err != nil) != tt.wantErr || strings.Contains(fmt.Sprint(err), "STDERR-MARKER") {
				t.Fatalf("error = %v, want error %v without the exec's stderr", err, tt.wantErr)
			}
			if !tt.wantExec {
				if len(scripts) != 0 {
					t.Fatalf("refused tag ran %d exec(s), want none", len(scripts))
				}
				return
			}
			if len(scripts) != 1 {
				t.Fatalf("ran %d exec(s), want 1", len(scripts))
			}
			for _, want := range []string{"outbox-aside", "result.json", "notes.md", tt.tag, "mv "} {
				if !strings.Contains(scripts[0], want) {
					t.Errorf("script %q does not contain %q", scripts[0], want)
				}
			}
			// Each outbox file is skipped when absent and refused, not replaced, when its aside file exists.
			for _, f := range sandboxOutboxFiles {
				from, to := sandboxOutboxDir+"/"+f, sandboxOutboxAsideDir+"/"+f+"."+tt.tag
				guard := `if test -f "` + from + `"; then if test -e "` + to + `"; then echo "aside file exists" >&2; exit 1; fi; mv "` + from + `" "` + to + `" || exit 1; fi;`
				if !strings.Contains(scripts[0], guard) {
					t.Errorf("script %q does not refuse to replace %s with the guard %q", scripts[0], to, guard)
				}
			}
			if strings.Contains(scripts[0], "rm ") {
				t.Errorf("script %q deletes with rm", scripts[0])
			}
		})
	}
}
