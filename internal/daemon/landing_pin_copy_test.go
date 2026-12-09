package daemon

import (
	"bytes"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
)

// TestWirePinCopy: only a listed rig with clean trust paths gets the setting,
// as a copy; every other input leaves the Lander as built and logs nothing (dv-2t4cs).
func TestWirePinCopy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  *config.LandingWorkerConfig
		want []string
	}{
		{"a listed rig with trust paths", &config.LandingWorkerConfig{PinCopy: &config.PinCopyConfig{Rigs: []string{"gastown"}, TrustPaths: []string{"Makefile", "cmd/"}}}, []string{"Makefile", "cmd/"}},
		{"a nil config", nil, nil},
		{"an unlisted rig", &config.LandingWorkerConfig{PinCopy: &config.PinCopyConfig{Rigs: []string{"longeye"}, TrustPaths: []string{"Makefile"}}}, nil},
		{"an empty trust-path list", &config.LandingWorkerConfig{PinCopy: &config.PinCopyConfig{Rigs: []string{"gastown"}}}, nil},
		{"an unclean trust path", &config.LandingWorkerConfig{PinCopy: &config.PinCopyConfig{Rigs: []string{"gastown"}, TrustPaths: []string{"../Makefile"}}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			d := &Daemon{logger: log.New(&logs, "", 0)}
			l := &land.Lander{}
			d.wirePinCopy("gastown", tc.cfg, l)
			if tc.want == nil {
				if l.PinCopy != nil || logs.Len() != 0 {
					t.Fatalf("the off case changed the Lander (%+v, log %q); want nothing", l.PinCopy, logs.String())
				}
				return
			}
			if l.PinCopy == nil || !slices.Equal(l.PinCopy.TrustPaths, tc.want) {
				t.Fatalf("the listed rig's Lander has PinCopy %+v, want trust paths %v", l.PinCopy, tc.want)
			}
			if want := "landing_worker: gastown: pin copy on (2 trust paths)"; !strings.Contains(logs.String(), want) {
				t.Errorf("log = %q, want it to contain %q", logs.String(), want)
			}
		})
	}
}

// TestPinCopyBuilt drives newRigLandingWorker, so deleting the wirePinCopy call turns it red (dv-2t4cs).
func TestPinCopyBuilt(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote.key"))
	d := newForgejoPromoteDaemon(t, townRoot, "")
	d.patrolConfig.Patrols.LandingWorker.PinCopy = &config.PinCopyConfig{Rigs: []string{"gastown"}, TrustPaths: []string{"Makefile"}}
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	l := w.Lander.(*land.Lander)
	if l.PinCopy == nil || !slices.Equal(l.PinCopy.TrustPaths, []string{"Makefile"}) {
		t.Fatalf("the listed rig's built Lander has PinCopy %+v; want the trust paths", l.PinCopy)
	}
}
