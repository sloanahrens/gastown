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
	"github.com/steveyegge/gastown/internal/jev/progress"
)

// The synthetic secrets a scrub test's state carries.
const (
	scrubTestToken = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	scrubTestHome  = "/home/alice"
)

// TestJevPatrolScrubKey: the patrol's scrub key is on when the config leaves it
// out or sets it true, and off only when it says false. The client the daemon
// builds from the settings it read scrubs the state exactly when they say on.
func TestJevPatrolScrubKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *JevProgressConfig
		scrubs bool
	}{
		{
			name:   "left out, the state is scrubbed before it is sent",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3},
			scrubs: true,
		},
		{
			name:   "no jev_progress block, the state is scrubbed before it is sent",
			config: nil,
			scrubs: true,
		},
		{
			name:   "set true, the state is scrubbed before it is sent",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: boolPtr(true)}},
			scrubs: true,
		},
		{
			name:   "set false, the state goes as the battery built it",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: boolPtr(false)}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := jevProgressSettingsFrom(t, tt.config)
			require.Equal(t, tt.scrubs, settings.Scrub)

			body := patrolBody(t, settings)
			if tt.scrubs {
				assert.NotContains(t, body, scrubTestToken)
				assert.NotContains(t, body, scrubTestHome)
			} else {
				assert.Contains(t, body, scrubTestToken, "with scrub false the state is untouched")
			}
		})
	}
}

// TestJevPatrolScrubCheckKey: the scrub_check key is off when the config leaves
// it out and on when it is set, and the daemon hands it to the pass builder
// independently of the scrub key, which is on unless it says false.
func TestJevPatrolScrubCheckKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *JevProgressConfig
		check  bool
		scrub  bool
	}{
		{
			name:   "left out, no shadow check and the scrub key is on",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3},
			scrub:  true,
		},
		{
			name:   "set, the check is on and the scrub key says false",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: boolPtr(false), ScrubCheck: true}},
			check:  true,
		},
		{
			name:   "set beside the scrub key, both are on",
			config: &JevProgressConfig{Enabled: true, USDPerBillionTokens: 3, JevScrub: JevScrub{Scrub: boolPtr(true), ScrubCheck: true}},
			check:  true,
			scrub:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := jevProgressSettingsFrom(t, tt.config)
			assert.Equal(t, tt.check, settings.ScrubCheck)
			assert.Equal(t, tt.scrub, settings.Scrub)
		})
	}
}

// jevProgressSettingsFrom writes config as the town's patrol config, runs one
// jev_progress pass, and returns the settings the daemon handed the pass
// builder.
func jevProgressSettingsFrom(t *testing.T, config *JevProgressConfig) progress.Settings {
	t.Helper()
	town := t.TempDir()
	require.NoError(t, SavePatrolConfig(town, &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevProgress: config}}))
	read, err := ReadPatrolConfig(town)
	require.NoError(t, err)

	d := &Daemon{
		config:       &Config{TownRoot: town},
		logger:       log.New(io.Discard, "", 0),
		patrolConfig: read,
	}
	var settings progress.Settings
	d.jevProgressOpen = func(_ string, _ *progress.Queue, s progress.Settings, _ io.Writer) (*progress.Pass, error) {
		settings = s
		return nil, errors.New("the test reads the settings and stops the pass")
	}
	d.runJevProgress()
	return settings
}

// patrolBody sends a state holding both test secrets through the client the
// daemon builds from settings, and returns the body the client posted. The
// transport answers 502, so the call must fail with that status and the
// transport must have received exactly one request: a client that sends
// nothing fails here, not in the body checks.
func patrolBody(t *testing.T, settings progress.Settings) string {
	t.Helper()
	sink := &jevtest.PostedBody{}
	opts := append(jev.BatteryOptions(t.TempDir(), progress.Caller, nil, jev.BatteryScrub{Scrub: settings.Scrub}),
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
