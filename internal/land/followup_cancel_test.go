package land

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// cancelOnCreate passes the limit inside its first CreateFollowup (gt-nrsxhf).
type cancelOnCreate struct {
	*followupFake
	cancel context.CancelFunc
}

func (c cancelOnCreate) CreateFollowup(spec FollowupSpec) (string, error) {
	id, err := c.followupFake.CreateFollowup(spec)
	c.cancel()
	return id, err
}

// cutFindings are two findings in two packages, so the feed files two groups.
func cutFindings() []FollowupCandidate {
	return []FollowupCandidate{
		{ID: "a", Path: "docs/reference.md", Title: "name the error"},
		{ID: "b", Path: "internal/daemon/landing_worker.go", Title: "swap the nil check"},
	}
}

func unfiledLine(id string) string {
	return "[land] gt-abc: no follow-up bead for finding " + id + " of landing 01234567: the feed passed its time limit; the finding remains in the verdict record"
}

// TestFollowupFeedPastLimitWritesNothing: past the limit, each finding is logged once.
func TestFollowupFeedPastLimitWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, nil)
	var log strings.Builder
	f.lander.Out = &log
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.lander.followupFeed(ctx, f.work, f.result, cutFindings(), "")

	comments, err := f.bd.Comments("gt-abc")
	if n := len(f.fake.created) + len(f.fake.appended) + len(comments); n != 0 || err != nil {
		t.Errorf("%d writes past the limit (err %v), want none", n, err)
	}
	got := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
	want := []string{unfiledLine("a"), unfiledLine("b")}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want one per new finding %q", got, want)
	}
}

// TestFollowupFeedPastLimitInsideCreateKeepsFiledGroup: the second group is not
// created, and only its finding is logged.
func TestFollowupFeedPastLimitInsideCreateKeepsFiledGroup(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, nil)
	var log strings.Builder
	f.lander.Out = &log
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.lander.Followups = cancelOnCreate{followupFake: f.fake, cancel: cancel}
	findings := cutFindings()
	f.lander.followupFeed(ctx, f.work, f.result, findings, "")

	if len(f.fake.created) != 1 {
		t.Fatalf("created %d beads, want only the first group's", len(f.fake.created))
	}
	// followupGroups sorts by cut key, so group 0 is the one the feed filed.
	unfiled := followupGroups(findings)[1].Findings[0].ID
	got := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
	if want := []string{unfiledLine(unfiled)}; !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want only %q", got, want)
	}
	comments, err := f.bd.Comments("gt-abc")
	if err != nil || len(comments) != 0 {
		t.Errorf("work bead got %d comments (err %v) after the limit, want none", len(comments), err)
	}
}
