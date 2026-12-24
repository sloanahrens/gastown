package daemon

import (
	"errors"
	"io"
	"log"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/jev/jevtest"
	jevsubmission "github.com/steveyegge/gastown/internal/jev/submission"
)

// The synthetic secrets a scrub test's state carries.
const (
	scrubTestToken = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	scrubTestHome  = "/home/alice"
)

// TestJevPatrolScrubKey: the patrol's scrub key is off when the config leaves
// it out and on when it is set, and the client the daemon builds from the
// settings it read scrubs the state only in the second case.
func TestJevPatrolScrubKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *JevSubmissionConfig
		scrubs bool
	}{
		{
			name:   "left out, the state goes as the battery built it",
			config: &JevSubmissionConfig{Enabled: true, USDPerBillionTokens: 3},
		},
		{
			name:   "set, the state is scrubbed before it is sent",
			config: &JevSubmissionConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: true}},
			scrubs: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := jevSubmissionSettingsFrom(t, tt.config)
			require.Equal(t, tt.scrubs, settings.Scrub)

			body := patrolBody(t, settings)
			if tt.scrubs {
				assert.NotContains(t, body, scrubTestToken)
				assert.NotContains(t, body, scrubTestHome)
			} else {
				assert.Contains(t, body, scrubTestToken, "without the key the state is untouched")
			}
		})
	}
}

// TestJevPatrolScrubCheckKey: the scrub_check key is off when the config leaves
// it out and on when it is set, and the daemon hands it to the pass builder
// independently of the scrub key.
func TestJevPatrolScrubCheckKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *JevSubmissionConfig
		check  bool
		scrub  bool
	}{
		{
			name:   "left out, no shadow check",
			config: &JevSubmissionConfig{Enabled: true, USDPerBillionTokens: 3},
		},
		{
			name:   "set, the check is on and the scrub key stays off",
			config: &JevSubmissionConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{ScrubCheck: true}},
			check:  true,
		},
		{
			name:   "set beside the scrub key, both are on",
			config: &JevSubmissionConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: true, ScrubCheck: true}},
			check:  true,
			scrub:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := jevSubmissionSettingsFrom(t, tt.config)
			assert.Equal(t, tt.check, settings.ScrubCheck)
			assert.Equal(t, tt.scrub, settings.Scrub)
		})
	}
}

// jevSubmissionSettingsFrom writes config as the town's patrol config, runs one
// jev_submission pass, and returns the settings the daemon handed the pass
// builder.
func jevSubmissionSettingsFrom(t *testing.T, config *JevSubmissionConfig) jevsubmission.Settings {
	t.Helper()
	town := t.TempDir()
	require.NoError(t, SavePatrolConfig(town, &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevSubmission: config}}))
	read, err := ReadPatrolConfig(town)
	require.NoError(t, err)

	d := &Daemon{
		config:       &Config{TownRoot: town},
		logger:       log.New(io.Discard, "", 0),
		patrolConfig: read,
	}
	var settings jevsubmission.Settings
	d.jevSubmissionOpen = func(_ string, s jevsubmission.Settings, _ io.Writer) (*jevsubmission.Pass, error) {
		settings = s
		return nil, errors.New("the test reads the settings and stops the pass")
	}
	d.runJevSubmission()
	return settings
}

// patrolBody sends a state holding both test secrets through the client the
// daemon builds from settings, and returns the body the client posted. The
// transport answers 502, so the call must fail with that status and the
// transport must have received exactly one request: a client that sends
// nothing fails here, not in the body checks.
func patrolBody(t *testing.T, settings jevsubmission.Settings) string {
	t.Helper()
	sink := &jevtest.PostedBody{}
	opts := append(jev.BatteryOptions(t.TempDir(), jevsubmission.Caller, nil, jev.BatteryScrub{Scrub: settings.Scrub}),
		jev.WithKey("test-key"),
		jev.WithBaseURL("http://jev.test/v1/systemone"),
		jev.WithHTTPClient(&http.Client{Transport: sink}))
	c, err := jev.NewClient(opts...)
	require.NoError(t, err)

	state := map[string]string{"log": "pushed with " + scrubTestToken + " from " + scrubTestHome + "/src"}
	_, err = c.Choice(t.Context(), state, "Which team should handle this?", map[string]string{"returns": "Exchanges"})
	var status *jev.StatusError
	require.ErrorAs(t, err, &status)
	require.Equal(t, http.StatusBadGateway, status.Status)
	require.Equal(t, 1, sink.Calls, "the state must reach the transport once")
	require.NotEmpty(t, sink.Body)
	return sink.Body
}
