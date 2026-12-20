package land

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

func TestAttributionLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		msg  string
		want bool
	}{
		{"feat: x\n\nCo-Authored-By: Claude Opus <noreply@anthropic.com>", true},
		{"feat: x\n\nco-authored-by: Anthropic Bot <bot@example.com>", true},
		{"feat: x\n\nSigned-off-by: Claude <c@example.com>", true},
		{"feat: x\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", true},
		{"feat: x\n\nGenerated with Claude", true},
		{"feat: x\n\nsome 🤖 badge", true},
		// Product mentions are not attribution (2026-09-30 false positives).
		{"fix: Claude Code hooks fire on Bash(*)", false},
		{"docs: explain the anthropic API key rotation", false},
		{"feat: x\n\nCo-Authored-By: Jane Doe <jane@example.com>", false},
		{"feat: x\n\nSigned-off-by: Test Operator <operator@example.test>", false},
		{"feat: generated with go generate", false},
	} {
		if got := AttributionLine(tc.msg) != ""; got != tc.want {
			t.Errorf("AttributionLine(%q) found=%v, want %v", tc.msg, got, tc.want)
		}
	}
}

func TestLandRefusesAttributionTrailerAsRework(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.setBranch("feat: add b\n\nCo-Authored-By: Claude Opus <noreply@anthropic.com>")
	l := f.lander()
	l.RangeChecks = []RangeCheck{AttributionCheck}
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectPolicy, LabelRework)
	if !strings.Contains(rej.Reason, "attribution") {
		t.Errorf("reason %q does not name the attribution", rej.Reason)
	}
	if len(f.gate.dirs) != 0 {
		t.Error("an attributed range was gated")
	}
}

func TestLandAllowsProductMention(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.setBranch("fix: Claude Code hooks fire on every Bash call")
	l := f.lander()
	l.RangeChecks = []RangeCheck{AttributionCheck}
	// The same landing also proves a disabled review lands as "skipped".
	l.Reviewer = SkipReviewer{}
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Errorf("origin/main = %s, want %s", got, res.LandedCommit)
	}
	if lines := f.landingLines(); len(lines) != 1 || !strings.Contains(lines[0], `"om_verdict":"skipped"`) {
		t.Errorf("landing record: %q", lines)
	}
}

// attributionReader answers CommitMessages by its two arguments, else fails.
type attributionReader map[[2]string][]git.CommitMessage

func (r attributionReader) CommitMessages(base, head string) ([]git.CommitMessage, error) {
	if msgs, ok := r[[2]string{base, head}]; ok {
		return msgs, nil
	}
	return nil, errors.New("no fake range " + base + ".." + head)
}

func (attributionReader) AddedFiles(string, string) ([]git.AddedFile, error) {
	return nil, errors.New("unused")
}
func (attributionReader) BlobBytes(string) ([]byte, error) { return nil, errors.New("unused") }

func TestAttributionCheckSkipping(t *testing.T) {
	t.Parallel()
	const base, head, up = "base", "head", "upstream"
	ancestor := git.CommitMessage{SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Message: "feat: x\n\nCo-Authored-By: Claude Opus <noreply@anthropic.com>"}
	ours := git.CommitMessage{SHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Message: "feat: plain"}
	own := git.CommitMessage{SHA: "cccccccccccccccccccccccccccccccccccccccc", Message: "feat: x\n\nCo-Authored-By: Claude Opus <noreply@anthropic.com>"}
	merge := git.CommitMessage{SHA: "dddddddddddddddddddddddddddddddddddddddd", Message: "Merge branch 'x'\n\nCo-Authored-By: Claude <noreply@anthropic.com>"}
	for _, tc := range []struct {
		name, ref, refused, wantErr string // refused: short sha the rejection names
		ranges                      attributionReader
	}{
		{"upstream ancestor passes", up, "", "", attributionReader{{base, head}: {ancestor, ours}, {up, head}: {ours}}},
		{"own commit in both ranges refused", up, "cccccccc", "", attributionReader{{base, head}: {own}, {up, head}: {own}}},
		{"merge commit in both ranges refused", up, "dddddddd", "", attributionReader{{base, head}: {merge}, {up, head}: {merge}}},
		{"upstream read error skips nothing", up, "", "reading commit messages upstream..head", attributionReader{{base, head}: {ancestor}}},
		{"base read error skips nothing", up, "", "reading commit messages base..head", attributionReader{{up, head}: {ours}}},
		{"empty ref is AttributionCheck", "", "cccccccc", "", attributionReader{{base, head}: {own}}},
	} {
		rej, err := AttributionCheckSkipping(tc.ref)(tc.ranges, base, head)
		switch {
		case tc.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || rej != nil {
				t.Errorf("%s: err=%v rejection=%+v, want an error containing %q and no rejection", tc.name, err, rej, tc.wantErr)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.refused == "" && rej != nil:
			t.Errorf("%s: passing range refused: %s", tc.name, rej.Reason)
		case tc.refused != "" && (rej == nil || rej.Kind != RejectPolicy || !rej.Rework ||
			!strings.Contains(rej.Reason, tc.refused) || !strings.Contains(rej.Reason, "carries AI attribution")):
			t.Errorf("%s: rejection=%+v, want policy rework naming %s", tc.name, rej, tc.refused)
		}
	}
}
