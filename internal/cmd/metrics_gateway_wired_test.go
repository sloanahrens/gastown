package cmd

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/steveyegge/gastown/internal/metrics"
)

// TestMetricsGatewayWired holds each host constructor to wiring the metrics
// gateway check: gt-xzo9xr makes an extract with BdGateway unset refuse to run,
// so a constructor that leaves the field nil builds an extract that cannot run.
// Each subtest reads BdGateway off the constructor's own value and fails when
// it is nil, so deleting one assignment turns only that subtest red (gt-ax2nui).
func TestMetricsGatewayWired(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	cases := []struct {
		name string
		wire func(t *testing.T) metrics.BdGatewayCheck
	}{
		{
			name: "newTownMetricsCmd",
			wire: func(t *testing.T) metrics.BdGatewayCheck {
				var got metrics.BdGatewayCheck
				run := func(_ context.Context, _ string, c metrics.Commands) error {
					got = c.BdGateway
					return nil
				}
				cmd := newTownMetricsCmd(metrics.CommandExtract, "short", run)
				cmd.SetOut(&bytes.Buffer{})
				if err := cmd.RunE(cmd, nil); err != nil {
					t.Fatalf("RunE: %v", err)
				}
				return got
			},
		},
		{
			name: "analysisOptions",
			wire: func(t *testing.T) metrics.BdGatewayCheck {
				return analysisOptions(town).BdGateway
			},
		},
		{
			name: "hostWeeklyCommands",
			wire: func(t *testing.T) metrics.BdGatewayCheck {
				return hostWeeklyCommands(town, io.Discard).BdGateway
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.wire(t); got == nil {
				t.Errorf("%s leaves the metrics gateway check unset; want hostBdGateway()", tc.name)
			}
		})
	}
}
