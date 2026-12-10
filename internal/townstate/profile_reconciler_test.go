package townstate

import (
	"reflect"
	"slices"
	"testing"
)

// TestRehearsalProfileObservesTheReconciler: the profile makes the reconciler
// observe only, because the daemon reads shadow, not enabled, to decide whether
// a pass acts. Both document shapes set shadow true on a live block, create an
// observing block when known names the reconciler and the file has none, and
// leave an already-profiled block alone.
func TestRehearsalProfileObservesTheReconciler(t *testing.T) {
	t.Parallel()
	shapes := []struct {
		name     string
		profile  func([]byte, []string) ([]byte, []string, error)
		document func(patrols string) string
		patrols  func(*testing.T, []byte) map[string]any
	}{
		{
			name:     "settings",
			profile:  RehearsalProfile,
			document: func(patrols string) string { return `{"daemon": {"patrols": ` + patrols + `}}` },
			patrols: func(t *testing.T, out []byte) map[string]any {
				return object(t, object(t, decodeRehearsalSettings(t, out)["daemon"], "daemon")["patrols"], "daemon.patrols")
			},
		},
		{
			name:     "daemon document",
			profile:  RehearsalDaemonProfile,
			document: func(patrols string) string { return `{"patrols": ` + patrols + `}` },
			patrols: func(t *testing.T, out []byte) map[string]any {
				return object(t, decodeRehearsalSettings(t, out)["patrols"], "patrols")
			},
		},
	}
	cases := []struct {
		name        string
		patrols     string
		wantChanges []string
		unchanged   bool
	}{
		{"live block", `{"reconciler": {"enabled": true, "shadow": false}}`, []string{"daemon.patrols.reconciler.enabled", "daemon.patrols.reconciler.shadow"}, false},
		{"no block", `{}`, []string{"daemon.patrols.reconciler.enabled", "daemon.patrols.reconciler.shadow"}, false},
		{"already profiled", `{"reconciler": {"enabled": false, "shadow": true}}`, nil, true},
	}
	for _, shape := range shapes {
		for _, tc := range cases {
			t.Run(shape.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				in := shape.document(tc.patrols)
				out, changes, err := shape.profile([]byte(in), []string{"reconciler"})
				if err != nil {
					t.Fatalf("profile: %v", err)
				}
				if !slices.Equal(changes, tc.wantChanges) {
					t.Errorf("changes = %v, want %v", changes, tc.wantChanges)
				}
				want := map[string]any{"enabled": false, "shadow": true}
				if got := object(t, shape.patrols(t, out)["reconciler"], "reconciler"); !reflect.DeepEqual(got, want) {
					t.Errorf("reconciler = %v, want %v", got, want)
				}
				if tc.unchanged && !reflect.DeepEqual(decodeRehearsalSettings(t, out), decodeRehearsalSettings(t, []byte(in))) {
					t.Errorf("an already-profiled file changed:\n%s", out)
				}
			})
		}
	}
}
