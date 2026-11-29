package squashrehearsal

import (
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
		{name: "conflicted", result: doltsquash.RunResult{Swap: doltsquash.SwapResult{Conflict: &doltsquash.SwapConflict{Commit: "abc123"}}}, wantErr: doltsquash.SwapConflict{Commit: "abc123"}.String()},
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
		{name: "not dropped without a reason", result: doltsquash.RetainResult{}, wantErr: "the old branches were not dropped"},
	}
	for _, tc := range retain {
		t.Run("retain/"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertJudge(t, JudgeRetain(tc.result), tc.wantErr)
		})
	}
}

// assertJudge wants nil for an empty wantErr, else the prefixed exact message.
func assertJudge(t *testing.T, err error, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if err != nil {
			t.Fatalf("judgement = %v, want nil", err)
		}
		return
	}
	if want := "squash rehearsal: " + wantErr; err == nil || err.Error() != want {
		t.Fatalf("judgement = %v, want %q", err, want)
	}
}
