package forgejo

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scheduled run reads trigger_event "schedule" while its event still reads
// "push", so the trigger is the only field that tells it from a push run.
func TestListRunsReadsTheTriggerEvent(t *testing.T) {
	t.Parallel()
	rec := &recorder{body: []byte(`{
	  "total_count": 1,
	  "workflow_runs": [
	    {"id": 93, "status": "failure", "event": "push", "trigger_event": "schedule",
	     "commit_sha": "cafe1234567890", "workflow_id": "post-land-integration.yml"}
	  ]
	}`)}
	c := newTestClient(t, rec)

	got, err := c.ListRuns(context.Background(), "gastownhall", "gastown", RunFilter{})
	require.NoError(t, err)
	require.Len(t, got.Runs, 1)
	assert.Equal(t, "schedule", got.Runs[0].TriggerEvent)
	assert.Equal(t, "push", got.Runs[0].Event)
}
