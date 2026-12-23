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
			// Each outbox file is refused, not replaced, when its aside file exists, and moved only when present.
			for _, f := range sandboxOutboxFiles {
				from, to := sandboxOutboxDir+"/"+f, sandboxOutboxAsideDir+"/"+f+"."+tt.tag
				check := `if test -f "` + from + `" && test -e "` + to + `"; then echo "aside file exists" >&2; exit 1; fi;`
				move := `if test -f "` + from + `"; then mv "` + from + `" "` + to + `" || exit 1; fi;`
				for _, line := range []string{check, move} {
					if !strings.Contains(scripts[0], line) {
						t.Errorf("script %q does not contain %q", scripts[0], line)
					}
				}
			}
			if strings.Contains(scripts[0], "rm ") {
				t.Errorf("script %q deletes with rm", scripts[0])
			}
		})
	}
}

// TestSandboxOutboxMoveAsideNamesCause: the script's aside-file marker on stderr names that
// cause; any other stderr is exec failed, and its text reaches no error.
func TestSandboxOutboxMoveAsideNamesCause(t *testing.T) {
	t.Parallel()
	const execFailed = "moving sandbox gt-capable outbox files aside: exec failed"
	tests := []struct {
		name, stderr, wantErr string
	}{
		{name: "aside_file_exists_is_named", stderr: "aside file exists\n", wantErr: "moving sandbox gt-capable outbox files aside: an aside file for this tag already exists"},
		{name: "other_stderr_is_exec_failed", stderr: "STDERR-MARKER", wantErr: execFailed},
		{name: "marker_inside_longer_line_is_exec_failed", stderr: "note: aside file exists, STDERR-MARKER", wantErr: execFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli := &sandbox.CLI{Run: func(_ context.Context, _ []string, _ []byte, _ []string) ([]byte, []byte, error) {
				return nil, []byte(tt.stderr), errors.New("exit status 1")
			}}
			err := sandboxOutboxMoveAsideWith(cli, "gt-capable", "hq-wisp-ovzpf")
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestSandboxOutboxMoveAsideChecksBeforeMoving: every aside-file check comes before the first
// mv, so a refusal on any file moves nothing.
func TestSandboxOutboxMoveAsideChecksBeforeMoving(t *testing.T) {
	t.Parallel()
	var script string
	cli := &sandbox.CLI{Run: func(_ context.Context, argv []string, _ []byte, _ []string) ([]byte, []byte, error) {
		script = argv[len(argv)-1]
		return nil, nil, nil
	}}
	if err := sandboxOutboxMoveAsideWith(cli, "gt-capable", "hq-wisp-ovzpf"); err != nil {
		t.Fatalf("move aside: %v", err)
	}
	lastTest, firstMv := strings.LastIndex(script, `test -e "`), strings.Index(script, `mv "`)
	if lastTest < 0 || firstMv < 0 || lastTest > firstMv {
		t.Errorf("script %q runs a destination test after its first mv (last test -e at %d, first mv at %d)", script, lastTest, firstMv)
	}
}
