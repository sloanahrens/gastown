package squashrehearsal

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearseJudge holds both judgements to every outcome they decide.
func TestSquashRehearseJudge(t *testing.T) {
	t.Parallel()
	squash := []struct {
		name    string
		result  doltsquash.RunResult
		wantErr string
	}{
		{name: "clean", result: doltsquash.RunResult{}},
		{name: "held", result: doltsquash.RunResult{Held: true}, wantErr: "the run held, so no step ran"},
		{name: "conflicted", result: doltsquash.RunResult{Swap: doltsquash.SwapResult{Conflict: &doltsquash.SwapConflict{Commit: "abc123"}}}, wantErr: "the pick of abc123 left conflicts"},
	}
	for _, tc := range squash {
		t.Run("squash/"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertJudge(t, JudgeSquash(tc.result), tc.wantErr)
		})
	}
	retain := []struct {
		name    string
		result  doltsquash.RetainResult
		wantErr string
	}{
		{name: "dropped", result: doltsquash.RetainResult{Dropped: true}},
		{name: "not dropped", result: doltsquash.RetainResult{Reason: "held: kept until tomorrow"}, wantErr: "held: kept until tomorrow"},
	}
	for _, tc := range retain {
		t.Run("retain/"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertJudge(t, JudgeRetain(tc.result), tc.wantErr)
		})
	}
}

// assertJudge asserts a judgement against wantErr, empty meaning it must pass.
func assertJudge(t *testing.T, err error, wantErr string) {
	t.Helper()
	if wantErr == "" && err != nil {
		t.Fatalf("judgement = %v, want nil", err)
	}
	if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
		t.Fatalf("judgement = %v, want error containing %q", err, wantErr)
	}
}
