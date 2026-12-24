package land

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

// cancelOnCreate passes the limit once its first CreateFollowup has completed.
type cancelOnCreate struct {
	*followupFake
	cancel context.CancelFunc
}

func (c cancelOnCreate) CreateFollowup(spec FollowupSpec) (string, error) {
	id, err := c.followupFake.CreateFollowup(spec)
	c.cancel()
	return id, err
}

// cancelOnAppend passes the limit once its first AppendFollowup has completed.
type cancelOnAppend struct {
	*followupFake
	cancel context.CancelFunc
}

func (c cancelOnAppend) AppendFollowup(id string, add FollowupAddition) error {
	err := c.followupFake.AppendFollowup(id, add)
	c.cancel()
	return err
}

// blockingCreate holds its first CreateFollowup until release closes or the test ends.
type blockingCreate struct {
	*followupFake
	release <-chan struct{}
	ctx     context.Context
}

func (b blockingCreate) CreateFollowup(spec FollowupSpec) (string, error) {
	select {
	case <-b.release:
	case <-b.ctx.Done():
	}
	return b.followupFake.CreateFollowup(spec)
}

// commentTextsOn is the text of each comment on bead id, read for the test.
func commentTextsOn(t *testing.T, f *followupFixture, id string) []string {
	t.Helper()
	comments, err := f.bd.Comments(id)
	if err != nil {
		t.Fatal(err)
	}
	return commentTexts(comments)
}

// TestFollowupFeedPastLimitWritesNothing: past the limit a feed makes no create,
// append or comment, for a new finding or a repeat (gt-nrsxhf).
func TestFollowupFeedPastLimitWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, nil)
	f.fake.existing = []ExistingFollowup{{
		ID: "gt-old", Title: "swap the nil check", Status: "open",
		Labels: []string{FollowUpLabel, Fingerprint("internal/land/note.go", "swap the nil check")},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.lander.followupFeed(ctx, f.work, f.result, []FollowupCandidate{
		{ID: "a", Path: "internal/land/note.go", Title: "swap the nil check"},
		{ID: "b", Path: "docs/reference.md", Title: "name the error"},
	}, "")

	repeat, work := commentTextsOn(t, f, "gt-old"), commentTextsOn(t, f, "gt-abc")
	if n := len(f.fake.created) + len(f.fake.appended) + len(repeat) + len(work); n != 0 {
		t.Errorf("%d writes past the limit, want none (created %d, appended %d, repeat comments %d, work comments %d)",
			n, len(f.fake.created), len(f.fake.appended), len(repeat), len(work))
	}
}

// TestFollowupFeedPastLimitInsideCreateKeepsFiledGroup: a limit passed inside the
// first create stops the second group; the work bead names the first bead.
func TestFollowupFeedPastLimitInsideCreateKeepsFiledGroup(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.lander.Followups = cancelOnCreate{followupFake: f.fake, cancel: cancel}
	f.lander.followupFeed(ctx, f.work, f.result, []FollowupCandidate{
		{ID: "a", Path: "docs/reference.md", Title: "name the error"},
		{ID: "b", Path: "internal/daemon/landing_worker.go", Title: "swap the nil check"},
	}, "")

	if len(f.fake.created) != 1 {
		t.Fatalf("created %d beads, want only the first group's", len(f.fake.created))
	}
	want := "follow-up filed for this landing: gt-filed (om approved at 0.80)"
	if got := commentTextsOn(t, f, "gt-abc"); len(got) != 1 || got[0] != want {
		t.Fatalf("comments = %q, want %q", got, want)
	}
}

// TestFollowupFeedPastLimitInsideAppendKeepsTheAppend: a limit passed inside the
// first append stops later appends and creates; the work bead names the bundle.
func TestFollowupFeedPastLimitInsideAppendKeepsTheAppend(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, nil)
	f.fake.existing = []ExistingFollowup{openBundleFor(followupDay, "internal/land/note.go", "open")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.lander.Followups = cancelOnAppend{followupFake: f.fake, cancel: cancel}
	// zz.go is planned after note.go and would need a bead of its own.
	f.lander.followupFeed(ctx, f.work, f.result, []FollowupCandidate{
		{ID: "a", Path: "internal/land/note.go", Title: "name the error"},
		{ID: "b", Path: "internal/land/zz.go", Title: "swap the nil check"},
	}, "")

	if len(f.fake.appended) != 1 || f.fake.appended[0].ID != "gt-bundle" {
		t.Fatalf("appended %v, want one append to gt-bundle", f.fake.appended)
	}
	if len(f.fake.created) != 0 {
		t.Fatalf("created %d beads after the limit, want none", len(f.fake.created))
	}
	want := "appended to the open follow-up for this landing: gt-bundle (om approved at 0.80)"
	if got := commentTextsOn(t, f, "gt-abc"); len(got) != 1 || got[0] != want {
		t.Fatalf("comments = %q, want %q", got, want)
	}
}

// TestFollowupFeedPastLimitLogsOnceAndWritesNothingAfter: a create that outlives
// the limit does not hold the landing. The run is logged once at the limit; when
// the write is released, its bead is filed and the work bead is the only later write.
func TestFollowupFeedPastLimitLogsOnceAndWritesNothingAfter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		f := newFollowupFixture(t, 0.8, []Finding{
			minorAt("docs/reference.md", 6, "name the error"),
			minorAt("internal/daemon/landing_worker.go", 4, "swap the nil check"),
		})
		f.lander.Followups = blockingCreate{followupFake: f.fake, release: release, ctx: t.Context()}
		var out strings.Builder
		f.lander.Out = &out

		f.lander.fileFollowups(f.repo, "base", f.work, f.result)
		const timeoutLine = "[land] gt-abc: the follow-up feed did not finish in 20s; the landing is unaffected; landing 01234567 has 2 finding(s), and any without a follow-up bead remain in the verdict record\n"
		if got := out.String(); got != timeoutLine {
			t.Errorf("log at the limit = %q, want the timeout line once", got)
		}

		close(release)
		synctest.Wait()
		if got := out.String(); got != timeoutLine {
			t.Errorf("log after the release = %q, want it unchanged", got)
		}
		if len(f.fake.created) != 1 || len(f.fake.appended) != 0 {
			t.Errorf("after the release: created %d, appended %d; want the write in flight and no append",
				len(f.fake.created), len(f.fake.appended))
		}
		want := "follow-up filed for this landing: gt-filed (om approved at 0.80)"
		if got := commentTextsOn(t, f, "gt-abc"); len(got) != 1 || got[0] != want {
			t.Errorf("work bead comments = %q, want the one %q", got, want)
		}
	})
}
