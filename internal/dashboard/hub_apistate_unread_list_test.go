package dashboard

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startedWithoutRun builds a hub whose Run has started the pollers cfg wires, with
// no poll run: Run's context has already ended, so no worker gets a tick.
func startedWithoutRun(t *testing.T, cfg Config) *Hub {
	t.Helper()
	h := NewHub(cfg)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(ended)
	return h
}

// A started poller is listed in a /api/state answer's unread until its run lands
// in Polls. A poll whose read failed has run, so it is not listed (gt-f1i1bp).
func TestAPIStateListsAStartedPollerUntilItRuns(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		cfg    Config
		poll   func(*Hub) func()
		listed string
	}{
		{"a started poller with no run is listed, then gone once it has run",
			Config{Feed: func() []Entry { return []Entry{{Text: "entry"}} }},
			func(h *Hub) func() { return h.pollFeed }, "pollFeed"},
		{"a poll whose read failed has run and is not listed",
			Config{Jobs: func() *Jobs { return nil }},
			func(h *Hub) func() { return h.pollJobs }, "pollJobs"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h := startedWithoutRun(t, c.cfg)

			st := askAPIState(t, h, ctx, "the /api/state request did not answer")
			assert.Equal(t, []string{c.listed}, st.Unread, "the started poller before its run")

			h.runPoll(ctx, c.poll(h))

			st = askAPIState(t, h, ctx, "the /api/state request did not answer after the run")
			assert.Empty(t, st.Unread, "the poller once it has run")
		})
	}
}

// Only the started poller is listed. Once every started poller has run the answer
// has no unread key, and State() never carries one (gt-f1i1bp).
func TestAPIStateUnreadKeyIsAbsentOnceEveryStartedPollerRuns(t *testing.T) {
	t.Parallel()

	h := startedWithoutRun(t, Config{Feed: func() []Entry { return []Entry{{Text: "entry"}} }})

	assert.Nil(t, h.State().Unread, "State() names no unread poller")
	assert.JSONEq(t, `["pollFeed"]`, string(answerKeys(t, h)["unread"]), "the answer names only the started poller")

	h.runPoll(context.Background(), h.pollFeed)

	_, has := answerKeys(t, h)["unread"]
	assert.False(t, has, "the answer has no unread key once every started poller has run")
}

// answerKeys is the top-level keys of the JSON /api/state answers with now.
func answerKeys(t *testing.T, h *Hub) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(h.answerState(context.Background(), false))
	require.NoError(t, err)
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &keys))
	return keys
}
