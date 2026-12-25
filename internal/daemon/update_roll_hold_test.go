package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// TestUpdateRollHeldByPerson drives a pod roll through the production heartbeat
// with no roll hold, with a hold set, and with a garbled hold record: only the
// clear row creates a Job, a hold logs its owner, and a garbled record holds
// naming the file.
func TestUpdateRollHeldByPerson(t *testing.T) {
	t.Parallel()
	heldSince := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		setup      func(t *testing.T, r *updateJobRig)
		wantCreate bool
		wantLog    string
		nameFile   bool
	}{
		{
			name:       "no hold starts the roll",
			setup:      func(*testing.T, *updateJobRig) {},
			wantCreate: true,
			wantLog:    "created Job gt-update-",
		},
		{
			name: "a hold set stops the roll and names its owner",
			setup: func(t *testing.T, r *updateJobRig) {
				require.NoError(t, update.WriteRollHold(r.town, update.RollHold{
					Owner: "operator", Reason: "deployer sitting", Since: heldSince,
				}))
			},
			wantLog: "update rolls held by operator since 2026-12-25T11:00:00Z: deployer sitting",
		},
		{
			name: "a garbled hold file holds and names the file",
			setup: func(t *testing.T, r *updateJobRig) {
				require.NoError(t, os.MkdirAll(update.Dir(r.town), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(update.Dir(r.town), "roll-hold.json"), []byte("{not json"), 0o600))
			},
			wantLog:  "the roll hold cannot be read: parse roll hold ",
			nameFile: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
			green := r.commits[2]
			r.pairFor(t, green, true, true)
			tt.setup(t, r)

			r.d.triggerUpdate()

			if tt.wantCreate {
				assert.Equal(t, []string{"gt-update-" + green[:12]}, r.cluster.calls, "the clear roll did not create its Job")
			} else {
				assert.Empty(t, r.cluster.calls, "a held roll created a Job")
			}
			assert.Contains(t, r.logs.String(), tt.wantLog)
			if tt.nameFile {
				assert.Contains(t, r.logs.String(), filepath.Join(update.Dir(r.town), "roll-hold.json"), "the reason does not name the hold file")
			}
		})
	}
}
