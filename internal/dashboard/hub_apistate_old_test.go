package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// /api/state's old names each started poll whose last run ended more than twice its interval before the request, sorted.
func TestAPIStateOldRows(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		feed, jobs  bool
		ago         time.Duration
		old, unread []string
	}{
		{"a run past twice its interval is old", true, true, 21 * time.Second, []string{"pollFeed"}, nil},
		{"a run exactly twice its interval is not old", true, true, 20 * time.Second, nil, nil},
		{"a run within twice its interval is not old", true, true, 19 * time.Second, nil, nil},
		{"each poll is judged by its own interval, sorted", true, true, 61 * time.Second, []string{"pollFeed", "pollJobs"}, nil},
		{"a poll that never ran is unread, not old", false, false, 5 * time.Minute, nil, []string{"pollFeed", "pollJobs"}},
		{"a ran poll is old while a never-run poll stays unread", true, false, 5 * time.Minute, []string{"pollFeed"}, []string{"pollJobs"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			now := t0
			h := startedWithoutRun(t, Config{
				Feed: func() []Entry { return []Entry{{Text: "entry"}} }, FeedEvery: 10 * time.Second,
				Jobs: func() *Jobs { return nil }, JobsEvery: 30 * time.Second,
				Now: func() time.Time { return now },
			})
			if c.feed {
				h.runPoll(context.Background(), h.pollFeed)
			}
			if c.jobs {
				h.runPoll(context.Background(), h.pollJobs)
			}
			now = t0.Add(c.ago)
			st := askAPIState(t, h, context.Background(), "the /api/state request did not answer")
			assert.Equal(t, c.old, st.Old, "old")
			assert.Equal(t, c.unread, st.Unread, "unread")
			_, has := answerKeys(t, h)["old"]
			assert.Equal(t, c.old != nil, has, "old key")
			assert.Nil(t, h.State().Old, "State() carries no old")
		})
	}
}
