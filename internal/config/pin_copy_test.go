package config

import (
	"slices"
	"testing"
)

// TestPinCopyFor: only a rig listed exactly, with clean trust_paths, is on.
func TestPinCopyFor(t *testing.T) {
	t.Parallel()
	paths := []string{"Makefile", "cmd/gt-host/"}
	cfg := func(rigs, tp []string) *LandingWorkerConfig {
		return &LandingWorkerConfig{PinCopy: &PinCopyConfig{Rigs: rigs, TrustPaths: tp}}
	}
	cases := map[string]struct {
		cfg  *LandingWorkerConfig
		rig  string
		want []string
	}{
		"nil config":           {nil, "devops", nil},
		"nil block":            {&LandingWorkerConfig{}, "devops", nil},
		"empty rigs":           {cfg(nil, paths), "devops", nil},
		"rig not listed":       {cfg([]string{"gastown"}, paths), "devops", nil},
		"empty rig name":       {cfg([]string{""}, paths), "", nil},
		"empty trust paths":    {cfg([]string{"devops"}, nil), "devops", nil},
		"listed":               {cfg([]string{"devops"}, paths), "devops", paths},
		"trust path empty":     {cfg([]string{"devops"}, []string{"Makefile", ""}), "devops", nil},
		"trust path absolute":  {cfg([]string{"devops"}, []string{"/etc/passwd"}), "devops", nil},
		"trust path dotdot":    {cfg([]string{"devops"}, []string{"cmd/../Makefile"}), "devops", nil},
		"trust path backslash": {cfg([]string{"devops"}, []string{`cmd\gt-host`}), "devops", nil},
		"trust path glob":      {cfg([]string{"devops"}, []string{"cmd/*"}), "devops", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			on, got := tc.cfg.PinCopyFor(tc.rig)
			if on != (tc.want != nil) || !slices.Equal(got, tc.want) {
				t.Errorf("PinCopyFor(%q) = (%v, %v), want %v", tc.rig, on, got, tc.want)
			}
		})
	}
}

// TestPinCopyStrictDecode: the block decodes per rig, and its paths are a copy.
func TestPinCopyStrictDecode(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"landing_worker":{"pin_copy":{"rigs":["devops"],"trust_paths":["Makefile","cmd/gt-host/"]}}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("pin_copy = %v", err)
	}
	lw := cfg.Patrols.LandingWorker
	if on, paths := lw.PinCopyFor("devops"); !on || !slices.Equal(paths, []string{"Makefile", "cmd/gt-host/"}) {
		t.Errorf("PinCopyFor(devops) = (%v, %v), want (true, [Makefile cmd/gt-host/])", on, paths)
	}
	if on, _ := lw.PinCopyFor("gastown"); on {
		t.Error("PinCopyFor(gastown) is on, want off")
	}
	_, got := lw.PinCopyFor("devops")
	got[0] = "changed"
	if _, again := lw.PinCopyFor("devops"); !slices.Equal(again, []string{"Makefile", "cmd/gt-host/"}) {
		t.Error("editing the returned paths changed the config")
	}
}
