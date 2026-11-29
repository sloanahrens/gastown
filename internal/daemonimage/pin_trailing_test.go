package daemonimage

import (
	"errors"
	"testing"
	"time"
)

func TestOldestMissingCommitTime(t *testing.T) {
	t.Parallel()
	f := newPinsGit()
	f.answer[pinsTestDir+" log --format=%ct "+pinsTestPin+".."+pinsTestMain] = "300\n100\n200\n"
	got, err := oldestMissingCommitTime(f.run, pinsTestDir, pinsTestPin, pinsTestMain)
	if err != nil {
		t.Fatalf("oldestMissingCommitTime: %v", err)
	}
	if want := time.Unix(100, 0); !got.Equal(want) {
		t.Errorf("oldest = %v, want %v: the smallest line, not the first or the last", got, want)
	}
}

func TestOldestMissingCommitTimeRefusals(t *testing.T) {
	t.Parallel()
	key := pinsTestDir + " log --format=%ct " + pinsTestPin + ".." + pinsTestMain
	for _, tc := range []struct {
		name  string
		setup func(*pinsGit)
	}{
		{"a failed log", func(f *pinsGit) { f.errs[key] = errors.New("bad object") }},
		{"a non-number line", func(f *pinsGit) { f.answer[key] = "300\nnot-a-time\n" }},
		{"an empty list", func(f *pinsGit) { f.answer[key] = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPinsGit()
			tc.setup(f)
			got, err := oldestMissingCommitTime(f.run, pinsTestDir, pinsTestPin, pinsTestMain)
			if err == nil || !got.IsZero() {
				t.Errorf("oldestMissingCommitTime = %v, %v; want the zero time and an error", got, err)
			}
		})
	}
}
