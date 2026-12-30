package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPatrolsKeepsScheduledSlingsAsRaw: the scheduled_slings patrol is retired
// (hq-snx5p), but the key stays declared as raw JSON so a file that still
// holds the block loads and keeps its bytes on rewrite (gt-6fe9ix).
func TestPatrolsKeepsScheduledSlingsAsRaw(t *testing.T) {
	t.Parallel()
	const block = `{"enabled":true,"entries":[{"name":"deep-review","rig":"gastown","formula":"mol-deep-review","interval":"soon","dispatch":"spec","agent":"claude-opus"}]}`
	body := `{"type":"daemon-patrol-config","version":1,"patrols":{"scheduled_slings":` + block + `}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("daemon.json with a retired scheduled_slings block = %v", err)
	}
	if got := string(cfg.Patrols.ScheduledSlings); got != block {
		t.Errorf("ScheduledSlings = %s, want the block's bytes %s", got, block)
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"scheduled_slings":`+block) {
		t.Errorf("rewrite dropped or changed the scheduled_slings block: %s", out)
	}
}

func TestDaemonPatrolConfigIsTheDaemonsSchema(t *testing.T) {
	t.Parallel()
	data := []byte(`{"type":"daemon-patrol-config","version":1,
		"heartbeat":{"enabled":true,"interval":"3m"},
		"env":{"K":"V"},
		"patrols":{"dolt_server":{"enabled":true,"port":3307},
		           "scheduled_maintenance":{"enabled":true,"mode":"gc","gc_min_bytes":1},
		           "dolt_remotes":{"interval":"15m"}}}`)
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", data, &cfg); err != nil {
		t.Fatalf("daemon.json with daemon-only patrols = %v", err)
	}
	if cfg.Patrols.DoltServer == nil || cfg.Patrols.DoltServer.Port != 3307 || cfg.Env["K"] != "V" {
		t.Fatalf("decoded %+v", cfg.Patrols)
	}
	if cfg.Patrols.Count() != 2 {
		t.Errorf("Count = %d, want 2 (retired dolt_remotes not counted)", cfg.Patrols.Count())
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"dolt_remotes":{"interval":"15m"}`) {
		t.Errorf("rewrite dropped the retired key: %s", out)
	}
}

// The dolt_server knobs are durations written as strings, like their siblings
// in this file. They used to be time.Duration fields, which rejected "5s"
// outright under strict decoding and read a bare number as nanoseconds
// (gt-gqftr).
func TestDoltServerConfig_DurationStrings(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"dolt_server":{"enabled":true,"restart_delay":"7s",` +
		`"max_restart_delay":"3m","restart_window":"20m",` +
		`"healthy_reset_interval":"2m","health_check_interval":"45s"}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("duration strings = %v", err)
	}
	ds := cfg.Patrols.DoltServer
	for _, tt := range []struct {
		key  string
		got  time.Duration
		want time.Duration
	}{
		{"restart_delay", ds.RestartDelay(), 7 * time.Second},
		{"max_restart_delay", ds.MaxRestartDelay(), 3 * time.Minute},
		{"restart_window", ds.RestartWindow(), 20 * time.Minute},
		{"healthy_reset_interval", ds.HealthyResetInterval(), 2 * time.Minute},
		{"health_check_interval", ds.HealthCheckInterval(), 45 * time.Second},
	} {
		if tt.got != tt.want {
			t.Errorf("%s = %v, want %v", tt.key, tt.got, tt.want)
		}
	}

	// A bare number is a type error, not a nanosecond count: 5 as 5ns would
	// read as a restart with no delay at all.
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"dolt_server":{"enabled":true,"restart_delay":5}}}`),
		&DaemonPatrolConfig{})
	if !errors.Is(err, ErrUnparseable) {
		t.Errorf(`restart_delay: 5 = %v, want ErrUnparseable`, err)
	}
}

// auto_restart is read only when the key is present: absent means the manager
// restarts the server, and false leaves a crashed server down for the operator
// (gt-gqftr).
func TestDoltServerConfig_AutoRestartKey(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		key  string
		want bool
	}{
		{"", true},
		{`,"auto_restart":true`, true},
		{`,"auto_restart":false`, false},
	} {
		body := `{"patrols":{"dolt_server":{"enabled":true` + tt.key + `}}}`
		var cfg DaemonPatrolConfig
		if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
			t.Fatalf("%s = %v", body, err)
		}
		if got := cfg.Patrols.DoltServer.AutoRestartEnabled(); got != tt.want {
			t.Errorf("%s: AutoRestartEnabled = %v, want %v", body, got, tt.want)
		}
	}
}

func TestDaemonPatrolConfigDecodesRebuildOM(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	body := `{"patrols":{"rebuild_om":{"enabled":true,"interval":"30m"}}}`
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("patrols.rebuild_om = %v", err)
	}
	if got := cfg.Patrols.RebuildOM; got == nil || !got.Enabled || got.Interval != "30m" {
		t.Fatalf("decoded %+v", got)
	}
	// Absent is nil, which the daemon reads as off.
	var empty DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{}}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Patrols.RebuildOM != nil {
		t.Errorf("an absent rebuild_om decoded as %+v", empty.Patrols.RebuildOM)
	}
}

func TestDaemonPatrolConfigDecodesRebuildHM(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	body := `{"patrols":{"rebuild_hm":{"enabled":true,"interval":"30m"}}}`
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("patrols.rebuild_hm = %v", err)
	}
	if got := cfg.Patrols.RebuildHM; got == nil || !got.Enabled || got.Interval != "30m" {
		t.Fatalf("decoded %+v", got)
	}
	// Absent is nil, which the daemon reads as off.
	var empty DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{}}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Patrols.RebuildHM != nil {
		t.Errorf("an absent rebuild_hm decoded as %+v", empty.Patrols.RebuildHM)
	}
}

// TestPatrolMinIntervalDecodesAndDefaults pins the optional key a patrol that
// coalesces forced runs reads: strict decoding accepts it, an absent or
// unusable value yields the patrol's own fallback, and a nil patrol yields it
// too.
func TestPatrolMinIntervalDecodesAndDefaults(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	body := `{"patrols":{"rebuild_gt":{"enabled":true,"interval":"1h","min_interval":"45m"}}}`
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("patrols.rebuild_gt = %v", err)
	}
	if got := cfg.Patrols.RebuildGT.MinIntervalOrDefault(30 * time.Minute); got != 45*time.Minute {
		t.Errorf("configured min_interval = %v, want 45m", got)
	}

	fallback := 30 * time.Minute
	for _, p := range []*PatrolConfig{
		nil,
		{},
		{MinInterval: "not a duration"},
		{MinInterval: "-5m"},
		{MinInterval: "0s"},
	} {
		if got := p.MinIntervalOrDefault(fallback); got != fallback {
			t.Errorf("%+v: min_interval = %v, want the fallback %v", p, got, fallback)
		}
	}
}

func TestDaemonPatrolConfigRejectsUnknownPatrolKeys(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"patrols":{"handler":{"enabled":false,"bogus":1}}}`,
		`{"patrols":{"custom":{"enabled":true}}}`,
		`{"heartbeet":{"enabled":true}}`,
	} {
		err := DecodeJSONFile("daemon.json", []byte(body), &DaemonPatrolConfig{})
		if !errors.Is(err, ErrUnparseable) {
			t.Errorf("%s = %v, want ErrUnparseable", body, err)
		}
	}
}

// restart_tracker is retired (gt-gqftr): nothing reads it, but a daemon.json
// that still carries the block must keep loading rather than stop the daemon,
// and the block survives a rewrite verbatim.
func TestDaemonPatrolConfigDecodesRetiredRestartTracker(t *testing.T) {
	t.Parallel()
	block := `{"initial_backoff":"30s","crash_loop_count":5}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"restart_tracker":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired restart_tracker = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.RestartTracker); got != block {
		t.Errorf("restart_tracker = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_logtriage is retired (gt-3mtm3j): the daemon-log triage patrol is gone,
// so a daemon.json that still carries the block must keep loading under strict
// decoding, and the block survives a rewrite verbatim.
func TestDaemonPatrolConfigDecodesRetiredJevLogtriage(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":2.5,"usd_per_billion_tokens":1,` +
		`"scrub":true,"scrub_check":true,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_logtriage":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_logtriage = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevLogtriage); got != block {
		t.Errorf("jev_logtriage = %s, want it kept verbatim as %s", got, block)
	}
}

// attention.jev_triage is retired (gt-3ey5j): the triage it switched on was
// replaced by the attention battery, so a daemon.json that still carries the
// block must keep loading, and the block survives a rewrite verbatim.
func TestDaemonPatrolConfigDecodesRetiredAttentionJevTriage(t *testing.T) {
	t.Parallel()
	block := `{"jev_triage":{"enabled":true,"model":"jev-1.13.0","confidence_floor":0.7,"max_spend_usd":5}}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"type":"daemon-patrol-config","version":1,"attention":`+block+`}`), &cfg)
	if err != nil {
		t.Fatalf("retired attention.jev_triage = %v, want it to decode", err)
	}
	if got := string(cfg.Attention); got != block {
		t.Errorf("attention = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_attention is retired (gt-3mc2bg): its daemon patrol and config type are
// gone, so a daemon.json that still carries the block must keep loading under
// strict decoding, and the block survives a rewrite verbatim. The keys inside
// it are ones no struct declares, which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevAttention(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_attention":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_attention = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevAttention); got != block {
		t.Errorf("jev_attention = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_dispatch is retired (gt-rb2vvq): its daemon patrol and config type are
// gone, so a daemon.json that still carries the block must keep loading under
// strict decoding, and the block survives a rewrite verbatim. The keys inside
// it are ones no struct declares, which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevDispatch(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_dispatch":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_dispatch = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevDispatch); got != block {
		t.Errorf("jev_dispatch = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_testsel is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding, and the
// block survives a rewrite verbatim. The keys inside it are ones no struct
// declares, which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevTestsel(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_testsel":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_testsel = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevTestsel); got != block {
		t.Errorf("jev_testsel = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_targets is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding, and the
// block survives a rewrite verbatim. The keys inside it are ones no struct
// declares, which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevTargets(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_targets":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_targets = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevTargets); got != block {
		t.Errorf("jev_targets = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_failcause is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding, and the
// block survives a rewrite verbatim. The keys inside it are ones no struct
// declares, which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevFailcause(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_failcause":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_failcause = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevFailcause); got != block {
		t.Errorf("jev_failcause = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_omclass is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevOMClass(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_omclass":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_omclass = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevOMClass); got != block {
		t.Errorf("jev_omclass = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_dedupe is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevDedupe(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"jev_dedupe":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired jev_dedupe = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevDedupe); got != block {
		t.Errorf("jev_dedupe = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_thrash is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevThrash(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_thrash":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_thrash = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevThrash); got != block {
		t.Errorf("jev_thrash = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_rework is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevRework(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_rework":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_rework = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevRework); got != block {
		t.Errorf("jev_rework = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_rules is retired: its config type is gone, so a daemon.json that still
// carries the block must keep loading under strict decoding and keep the block
// byte for byte. The keys inside it are ones no struct declares, which is what
// the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevRules(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_rules":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_rules = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevRules); got != block {
		t.Errorf("jev_rules = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_notes is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevNotes(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_notes":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_notes = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevNotes); got != block {
		t.Errorf("jev_notes = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_drift is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevDrift(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_drift":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_drift = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevDrift); got != block {
		t.Errorf("jev_drift = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_landing is retired: its patrol and config type are gone, so a daemon.json
// that still carries the block must keep loading under strict decoding and keep
// the block byte for byte. The keys inside it are ones no struct declares,
// which is what the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevLanding(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_landing":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_landing = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevLanding); got != block {
		t.Errorf("jev_landing = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_stale is retired: its daemon patrol and config type are gone, so a
// daemon.json in a town that still carries the block must keep loading under
// strict decoding, and the block survives a rewrite byte for byte. The keys
// inside it are ones no struct declares, which the typed decode used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevStale(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_stale":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_stale = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevStale); got != block {
		t.Errorf("jev_stale = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_conflict is retired (gt-d7eyfm): its daemon patrol and config type are
// gone, so a daemon.json in a town that still carries the block must keep
// loading under strict decoding, and the block survives a rewrite byte for
// byte. The keys inside it are ones no struct declares, which the typed decode
// used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevConflict(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_conflict":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_conflict = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevConflict); got != block {
		t.Errorf("jev_conflict = %s, want it kept verbatim as %s", got, block)
	}
}

// jev_submission is retired (gt-jh8410): its daemon patrol and config type are
// gone, so a daemon.json in a town that still carries the block must keep
// loading under strict decoding, and the block survives a rewrite byte for
// byte. The keys inside it are ones no struct declares, which the typed decode
// used to refuse.
func TestDaemonPatrolConfigDecodesRetiredJevSubmission(t *testing.T) {
	t.Parallel()
	block := `{"enabled":true,"max_usd_per_day":1,"usd_per_billion_tokens":3,"model":"jev-1.13.0","confidence_floor":0.7}`
	path := DaemonPatrolConfigPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"patrols":{"jev_submission":`+block+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDaemonPatrolConfig(path)
	if err != nil {
		t.Fatalf("retired jev_submission = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.JevSubmission); got != block {
		t.Errorf("jev_submission = %s, want it kept verbatim as %s", got, block)
	}
}

// A dolt_server duration that is malformed or not positive reads as the
// default, like the worktree_cleanup durations: a zero restart_delay would
// restart with no backoff at all, and an unset knob must not differ from a bad
// one per caller (gt-gqftr).
func TestDoltServerConfig_BadDurationReadsAsDefault(t *testing.T) {
	t.Parallel()
	knobs := []struct {
		key  string
		read func(*DoltServerConfig) time.Duration
		def  time.Duration
	}{
		{"restart_delay", (*DoltServerConfig).RestartDelay, DefaultDoltRestartDelay},
		{"max_restart_delay", (*DoltServerConfig).MaxRestartDelay, DefaultDoltMaxRestartDelay},
		{"restart_window", (*DoltServerConfig).RestartWindow, DefaultDoltRestartWindow},
		{"healthy_reset_interval", (*DoltServerConfig).HealthyResetInterval, DefaultDoltHealthyResetInterval},
		{"health_check_interval", (*DoltServerConfig).HealthCheckInterval, DefaultDoltHealthCheckInterval},
	}
	for _, k := range knobs {
		for _, value := range []string{`""`, `"soon"`, `"5"`, `"0s"`, `"-3s"`} {
			body := `{"patrols":{"dolt_server":{"enabled":true,"` + k.key + `":` + value + `}}}`
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
				t.Fatalf("%s = %v", body, err)
			}
			if got := k.read(cfg.Patrols.DoltServer); got != k.def {
				t.Errorf("%s = %v, want the default %v", body, got, k.def)
			}
		}
		// Absent block: the accessors answer on a nil receiver too.
		if got := k.read(nil); got != k.def {
			t.Errorf("nil dolt_server %s = %v, want the default %v", k.key, got, k.def)
		}
	}
}

// The witness, deacon and patrol_watchdog keys are retired (gt-4k3fj.6.1):
// the live mayor/daemon.json still carries them, so they must decode under
// strict decoding, whatever they hold, and survive a rewrite verbatim.
func TestDaemonPatrolConfigDecodesRetiredRoleKeys(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"witness":{"enabled":true,"agent":"witness","disabled_rigs":["gastown"]},` +
		`"deacon":{"enabled":false,"agent":"deacon"},"patrol_watchdog":{"enabled":true,"cadence":"10m","nudge":false}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cfg.Patrols.Count() != 0 {
		t.Errorf("Count() = %d, want 0: retired keys are not patrols", cfg.Patrols.Count())
	}
	if cfg.Patrols.RolePatrol("witness") != nil || cfg.Patrols.RolePatrol("deacon") != nil {
		t.Error("RolePatrol returned an entry for a retired role")
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"disabled_rigs":["gastown"]`, `"deacon":{"enabled":false,"agent":"deacon"}`, `"cadence":"10m"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("rewrite dropped %s: %s", want, out)
		}
	}
}

// patrols.mayor and patrols.mayor_dispatch are retired with the mayor role
// (gt-rwp7z.3): a daemon.json (or the "daemon" section of settings/config.json)
// that still carries them is tolerated — it decodes without error, the keys
// have no effect, and a rewrite keeps them verbatim.
func TestDaemonPatrolConfigDecodesRetiredMayorKeys(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"mayor":{"enabled":false},` +
		`"mayor_dispatch":{"enabled":false,"interval":"5m"},` +
		`"spec_dispatch":{"enabled":true}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cfg.Patrols.Count() != 1 || cfg.Patrols.SpecDispatch == nil {
		t.Errorf("retired keys read as patrols: Count() = %d", cfg.Patrols.Count())
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"mayor":{"enabled":false}`, `"mayor_dispatch":{"enabled":false,"interval":"5m"}`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("rewrite dropped %s: %s", want, out)
		}
	}
}

// patrols.steward and patrols.steward_plan are retired with the steward job
// runner (gt-4rizh): the live town's settings/config.json still carries a
// daemon.patrols.steward block, so it must decode without an error and without
// a warning, have no effect, and survive a rewrite verbatim.
func TestDaemonPatrolConfigDecodesRetiredStewardKeys(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"steward":{"enabled":false,"interval":"60s","mode":"shadow"},` +
		`"steward_plan":{"enabled":false,"max_jobs":1},` +
		`"spec_dispatch":{"enabled":true}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if cfg.Patrols.Count() != 1 || cfg.Patrols.SpecDispatch == nil {
		t.Errorf("retired keys read as patrols: Count() = %d", cfg.Patrols.Count())
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"steward":{"enabled":false,"interval":"60s","mode":"shadow"}`, `"steward_plan":{"enabled":false,"max_jobs":1}`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("rewrite dropped %s: %s", want, out)
		}
	}

	// The two-file layout puts the same document in settings/config.json's
	// "daemon" section, so the block has to load through TownSettings too.
	var ts TownSettings
	settings := `{"type":"town-settings","version":1,` +
		`"daemon":{"patrols":{"steward":{"enabled":false},"steward_plan":{"enabled":false}}}}`
	if err := DecodeJSONFile("settings/config.json", []byte(settings), &ts); err != nil {
		t.Fatalf("decode settings/config.json with a daemon.patrols.steward block: %v", err)
	}
	if ts.Daemon == nil {
		t.Fatal("the daemon section did not load")
	}
}

// hookless_agent and max_hookless are retired with the hookless seat class
// (gt-4k3fj.8.7): a spec_dispatch block that still carries them decodes and
// keeps them on a rewrite.
func TestDaemonPatrolConfigDecodesRetiredHooklessKeys(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"spec_dispatch":{"enabled":true,"hookless_agent":"local-coder","max_hookless":2}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), `"hookless_agent":"local-coder","max_hookless":2`) {
		t.Errorf("rewrite dropped the retired keys: %s", out)
	}
}

// events_prune (gt-ori5j) decodes strictly with its own fields, and a
// daemon.json without it still decodes (the daemon then runs it on defaults).
func TestDaemonPatrolConfigDecodesEventsPrune(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"events_prune":{"enabled":true,"interval":"1h","max_age":"168h","max_bytes":16777216}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := EventsPruneConfig{Enabled: true, IntervalStr: "1h", MaxAgeStr: "168h", MaxBytes: 16777216}
	if cfg.Patrols.EventsPrune == nil || *cfg.Patrols.EventsPrune != want {
		t.Errorf("events_prune = %+v, want %+v", cfg.Patrols.EventsPrune, want)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without events_prune: %v", err)
	}
	if absent.Patrols.EventsPrune != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.EventsPrune)
	}
}

// resource_sampler (gt-qqwey) decodes with the patrol schema's fields, and a
// daemon.json without it still decodes (the daemon then runs it on defaults).
func TestDaemonPatrolConfigDecodesResourceSampler(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"resource_sampler":{"enabled":true,"interval":"10s"}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := cfg.Patrols.ResourceSampler; got == nil || !got.Enabled || got.Interval != "10s" {
		t.Errorf("resource_sampler = %+v, want enabled with interval 10s", got)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without resource_sampler: %v", err)
	}
	if absent.Patrols.ResourceSampler != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.ResourceSampler)
	}
}

// image_pins (gt-01lcq2) decodes with the patrol schema's fields, and a
// daemon.json without it still decodes (the daemon then runs no tick).
func TestDaemonPatrolConfigDecodesImagePins(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"image_pins":{"enabled":true,"interval":"30m"}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := cfg.Patrols.ImagePins; got == nil || !got.Enabled || got.Interval != "30m" {
		t.Errorf("image_pins = %+v, want enabled with interval 30m", got)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without image_pins: %v", err)
	}
	if absent.Patrols.ImagePins != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.ImagePins)
	}
}

// overseer_report (gt-a6fg7) decodes strictly with its own fields, and a
// config without it leaves the patrol unset, which the daemon reads as off.
func TestDaemonPatrolConfigDecodesOverseerReport(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"overseer_report":{"enabled":true,"interval":"15m"}}}`), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := OverseerReportConfig{Enabled: true, IntervalStr: "15m"}
	if cfg.Patrols.OverseerReport == nil || *cfg.Patrols.OverseerReport != want {
		t.Errorf("overseer_report = %+v, want %+v", cfg.Patrols.OverseerReport, want)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without overseer_report: %v", err)
	}
	if absent.Patrols.OverseerReport != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.OverseerReport)
	}

	var typo DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"overseer_report":{"enabled":true,"intervall":"15m"}}}`), &typo); err == nil {
		t.Error("an unknown overseer_report field decoded without error")
	}
}

// bird_reports (gt-cbsat) decodes strictly with its own fields, defaults its
// hour, age and reporters, and refuses a value the patrol cannot act on: a
// mistyped setting must not read as "no alarm".
func TestBirdReportsConfigDefaultsAndRefusals(t *testing.T) {
	t.Parallel()

	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"bird_reports":{"enabled":true,"start_hour":7,"max_age":"30h","reporters":["dunlin","overseer"]}}}`), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	br := cfg.Patrols.BirdReports
	if br == nil || !br.Enabled {
		t.Fatalf("bird_reports = %+v, want enabled", br)
	}
	if got := br.StartHourValue(); got != 7 {
		t.Errorf("start_hour = %d, want 7", got)
	}
	if age, err := br.MaxAgeValue(); err != nil || age != 30*time.Hour {
		t.Errorf("max_age = %v, %v; want 30h", age, err)
	}
	if got := br.ReportersValue(); !slices.Equal(got, []string{"dunlin", "overseer"}) {
		t.Errorf("reporters = %v, want the configured pair", got)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without bird_reports: %v", err)
	}
	if absent.Patrols.BirdReports != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.BirdReports)
	}

	// The accessors answer for a block that is not there, so the patrol reads
	// the same defaults whether a town wrote the key or not.
	var none *BirdReportsConfig
	if got := none.StartHourValue(); got != BirdReportsDefaultStartHour {
		t.Errorf("unset start_hour = %d, want the %d default", got, BirdReportsDefaultStartHour)
	}
	if age, err := none.MaxAgeValue(); err != nil || age != 26*time.Hour {
		t.Errorf("unset max_age = %v, %v; want 26h", age, err)
	}
	if got := none.ReportersValue(); !slices.Equal(got, DefaultBirdReporters()) || len(got) != 10 {
		t.Errorf("unset reporters = %v, want the ten defaults", got)
	}

	// 0 is midnight, a real hour, so it must not read as "unset".
	var midnight DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"bird_reports":{"start_hour":0}}}`), &midnight); err != nil {
		t.Fatalf("decode start_hour 0: %v", err)
	}
	if got := midnight.Patrols.BirdReports.StartHourValue(); got != 0 {
		t.Errorf("start_hour 0 read as %d, want 0", got)
	}

	bad := map[string]string{
		"not an object":         `{"bird_reports": "on"}`,
		"unknown key":           `{"bird_reports": {"enable": true}}`,
		"hour past 23":          `{"bird_reports": {"start_hour": 24}}`,
		"negative hour":         `{"bird_reports": {"start_hour": -1}}`,
		"unparseable age":       `{"bird_reports": {"max_age": "soon"}}`,
		"zero age":              `{"bird_reports": {"max_age": "0s"}}`,
		"negative age":          `{"bird_reports": {"max_age": "-1h"}}`,
		"empty reporter":        `{"bird_reports": {"reporters": [""]}}`,
		"dot-dot reporter":      `{"bird_reports": {"reporters": [".."]}}`,
		"separator in reporter": `{"bird_reports": {"reporters": ["a/b"]}}`,
		"backslash in reporter": `{"bird_reports": {"reporters": ["a\\b"]}}`,
		"NUL in reporter":       `{"bird_reports": {"reporters": ["dunlin\u0000"]}}`,
		"reporter listed twice": `{"bird_reports": {"reporters": ["dunlin", "dunlin"]}}`,
		"reporters not a list":  `{"bird_reports": {"reporters": "dunlin"}}`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Fatalf("%s decoded without an error: %+v", name, p.BirdReports)
			}
		})
	}
}

// findings_filer (gt-rws9m) decodes strictly with its own fields, defaults its
// interval and per-pass cap, and refuses a value the patrol cannot act on: a
// typo must not read as a patrol that runs on something else.
func TestFindingsFilerConfigDefaultsAndRefusals(t *testing.T) {
	t.Parallel()

	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"findings_filer":{"enabled":true,"interval":"30m","max_per_run":2}}}`), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	ff := cfg.Patrols.FindingsFiler
	if ff == nil || !ff.Enabled {
		t.Fatalf("findings_filer = %+v, want enabled", ff)
	}
	if got, err := ff.IntervalValue(); err != nil || got != 30*time.Minute {
		t.Errorf("interval = %v, %v; want 30m", got, err)
	}
	if got := ff.MaxPerRunValue(); got != 2 {
		t.Errorf("max_per_run = %d, want 2", got)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"handler":{"enabled":true}}}`), &absent); err != nil {
		t.Fatalf("decode without findings_filer: %v", err)
	}
	if absent.Patrols.FindingsFiler != nil {
		t.Errorf("absent key decoded as %+v", absent.Patrols.FindingsFiler)
	}

	// The accessors answer for a block that is not there, so the patrol reads
	// the same defaults whether a town wrote the key or not.
	var none *FindingsFilerConfig
	if got, err := none.IntervalValue(); err != nil || got != FindingsFilerDefaultInterval {
		t.Errorf("unset interval = %v, %v; want %v", got, err, FindingsFilerDefaultInterval)
	}
	if got := none.MaxPerRunValue(); got != FindingsFilerDefaultMaxPerRun {
		t.Errorf("unset max_per_run = %d, want %d", got, FindingsFilerDefaultMaxPerRun)
	}

	bad := map[string]string{
		"not an object":           `{"findings_filer": "on"}`,
		"unknown key":             `{"findings_filer": {"enable": true}}`,
		"unparseable interval":    `{"findings_filer": {"interval": "soon"}}`,
		"zero interval":           `{"findings_filer": {"interval": "0s"}}`,
		"negative interval":       `{"findings_filer": {"interval": "-5m"}}`,
		"zero max_per_run":        `{"findings_filer": {"max_per_run": 0}}`,
		"negative max_per_run":    `{"findings_filer": {"max_per_run": -1}}`,
		"max_per_run not a count": `{"findings_filer": {"max_per_run": "five"}}`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Fatalf("%s decoded without an error: %+v", name, p.FindingsFiler)
			}
		})
	}
}

// TestForgejoTokenDir pins the landing worker's token-directory resolution
// (gt-fn9e6.3): the configured directory wins, and an unconfigured worker
// falls back to the host default. Tokens are never config values, so the only
// thing daemon.json may name is this directory.
func TestForgejoTokenDir(t *testing.T) {
	t.Parallel()

	t.Run("configured directory wins", func(t *testing.T) {
		t.Parallel()
		cfg := &LandingWorkerConfig{Forgejo: &ForgejoWorkerConfig{TokenDir: "/srv/gt/tokens"}}
		got, err := cfg.ForgejoTokenDir()
		if err != nil {
			t.Fatalf("ForgejoTokenDir: %v", err)
		}
		if got != "/srv/gt/tokens" {
			t.Errorf("ForgejoTokenDir() = %q, want the configured directory", got)
		}
	})

	t.Run("unconfigured worker falls back to the host default", func(t *testing.T) {
		t.Parallel()
		want, err := DefaultForgejoTokenDir()
		if err != nil {
			t.Fatalf("DefaultForgejoTokenDir: %v", err)
		}
		for name, cfg := range map[string]*LandingWorkerConfig{
			"nil patrol config":   nil,
			"no forgejo block":    {},
			"empty forgejo block": {Forgejo: &ForgejoWorkerConfig{}},
		} {
			got, err := cfg.ForgejoTokenDir()
			if err != nil {
				t.Errorf("%s: ForgejoTokenDir: %v", name, err)
				continue
			}
			if got != want {
				t.Errorf("%s: ForgejoTokenDir() = %q, want the default %q", name, got, want)
			}
		}
		if want == "" {
			t.Error("DefaultForgejoTokenDir() is empty")
		}
	})
}

// TestForgejoTokenDirDefault drives the default's environment through the
// injectable core: XDG_CONFIG_HOME/gt when set, else ~/.config/gt. Reading
// the real environment here would need t.Setenv, which the unit tier bans.
func TestForgejoTokenDirDefault(t *testing.T) {
	t.Parallel()

	const home = "/home/user"
	homeDir := func() (string, error) { return home, nil }

	got, err := forgejoTokenDir(func(string) string { return "/xdg" }, homeDir)
	if err != nil {
		t.Fatalf("forgejoTokenDir(xdg): %v", err)
	}
	if got != "/xdg/gt" {
		t.Errorf("with XDG_CONFIG_HOME = %q, want /xdg/gt", got)
	}

	got, err = forgejoTokenDir(func(string) string { return "" }, homeDir)
	if err != nil {
		t.Fatalf("forgejoTokenDir(home): %v", err)
	}
	if want := filepath.Join(home, ".config", "gt"); got != want {
		t.Errorf("without XDG_CONFIG_HOME = %q, want %q", got, want)
	}

	boom := errors.New("no home")
	if _, err := forgejoTokenDir(func(string) string { return "" },
		func() (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Errorf("forgejoTokenDir(home error) = %v, want the home error", err)
	}
}

// review_pool is the landing worker's review switch (gt-i6giwl). The daemon
// document is decoded strictly, so the key must be declared for config set and
// validation to accept it, and a key under it that the struct does not name is
// refused.
func TestReviewPoolConfigStrictDecode(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"landing_worker":{"review_pool":{` +
		`"rigs":["gastown","longeye"],"max_concurrent":2,"reuse_expiry":"30m"}}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("review_pool = %v", err)
	}
	lw := cfg.Patrols.LandingWorker
	if lw == nil || lw.ReviewPool == nil {
		t.Fatalf("review_pool decoded as %+v", lw)
	}
	got := lw.ReviewPool
	if !slices.Equal(got.Rigs, []string{"gastown", "longeye"}) ||
		got.MaxConcurrent != 2 || got.ReuseExpiryStr != "30m" {
		t.Errorf("decoded %+v", got)
	}

	// An empty block decodes to a non-nil struct with zero values. The block
	// was written, so it is not nil; its zero values are the off reading.
	var empty DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"landing_worker":{"review_pool":{}}}}`), &empty); err != nil {
		t.Fatalf("empty review_pool = %v", err)
	}
	if rp := empty.Patrols.LandingWorker.ReviewPool; rp == nil || len(rp.Rigs) != 0 ||
		rp.MaxConcurrent != 0 || rp.ReuseExpiryStr != "" {
		t.Errorf("empty review_pool decoded as %+v, want a non-nil zero struct", rp)
	}

	for _, body := range []string{
		`{"patrols":{"landing_worker":{"review_pool":{"rigs":["gastown"],"bogus":1}}}}`,
		`{"patrols":{"landing_worker":{"review_pool":{"max_concurrency":2}}}}`,
	} {
		err := DecodeJSONFile("daemon.json", []byte(body), &DaemonPatrolConfig{})
		if !errors.Is(err, ErrUnparseable) {
			t.Errorf("%s = %v, want ErrUnparseable", body, err)
		}
	}
}

// A landing_worker block without review_pool leaves the field nil: nil is the
// pool off, and the rest of the block decodes as before.
func TestReviewPoolConfigAbsentIsNil(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	body := `{"patrols":{"landing_worker":{"enabled":true,"interval":"60s"}}}`
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("landing_worker without review_pool = %v", err)
	}
	lw := cfg.Patrols.LandingWorker
	if lw == nil || !lw.Enabled || lw.IntervalStr != "60s" {
		t.Fatalf("landing_worker decoded as %+v", lw)
	}
	if lw.ReviewPool != nil {
		t.Errorf("an absent review_pool decoded as %+v, want nil", lw.ReviewPool)
	}
}

// TestReviewPoolConfigOnOff pins who gets the review pool: a nil config, a nil
// review_pool and a rig not listed are off with no error; a listed rig is on.
func TestReviewPoolConfigOnOff(t *testing.T) {
	t.Parallel()
	pool := &ReviewPoolConfig{Rigs: []string{"gastown"}}
	cases := map[string]struct {
		cfg  *LandingWorkerConfig
		rig  string
		want bool
	}{
		"nil config":      {nil, "gastown", false},
		"nil review_pool": {&LandingWorkerConfig{}, "gastown", false},
		"rig not listed":  {&LandingWorkerConfig{ReviewPool: pool}, "longeye", false},
		"rig listed":      {&LandingWorkerConfig{ReviewPool: pool}, "gastown", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			on, max, err := tc.cfg.ReviewPoolFor(tc.rig)
			if err != nil {
				t.Fatalf("ReviewPoolFor(%q): %v", tc.rig, err)
			}
			if on != tc.want {
				t.Fatalf("ReviewPoolFor(%q) on = %v, want %v", tc.rig, on, tc.want)
			}
			if !on && max != 0 {
				t.Errorf("off returned max %d, want zero", max)
			}
		})
	}
}

// TestReviewPoolConfigMax pins max_concurrent: 0 is the default 3, 1 to 8 are
// kept, and anything else is an error with the pool off. The refusal holds
// even for a rig not listed, so a bad value is never silent.
func TestReviewPoolConfigMax(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		max    int
		listed bool
		want   int
		err    bool
	}{
		"0 gives the default":   {max: 0, listed: true, want: 3},
		"1 is kept":             {max: 1, listed: true, want: 1},
		"8 is kept":             {max: 8, listed: true, want: 8},
		"-1 is refused":         {max: -1, listed: true, err: true},
		"9 is refused":          {max: 9, listed: true, err: true},
		"9 is refused unlisted": {max: 9, listed: false, err: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const rig = "gastown"
			rigs := []string{"longeye"}
			if tc.listed {
				rigs = []string{rig}
			}
			cfg := &LandingWorkerConfig{ReviewPool: &ReviewPoolConfig{Rigs: rigs, MaxConcurrent: tc.max}}
			on, got, err := cfg.ReviewPoolFor(rig)
			if tc.err {
				if err == nil {
					t.Fatalf("max_concurrent %d: no error", tc.max)
				}
				if on {
					t.Errorf("max_concurrent %d: on = true with an error, want off", tc.max)
				}
				return
			}
			if err != nil {
				t.Fatalf("max_concurrent %d: %v", tc.max, err)
			}
			if !on || got != tc.want {
				t.Errorf("max_concurrent %d: on = %v max = %d, want on with max %d", tc.max, on, got, tc.want)
			}
		})
	}
}

// TestReviewPoolConfigExpiryIgnored pins that reuse_expiry is retired: a value
// no duration would parse leaves a listed rig's pool on at its default max,
// because a stored verdict is never refused for its age (gt-jzke8q).
func TestReviewPoolConfigExpiryIgnored(t *testing.T) {
	t.Parallel()
	cfg := &LandingWorkerConfig{ReviewPool: &ReviewPoolConfig{
		Rigs: []string{"gastown"}, ReuseExpiryStr: "soon",
	}}
	on, max, err := cfg.ReviewPoolFor("gastown")
	if err != nil {
		t.Fatalf("reuse_expiry \"soon\": %v", err)
	}
	if !on || max != 3 {
		t.Errorf("reuse_expiry \"soon\": on = %v max = %d, want on with the default max 3", on, max)
	}
}

// hm_sync is retired (gt-wvx115): the patrol is gone and the hm-sync plugin
// runs the sync, but a town's daemon.json still holds the block, disabled. It
// must keep decoding under strict decoding, with its bytes kept, or the daemon
// stops on a file the operator never touched.
func TestRetiredHMSyncPatrolBlockStillLoads(t *testing.T) {
	t.Parallel()
	block := `{"enabled":false,"interval":"30m","command":"hm"}`
	var cfg DaemonPatrolConfig
	err := DecodeJSONFile("daemon.json",
		[]byte(`{"patrols":{"hm_sync":`+block+`}}`), &cfg)
	if err != nil {
		t.Fatalf("retired hm_sync = %v, want it to decode", err)
	}
	if got := string(cfg.Patrols.HMSyncRetired); got != block {
		t.Errorf("hm_sync = %s, want it kept verbatim as %s", got, block)
	}
}

// TestDeepSeekPatrolConfigRefusesWhatThePatrolCannotActOn: the block decodes as
// written, and an interval the patrol cannot schedule or a key_file it cannot
// read is an error when the document is decoded rather than the default later.
func TestDeepSeekPatrolConfigRefusesWhatThePatrolCannotActOn(t *testing.T) {
	t.Parallel()

	var cfg PatrolsConfig
	design := `{"deepseek_balance": {"enabled": true, "interval": "45m", "key_file": "/run/k/deepseek.env"}}`
	if err := json.Unmarshal([]byte(design), &cfg); err != nil {
		t.Fatalf("the design's block does not decode: %v", err)
	}
	db := cfg.DeepSeekBalance
	if db == nil || !db.Enabled || db.Interval != "45m" || db.KeyFile != "/run/k/deepseek.env" {
		t.Fatalf("decoded %+v, want the block as written", db)
	}

	bad := map[string]string{
		"not an object":                `{"deepseek_balance": "on"}`,
		"unknown key":                  `{"deepseek_balance": {"enable": true}}`,
		"not a duration":               `{"deepseek_balance": {"interval": "every so often"}}`,
		"an interval under floor":      `{"deepseek_balance": {"interval": "20s"}}`,
		"a relative key_file":          `{"deepseek_balance": {"key_file": "deepseek.env"}}`,
		"an interval that is a number": `{"deepseek_balance": {"interval": 600}}`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Fatalf("%s decoded without an error: %+v", name, p.DeepSeekBalance)
			}
		})
	}
}

// TestDeepSeekPatrolIntervalAndKeyFile: an absent block reads the 10m default
// and the pod's mount path, a set block reads its own values, and a value the
// patrol cannot act on is refused with its key named.
func TestDeepSeekPatrolIntervalAndKeyFile(t *testing.T) {
	t.Parallel()
	def, err := time.ParseDuration(DeepSeekBalanceDefaultInterval)
	if err != nil {
		t.Fatalf("DeepSeekBalanceDefaultInterval %q does not parse: %v", DeepSeekBalanceDefaultInterval, err)
	}
	for _, tt := range []struct {
		name        string
		block       *DeepSeekBalanceConfig
		wantEvery   time.Duration
		wantKeyFile string
	}{
		{"no block", nil, def, DeepSeekBalanceDefaultKeyFile},
		{"an empty block", &DeepSeekBalanceConfig{}, def, DeepSeekBalanceDefaultKeyFile},
		{"a set block", &DeepSeekBalanceConfig{Interval: "2h", KeyFile: "/run/k/deepseek.env"}, 2 * time.Hour, "/run/k/deepseek.env"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := tt.block.IntervalDuration()
			if err != nil || every != tt.wantEvery {
				t.Errorf("IntervalDuration = %v, %v; want %v and no error", every, err, tt.wantEvery)
			}
			keyFile, err := tt.block.ParseKeyFile()
			if err != nil || keyFile != tt.wantKeyFile {
				t.Errorf("ParseKeyFile = %q, %v; want %q and no error", keyFile, err, tt.wantKeyFile)
			}
		})
	}
	for _, tt := range []struct{ name, interval string }{
		{"unparseable", "every so often"},
		{"zero", "0s"},
		{"under the floor", "20s"},
	} {
		t.Run("refused interval: "+tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := (&DeepSeekBalanceConfig{Interval: tt.interval}).IntervalDuration()
			if err == nil || every != 0 || !strings.Contains(err.Error(), "patrols.deepseek_balance.interval") {
				t.Errorf("IntervalDuration(%q) = %v, %v; want a refusal naming the key", tt.interval, every, err)
			}
		})
	}
	for _, tt := range []struct{ name, keyFile string }{
		{"relative", "deepseek.env"},
		{"dot-relative", "./deepseek.env"},
	} {
		t.Run("refused key_file: "+tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := (&DeepSeekBalanceConfig{KeyFile: tt.keyFile}).ParseKeyFile()
			if err == nil || got != "" || !strings.Contains(err.Error(), "patrols.deepseek_balance.key_file") {
				t.Errorf("ParseKeyFile(%q) = %q, %v; want a refusal naming the key", tt.keyFile, got, err)
			}
		})
	}
}

// TestPeopleEaterConfig: absent and empty blocks read the defaults and a set
// block reads its own values, refusing bad values with their key named.
func TestPeopleEaterConfig(t *testing.T) {
	t.Parallel()
	def := 10 * time.Minute
	for _, tt := range []struct {
		name            string
		block           *PeopleEaterConfig
		wantEvery       time.Duration
		wantIntervalErr string
		wantToken       string
		wantTokenErr    string
	}{
		{"no block", nil, def, "", PeopleEaterDefaultTokenFile, ""},
		{"an empty block", &PeopleEaterConfig{}, def, "", PeopleEaterDefaultTokenFile, ""},
		{"a set block", &PeopleEaterConfig{Interval: "2h", TokenFile: "/run/k/token"}, 2 * time.Hour, "", "/run/k/token", ""},
		{"an interval of 30s", &PeopleEaterConfig{Interval: "30s"}, 0, "patrols.people_eater.interval", PeopleEaterDefaultTokenFile, ""},
		{"a non-numeric interval", &PeopleEaterConfig{Interval: "every so often"}, 0, "patrols.people_eater.interval", PeopleEaterDefaultTokenFile, ""},
		{"a relative token_file", &PeopleEaterConfig{TokenFile: "token"}, def, "", "", "patrols.people_eater.token_file"},
		{"a path with a dot-dot", &PeopleEaterConfig{TokenFile: "/run/k/../k/token"}, def, "", "/run/k/token", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := tt.block.IntervalDuration()
			if tt.wantIntervalErr != "" {
				if err == nil || every != 0 || !strings.Contains(err.Error(), tt.wantIntervalErr) {
					t.Errorf("IntervalDuration = %v, %v; want a refusal naming %s", every, err, tt.wantIntervalErr)
				}
			} else if err != nil || every != tt.wantEvery {
				t.Errorf("IntervalDuration = %v, %v; want %v and no error", every, err, tt.wantEvery)
			}
			token, err := tt.block.ParseTokenFile()
			if tt.wantTokenErr != "" {
				if err == nil || token != "" || !strings.Contains(err.Error(), tt.wantTokenErr) {
					t.Errorf("ParseTokenFile = %q, %v; want a refusal naming %s", token, err, tt.wantTokenErr)
				}
			} else if err != nil || token != tt.wantToken {
				t.Errorf("ParseTokenFile = %q, %v; want %q and no error", token, err, tt.wantToken)
			}
		})
	}
}

// TestPeopleEaterFileIdeas: the file_ideas key decodes to FileIdeas, and a block
// that omits it leaves the filing step off.
func TestPeopleEaterFileIdeas(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		block string
		want  bool
	}{
		{"a block with file_ideas true", `{"enabled":true,"url":"http://x","token_file":"/t","file_ideas":true}`, true},
		{"a block without file_ideas", `{"enabled":true,"url":"http://x"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p PeopleEaterConfig
			if err := json.Unmarshal([]byte(tt.block), &p); err != nil {
				t.Fatalf("decode = %v", err)
			}
			if p.FileIdeas != tt.want {
				t.Errorf("FileIdeas = %v; want %v", p.FileIdeas, tt.want)
			}
		})
	}
}

// TestPeopleEaterFileProposals: the file_proposals key decodes to FileProposals,
// and a block that omits it leaves the proposals step off.
func TestPeopleEaterFileProposals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		block string
		want  bool
	}{
		{"a block with file_proposals true", `{"enabled":true,"url":"http://x","token_file":"/t","file_proposals":true}`, true},
		{"a block without file_proposals", `{"enabled":true,"url":"http://x"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p PeopleEaterConfig
			if err := json.Unmarshal([]byte(tt.block), &p); err != nil {
				t.Fatalf("decode = %v", err)
			}
			if p.FileProposals != tt.want {
				t.Errorf("FileProposals = %v; want %v", p.FileProposals, tt.want)
			}
		})
	}
}

// TestPeopleEaterURL: strict decode and ParseURL take the service URL without its trailing slash and refuse a bad one, naming the key without echoing a credential.
func TestPeopleEaterURL(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		block   string
		wantURL string
		wantErr string
	}{
		{"an enabled block with a trailing slash", `{"enabled":true,"url":"http://people-eater.gt.svc:8080/"}`, "http://people-eater.gt.svc:8080", ""},
		{"an enabled block with no url", `{"enabled":true}`, "", "patrols.people_eater.url"},
		{"a url that is not http or https", `{"enabled":true,"url":"ftp://x"}`, "", "patrols.people_eater.url"},
		{"a url with a user name and password", `{"enabled":true,"url":"http://user:pw@h"}`, "", "patrols.people_eater.url"},
		{"a url with a space", `{"enabled":true,"url":"http://h/a b"}`, "", "patrols.people_eater.url"},
		{"a relative token_file", `{"enabled":false,"token_file":"token"}`, "", "patrols.people_eater.token_file"},
		{"an unknown key", `{"enabled":false,"extra":true}`, "", "patrols.people_eater"},
		{"an interval of 30s", `{"enabled":false,"interval":"30s"}`, "", "patrols.people_eater.interval"},
		{"a disabled block with no url", `{"enabled":false}`, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"people_eater":`+tt.block+`}`), &p)
			switch {
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), "pw") {
					t.Fatalf("decode = %v, want a refusal naming %s and no password", err, tt.wantErr)
				}
			case err != nil:
				t.Fatalf("decode = %v", err)
			case tt.wantURL != "":
				if got, err := p.PeopleEater.ParseURL(); err != nil || got != tt.wantURL {
					t.Errorf("ParseURL = %q, %v; want %q and no error", got, err, tt.wantURL)
				}
			}
		})
	}
}

// TestDiskMaintenanceConfigRefusesWhatThePatrolCannotActOn: the design's block
// decodes as written, and a value the patrol cannot act on is an error when the
// document is decoded rather than a default later. A mistyped mode must not
// read as a dry run or as an apply.
func TestDiskMaintenanceConfigRefusesWhatThePatrolCannotActOn(t *testing.T) {
	t.Parallel()

	var cfg PatrolsConfig
	design := `{"disk_maintenance": {"enabled": true, "interval": "daily", "window": "04:30", "mode": "apply", "targets": {"registry": {"interval": "2h"}}}}`
	if err := json.Unmarshal([]byte(design), &cfg); err != nil {
		t.Fatalf("the design's block does not decode: %v", err)
	}
	dm := cfg.DiskMaintenance
	if dm == nil || !dm.Enabled || dm.Interval != "daily" || dm.Window != "04:30" || dm.Mode != "apply" {
		t.Fatalf("decoded %+v, want the block as written", dm)
	}
	if got := dm.Targets[DiskMaintenanceTargetRegistry].Interval; got != "2h" {
		t.Errorf("registry interval decoded as %q, want 2h", got)
	}

	bad := map[string]string{
		"not an object":      `{"disk_maintenance": "on"}`,
		"unknown mode":       `{"disk_maintenance": {"mode": "applyy"}}`,
		"unknown interval":   `{"disk_maintenance": {"interval": "hourly"}}`,
		"malformed window":   `{"disk_maintenance": {"window": "4:30pm"}}`,
		"unknown key":        `{"disk_maintenance": {"enable": true}}`,
		"unknown target":     `{"disk_maintenance": {"targets": {"go-build": {"interval": "2h"}}}}`,
		"malformed cadence":  `{"disk_maintenance": {"targets": {"registry": {"interval": "soon"}}}}`,
		"sub-minute cadence": `{"disk_maintenance": {"targets": {"registry": {"interval": "30s"}}}}`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Fatalf("%s decoded without an error: %+v", name, p.DiskMaintenance)
			}
		})
	}
}

// TestTierSweepRunnerImageRegistrySetting: image_registry is optional, and an
// empty value or a bare host:port decodes. A scheme, a path, whitespace, a
// missing port and a port out of range are each refused, naming the key, so a
// URL typed where a host:port belongs never reaches the daemon (gt-gg9hv.26).
func TestTierSweepRunnerImageRegistrySetting(t *testing.T) {
	t.Parallel()

	const head = `{"backend":"docker","image":"installed","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"`
	good := map[string]struct{ block, want string }{
		"no registry":    {head + `}`, ""},
		"empty registry": {head + `,"image_registry":""}`, ""},
		"host and port":  {head + `,"image_registry":"localhost:5001"}`, "localhost:5001"},
	}
	for name, tt := range good {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(`{"tier_sweep": {"runner": `+tt.block+`}}`), &p); err != nil {
				t.Fatalf("a runner block with %s does not decode: %v", name, err)
			}
			if got := p.TierSweep.Runner.ImageRegistry; got != tt.want {
				t.Errorf("image_registry = %q, want %q", got, tt.want)
			}
		})
	}

	bad := map[string]string{
		"scheme":            head + `,"image_registry":"http://localhost:5001"}`,
		"path":              head + `,"image_registry":"localhost:5001/v2"}`,
		"whitespace":        head + `,"image_registry":"localhost :5001"}`,
		"no port":           head + `,"image_registry":"localhost"}`,
		"no host":           head + `,"image_registry":":5001"}`,
		"unparseable host":  head + `,"image_registry":"local%zz:5001"}`,
		"port out of range": head + `,"image_registry":"localhost:99999"}`,
	}
	for name, block := range bad {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"tier_sweep": {"runner": `+block+`}}`), &p)
			if err == nil {
				t.Fatalf("decoded image_registry with a %s: %+v", name, p.TierSweep.Runner)
			}
			if !strings.Contains(err.Error(), "runner.image_registry") {
				t.Errorf("error = %v, want it to name runner.image_registry", err)
			}
		})
	}
}

// TestImageRegistryBase: the base URL of a bare image_registry setting is the
// setting under http://. Every consumer builds its URL here, so none of them
// can read the setting as a different registry (gt-vv9ir0).
func TestImageRegistryBase(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ setting, want string }{
		"localhost":     {"localhost:5001", "http://localhost:5001"},
		"address":       {"10.0.0.5:5000", "http://10.0.0.5:5000"},
		"ipv6 loopback": {"[::1]:5001", "http://[::1]:5001"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := ImageRegistryBase(tt.setting); got != tt.want {
				t.Errorf("ImageRegistryBase(%q) = %q, want %q", tt.setting, got, tt.want)
			}
		})
	}
}

// image_rigs names the rigs whose green sweep publishes an image ref. It
// defaults to none, so a town that never sets it pushes nothing; a named rig
// is returned; and a name the town does not register is refused with the name,
// because the push builds the rig's repository path from it (gt-gg9hv.61).
func TestTierSweepImageRigs(t *testing.T) {
	t.Parallel()
	known := []string{"gastown", "otherrig"}

	t.Run("defaults to none", func(t *testing.T) {
		t.Parallel()
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(`{"tier_sweep": {"enabled": true}}`), &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		got, err := p.TierSweep.TierSweepImageRigs(known)
		if err != nil || len(got) != 0 {
			t.Fatalf("TierSweepImageRigs = %v, %v; want none", got, err)
		}
	})

	t.Run("a named rig enables it", func(t *testing.T) {
		t.Parallel()
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(`{"tier_sweep": {"enabled": true, "image_rigs": ["otherrig"]}}`), &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		got, err := p.TierSweep.TierSweepImageRigs(known)
		if err != nil {
			t.Fatalf("TierSweepImageRigs: %v", err)
		}
		if len(got) != 1 || got[0] != "otherrig" {
			t.Fatalf("TierSweepImageRigs = %v, want [otherrig]", got)
		}
	})

	t.Run("an unknown rig is refused by name", func(t *testing.T) {
		t.Parallel()
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(`{"tier_sweep": {"enabled": true, "image_rigs": ["gastwon"]}}`), &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		_, err := p.TierSweep.TierSweepImageRigs(known)
		if err == nil || !strings.Contains(err.Error(), "gastwon") || !strings.Contains(err.Error(), "image_rigs") {
			t.Fatalf("TierSweepImageRigs = %v, want a refusal naming gastwon and image_rigs", err)
		}
	})
}

// reuse_finished_result: true adopts any finished result (gt-6prkmp). Absent,
// it decodes false; a non-bool is refused naming the key; false encodes no key.
func TestTierSweepConfigReuseFinishedResult(t *testing.T) {
	t.Parallel()
	good := map[string]struct {
		block string
		want  bool
	}{
		"true":   {`{"reuse_finished_result": true}`, true},
		"absent": {`{}`, false},
	}
	for name, tt := range good {
		t.Run("decodes "+name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(`{"tier_sweep": `+tt.block+`}`), &p); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := p.TierSweep.ReuseFinishedResult; got != tt.want {
				t.Errorf("ReuseFinishedResult = %v, want %v", got, tt.want)
			}
		})
	}
	t.Run("refuses a string naming the key", func(t *testing.T) {
		t.Parallel()
		var p PatrolsConfig
		err := json.Unmarshal([]byte(`{"tier_sweep": {"reuse_finished_result": "yes"}}`), &p)
		if err == nil || !strings.Contains(err.Error(), "reuse_finished_result") {
			t.Fatalf("decode of \"yes\" = %v, want a refusal naming reuse_finished_result", err)
		}
	})
	t.Run("encode of false omits the key", func(t *testing.T) {
		t.Parallel()
		out, err := json.Marshal(&TierSweepConfig{})
		if err != nil || strings.Contains(string(out), "reuse_finished_result") {
			t.Fatalf("encode of false: err %v; want no reuse_finished_result key", err)
		}
	})
}

// A runner block moves the integration and race tiers off the host, so the
// engine and limit fields are required and a key or value no run can use is
// refused at decode, naming the key: a block the daemon half-understands would
// start a container the operator never described (gt-z4ppb).
func TestTierSweepRunnerConfigStrict(t *testing.T) {
	t.Parallel()

	const block = `{"backend": "docker", "image": "gt-polecat:main", "cpus": 8, "memory": 24, "jobs": 4, "output_root": "/tmp/gt-sweep", "context": "colima-gt-sbx", "dind": true}`
	var p PatrolsConfig
	if err := json.Unmarshal([]byte(`{"tier_sweep": {"enabled": true, "runner": `+block+`}}`), &p); err != nil {
		t.Fatalf("a runner block does not decode: %v", err)
	}
	r := p.TierSweep.Runner
	if r == nil {
		t.Fatal("the runner block decoded as nil")
	}
	if r.Backend != TierSweepRunnerDocker || r.Image != "gt-polecat:main" || r.CPUs != 8 || r.Memory != 24 ||
		r.Jobs != 4 || r.OutputRoot != "/tmp/gt-sweep" || r.Context != "colima-gt-sbx" || !r.Dind {
		t.Fatalf("decoded %+v, want the block as written", r)
	}

	// The block also decodes through the config kernel's strict walk, which is
	// the path a town's settings/config.json takes.
	doc := `{"type":"daemon-patrol-config","version":1,"patrols":{"tier_sweep":{"enabled":true,"runner":` + block + `}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("settings.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("settings.json with a runner block = %v", err)
	}
	if cfg.Patrols.TierSweep.Runner == nil {
		t.Error("the kernel's decode dropped the runner block")
	}

	bad := map[string]struct{ block, wantKey string }{
		"unknown key":      {`{"backend":"docker","image":"i","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c","backends":"docker"}`, "backends"},
		"cpus below range": {`{"backend":"docker","image":"i","cpus":0,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"}`, "runner.cpus"},
		"cpus above range": {`{"backend":"docker","image":"i","cpus":17,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"}`, "runner.cpus"},
		"no backend":       {`{"image":"i","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"}`, "runner.backend"},
		"unknown backend":  {`{"backend":"podman","image":"i","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"}`, "runner.backend"},
		"memory too small": {`{"backend":"docker","image":"i","cpus":8,"memory":1,"jobs":4,"output_root":"/tmp/o","context":"c"}`, "runner.memory"},
		"jobs too small":   {`{"backend":"docker","image":"i","cpus":8,"memory":24,"jobs":0,"output_root":"/tmp/o","context":"c"}`, "runner.jobs"},
		"relative output":  {`{"backend":"docker","image":"i","cpus":8,"memory":24,"jobs":4,"output_root":"out","context":"c"}`, "runner.output_root"},
		"no context":       {`{"backend":"docker","image":"i","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o"}`, "runner.context"},
	}
	for name, tt := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"tier_sweep": {"runner": `+tt.block+`}}`), &p)
			if err == nil {
				t.Fatalf("decoded a runner block the daemon cannot launch: %+v", p.TierSweep.Runner)
			}
			if !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("error = %v, want it to name %q", err, tt.wantKey)
			}
		})
	}

	// The image is the one optional field: empty and installed both decode, so
	// the daemon follows the installed build (gt-c3sue).
	for name, image := range map[string]string{"empty": "", "installed": TierSweepRunnerInstalledImage} {
		t.Run("image "+name, func(t *testing.T) {
			t.Parallel()
			block := `{"backend":"docker","image":"` + image + `","cpus":8,"memory":24,"jobs":4,"output_root":"/tmp/o","context":"c"}`
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(`{"tier_sweep": {"runner": `+block+`}}`), &p); err != nil {
				t.Fatalf("a runner block whose image is %q does not decode: %v", image, err)
			}
			if r := p.TierSweep.Runner; r == nil || r.Image != image {
				t.Fatalf("decoded %+v, want image %q", r, image)
			}
		})
	}
}

// TestSweepRunnerPodTotalMinimum holds the Kubernetes runner block's floor to
// the whole pod: with dind the setting must hold the sidecar's fixed share and
// still leave the runner its minimum, so 3 CPUs and 6 GB is the smallest block
// that loads, a smaller figure is refused naming the setting and the minimum,
// and without dind the runner's own minimum applies (gt-gg9hv.38).
func TestSweepRunnerPodTotalMinimum(t *testing.T) {
	t.Parallel()
	const base = `"image":"i","jobs":4,"output_root":"/out","context":"gt-control","backend":"kubernetes"`
	for _, tc := range []struct {
		name  string
		block string
		// want is the error a refused block must hold; empty loads.
		want string
	}{
		{
			name:  "the minimum with dind loads",
			block: `{` + base + `,"cpus":3,"memory":8,"dind":true}`,
		},
		{
			name:  "one CPU below the minimum with dind",
			block: `{` + base + `,"cpus":2,"memory":8,"dind":true}`,
			want:  "runner.cpus = 2: want at least 3",
		},
		{
			name:  "one GB below the minimum with dind",
			block: `{` + base + `,"cpus":3,"memory":7,"dind":true}`,
			want:  "runner.memory = 7: want at least 8 GB",
		},
		{
			name:  "the runner minimum without dind loads",
			block: `{` + base + `,"cpus":1,"memory":2}`,
		},
		{
			name:  "the dind floor does not apply without dind",
			block: `{` + base + `,"cpus":1,"memory":2,"dind":false}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"tier_sweep":{"runner":`+tc.block+`}}`), &p)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("a block at the minimum does not load: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("decoded a pod total below the dind minimum: %+v", p.TierSweep.Runner)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to hold %q", err, tc.want)
			}
		})
	}
}

// TestTierSweepRunnerConfigDindCPUs holds dind_cpus to the sidecar's CPU share:
// the default 2, explicit or omitted, loads, and so does a non-default share,
// which the daemon now passes into the sweep's Spec (gt-esfo9p); a value no
// rendered sidecar would read is refused at decode naming the key, so a setting
// cannot load looking effective and do nothing (gt-h7497c).
func TestTierSweepRunnerConfigDindCPUs(t *testing.T) {
	t.Parallel()
	const k8s = `"image":"i","jobs":4,"output_root":"/out","context":"gt-control","backend":"kubernetes","memory":8,"dind":true`
	for _, tc := range []struct {
		name  string
		block string
		want  int
		// wantErr is every error fragment a refused block must hold; empty loads.
		wantErr []string
	}{
		{name: "an explicit default share loads", block: `{` + k8s + `,"cpus":6,"dind_cpus":2}`, want: 2},
		{name: "an omitted share is the default", block: `{` + k8s + `,"cpus":6}`, want: 2},
		{name: "a zero share is the default", block: `{` + k8s + `,"cpus":6,"dind_cpus":0}`, want: 2},
		{name: "a non-default share loads", block: `{` + k8s + `,"cpus":6,"dind_cpus":3}`, want: 3},
		{name: "a negative share", block: `{` + k8s + `,"cpus":6,"dind_cpus":-1}`, wantErr: []string{"runner.dind_cpus"}},
		{name: "a share equal to cpus", block: `{` + k8s + `,"cpus":6,"dind_cpus":6}`, wantErr: []string{"runner.dind_cpus", "want below cpus"}},
		{
			name:    "a share with dind off",
			block:   `{"image":"i","jobs":4,"output_root":"/out","context":"gt-control","backend":"kubernetes","memory":8,"dind":false,"cpus":6,"dind_cpus":2}`,
			wantErr: []string{"runner.dind_cpus"},
		},
		{
			name:    "a share on the docker backend",
			block:   `{"image":"i","jobs":4,"output_root":"/out","context":"c","backend":"docker","memory":8,"dind":true,"cpus":6,"dind_cpus":2}`,
			wantErr: []string{"runner.dind_cpus"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"tier_sweep":{"runner":`+tc.block+`}}`), &p)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("decoded a dind_cpus setting no sidecar reads: %+v", p.TierSweep.Runner)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %v, want it to hold %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("a runner block with dind_cpus does not decode: %v", err)
			}
			r := p.TierSweep.Runner
			if r == nil {
				t.Fatal("the runner block decoded as nil")
			}
			if got := r.DindCPUShare(); got != tc.want {
				t.Errorf("DindCPUShare() = %d, want %d", got, tc.want)
			}
		})
	}

	// The accepted key also survives the config kernel's strict walk, which is
	// the path a town's settings.json takes; there an explicit default stays
	// distinct from an omitted key, which proves the walk kept it.
	doc := `{"type":"daemon-patrol-config","version":1,"patrols":{"tier_sweep":{"runner":{` + k8s + `,"cpus":6,"dind_cpus":2}}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("settings.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("settings.json with runner.dind_cpus = %v", err)
	}
	if cfg.Patrols.TierSweep.Runner == nil || cfg.Patrols.TierSweep.Runner.DindCPUs != 2 {
		t.Errorf("the kernel's decode lost runner.dind_cpus: %+v", cfg.Patrols.TierSweep.Runner)
	}

	// A non-default share survives the kernel's walk too, so the operator's
	// settings.json reaches the Spec the daemon builds with it (gt-esfo9p).
	nonDefault := `{"type":"daemon-patrol-config","version":1,"patrols":{"tier_sweep":{"runner":{` + k8s + `,"cpus":6,"dind_cpus":3}}}}`
	if err := DecodeJSONFile("settings.json", []byte(nonDefault), &cfg); err != nil {
		t.Fatalf("settings.json with runner.dind_cpus 3 = %v", err)
	}
	if cfg.Patrols.TierSweep.Runner == nil || cfg.Patrols.TierSweep.Runner.DindCPUs != 3 {
		t.Errorf("the kernel's decode lost runner.dind_cpus 3: %+v", cfg.Patrols.TierSweep.Runner)
	}
}

// TestTierSweepRunnerConfigCPURequest holds runner_cpu_request to the runner's
// share: at or below it loads (zero without the key), while a negative value,
// another backend and a value above the share are refused naming the key
// (gt-13dre6.11).
func TestTierSweepRunnerConfigCPURequest(t *testing.T) {
	t.Parallel()
	const k8s = `"image":"i","jobs":4,"output_root":"/out","context":"gt-control","backend":"kubernetes","memory":8`
	for _, tc := range []struct {
		name, block string
		want        int
		wantErr     []string
	}{
		{name: "below the share loads", block: `{` + k8s + `,"cpus":8,"runner_cpu_request":4}`, want: 4},
		{name: "at the share loads", block: `{` + k8s + `,"cpus":8,"runner_cpu_request":8}`, want: 8},
		{name: "omitted asks for the whole share", block: `{` + k8s + `,"cpus":8}`},
		{name: "at the share with dind_cpus set", block: `{` + k8s + `,"cpus":8,"dind":true,"dind_cpus":3,"runner_cpu_request":5}`, want: 5},
		{name: "negative", block: `{` + k8s + `,"cpus":8,"runner_cpu_request":-1}`, wantErr: []string{"runner.runner_cpu_request"}},
		{name: "above the share", block: `{` + k8s + `,"cpus":8,"runner_cpu_request":9}`, wantErr: []string{"runner.runner_cpu_request", "want at most 8"}},
		{name: "above the share with dind", block: `{` + k8s + `,"cpus":8,"dind":true,"runner_cpu_request":7}`, wantErr: []string{"runner.runner_cpu_request", "want at most 6"}},
		{name: "on the docker backend", block: `{"image":"i","jobs":4,"output_root":"/out","context":"c","backend":"docker","memory":8,"cpus":8,"runner_cpu_request":4}`, wantErr: []string{"runner.runner_cpu_request"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			err := json.Unmarshal([]byte(`{"tier_sweep":{"runner":`+tc.block+`}}`), &p)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("decoded a runner_cpu_request no run can use: %+v", p.TierSweep.Runner)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %v, want it to hold %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("a runner block with runner_cpu_request does not decode: %v", err)
			}
			if r := p.TierSweep.Runner; r == nil || r.RunnerCPURequest != tc.want {
				t.Fatalf("runner = %+v, want RunnerCPURequest %d", r, tc.want)
			}
		})
	}

	// The setting survives the kernel's strict walk, the path a town's
	// settings.json takes.
	doc := `{"type":"daemon-patrol-config","version":1,"patrols":{"tier_sweep":{"runner":{` + k8s + `,"cpus":8,"runner_cpu_request":4}}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("settings.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("settings.json with runner.runner_cpu_request = %v", err)
	}
	if cfg.Patrols.TierSweep.Runner == nil || cfg.Patrols.TierSweep.Runner.RunnerCPURequest != 4 {
		t.Errorf("the kernel's decode lost runner_cpu_request: %+v", cfg.Patrols.TierSweep.Runner)
	}
}

// TestTierSweepConfigRunnerShellDefaultsFalse: runner.shell is the opt-in that
// sends the shell stage to the runner. A block that omits it keeps the shell
// stage on the host, and one that sets it decodes true through both the plain
// and the kernel decoders (gt-b0mwr).
func TestTierSweepConfigRunnerShellDefaultsFalse(t *testing.T) {
	t.Parallel()
	const block = `{"backend": "docker", "image": "gt-polecat:main", "cpus": 8, "memory": 24, "jobs": 4, "output_root": "/out/gt-sweep", "context": "colima-gt-sbx"`

	var without PatrolsConfig
	if err := json.Unmarshal([]byte(`{"tier_sweep": {"runner": `+block+`}}}`), &without); err != nil {
		t.Fatalf("a runner block without shell does not decode: %v", err)
	}
	if without.TierSweep.Runner == nil || without.TierSweep.Runner.Shell {
		t.Fatalf("runner without a shell key = %+v, want Shell false", without.TierSweep.Runner)
	}

	const withShell = `{"tier_sweep": {"runner": ` + block + `, "shell": true}}}`
	var with PatrolsConfig
	if err := json.Unmarshal([]byte(withShell), &with); err != nil {
		t.Fatalf("a runner block with shell does not decode: %v", err)
	}
	if with.TierSweep.Runner == nil || !with.TierSweep.Runner.Shell {
		t.Fatalf("runner with shell true = %+v, want Shell true", with.TierSweep.Runner)
	}

	doc := `{"type":"daemon-patrol-config","version":1,"patrols":` + withShell + `}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("settings.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("settings.json with runner.shell = %v", err)
	}
	if cfg.Patrols.TierSweep.Runner == nil || !cfg.Patrols.TierSweep.Runner.Shell {
		t.Error("the kernel's decode dropped runner.shell")
	}
}

// TestDiskMaintenanceCacheTrimInterval: the cache trim's cadence is 15m unless
// the setting names another, and a value the patrol cannot schedule is an error
// that names the setting, at decode and when read, never a fallback to the
// default (gt-gg9hv.24.2).
func TestDiskMaintenanceCacheTrimInterval(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		interval string
		want     time.Duration
		wantErr  string
	}{
		{name: "empty is the 15m default", want: 15 * time.Minute},
		{name: "a valid override is read", interval: "45m", want: 45 * time.Minute},
		{name: "not a duration", interval: "soon", wantErr: "not a Go duration"},
		{name: "zero", interval: "0s", wantErr: "one-minute minimum"},
		{name: "negative", interval: "-2h", wantErr: "one-minute minimum"},
		{name: "sub-minute", interval: "30s", wantErr: "one-minute minimum"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := DiskMaintenanceConfig{CacheTrimInterval: tt.interval}.CacheTrimEvery()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) ||
					!strings.Contains(err.Error(), "patrols.disk_maintenance.cache_trim_interval") {
					t.Fatalf("CacheTrimEvery(%q) = %v, %v; want an error naming the setting and %q", tt.interval, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CacheTrimEvery(%q) error = %v", tt.interval, err)
			}
			if got != tt.want {
				t.Errorf("CacheTrimEvery(%q) = %v, want %v", tt.interval, got, tt.want)
			}
		})
	}

	var cfg PatrolsConfig
	if err := json.Unmarshal([]byte(`{"disk_maintenance": {"cache_trim_interval": "45m"}}`), &cfg); err != nil {
		t.Fatalf("a valid cache_trim_interval does not decode: %v", err)
	}
	if got := cfg.DiskMaintenance.CacheTrimInterval; got != "45m" {
		t.Errorf("cache_trim_interval decoded as %q, want 45m", got)
	}
	for name, doc := range map[string]string{
		"malformed": `{"disk_maintenance": {"cache_trim_interval": "soon"}}`,
		"zero":      `{"disk_maintenance": {"cache_trim_interval": "0s"}}`,
	} {
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(doc), &p); err == nil {
			t.Errorf("%s cache_trim_interval decoded without an error: %+v", name, p.DiskMaintenance)
		}
	}
}

// TestDiskMaintenanceCacheTrimIntervalDefaultIsPinned: the default is 15m because
// the steady-state size of the shared Go cache is about the write rate times
// (the 75-minute age floor plus the trim interval). At 21 GB an hour a 2h default
// holds about 69 GB and 15m holds about 31 GB. Change this value only with that
// arithmetic (gt-fa2ihe).
func TestDiskMaintenanceCacheTrimIntervalDefaultIsPinned(t *testing.T) {
	t.Parallel()
	got, err := DiskMaintenanceConfig{}.CacheTrimEvery()
	if err != nil {
		t.Fatalf("the default cache trim interval does not parse: %v", err)
	}
	if got != 15*time.Minute {
		t.Errorf("default cache trim interval = %v, want 15m: steady state is rate x (75m floor + interval), so a longer default lets the cache outgrow its cap", got)
	}
}

// TestCacheTrimEarlyPercent: the early cache trim's percent defaults to 75, a
// value from 50 to 95 is read, and a value outside that range is refused with
// an error naming the setting, at decode and from code alike.
func TestCacheTrimEarlyPercent(t *testing.T) {
	t.Parallel()
	pct := func(p int) *int { return &p }
	cases := []struct {
		name    string
		percent *int
		want    int
		wantErr bool
	}{
		{name: "absent is the 75 default", want: 75},
		{name: "the lower bound is read", percent: pct(50), want: 50},
		{name: "the upper bound is read", percent: pct(95), want: 95},
		{name: "49 is refused", percent: pct(49), wantErr: true},
		{name: "96 is refused", percent: pct(96), wantErr: true},
		{name: "zero is refused, not the default", percent: pct(0), wantErr: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := DiskMaintenanceConfig{CacheTrimEarlyPercent: tt.percent}.CacheTrimEarlyPercentValue()
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.cache_trim_early_percent") {
					t.Fatalf("CacheTrimEarlyPercentValue() = %v, %v; want an error naming the setting", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CacheTrimEarlyPercentValue() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("CacheTrimEarlyPercentValue() = %d, want %d", got, tt.want)
			}
		})
	}

	var cfg PatrolsConfig
	if err := json.Unmarshal([]byte(`{"disk_maintenance": {"cache_trim_early_percent": 80}}`), &cfg); err != nil {
		t.Fatalf("a valid cache_trim_early_percent does not decode: %v", err)
	}
	if cfg.DiskMaintenance.CacheTrimEarlyPercent == nil || *cfg.DiskMaintenance.CacheTrimEarlyPercent != 80 {
		t.Fatalf("cache_trim_early_percent decoded as %v, want 80", cfg.DiskMaintenance.CacheTrimEarlyPercent)
	}
	encoded, err := json.Marshal(cfg.DiskMaintenance)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(encoded), `"cache_trim_early_percent":80`) {
		t.Errorf("encoded %s does not carry the setting back out", encoded)
	}
	for name, doc := range map[string]string{
		"below the range": `{"disk_maintenance": {"cache_trim_early_percent": 49}}`,
		"above the range": `{"disk_maintenance": {"cache_trim_early_percent": 96}}`,
	} {
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(doc), &p); err == nil {
			t.Errorf("%s cache_trim_early_percent decoded without an error: %+v", name, p.DiskMaintenance)
		}
	}
}

// TestDiskMaintenanceCICacheSettings: the CI build-cache trim's three settings
// default to 1h, 12h and 30GB, and a value the patrol cannot act on is refused
// naming its own key, zero and negative values included, never read as the
// default (gt-gg9hv.57).
func TestDiskMaintenanceCICacheSettings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		field   string
		value   string
		want    string
		wantErr string
	}{
		{name: "interval empty is the 1h default", field: "ci_cache_trim_interval", want: "1h0m0s"},
		{name: "interval override is read", field: "ci_cache_trim_interval", value: "30m", want: "30m0s"},
		{name: "interval zero is refused", field: "ci_cache_trim_interval", value: "0s", wantErr: "one-minute minimum"},
		{name: "interval negative is refused", field: "ci_cache_trim_interval", value: "-1h", wantErr: "one-minute minimum"},
		{name: "interval malformed is refused", field: "ci_cache_trim_interval", value: "hourly", wantErr: "not a Go duration"},
		{name: "max age empty is the 12h default", field: "ci_cache_max_age", want: "12h0m0s"},
		{name: "max age override is read", field: "ci_cache_max_age", value: "24h", want: "24h0m0s"},
		{name: "max age zero is refused", field: "ci_cache_max_age", value: "0h", wantErr: "one-minute minimum"},
		{name: "max age negative is refused", field: "ci_cache_max_age", value: "-12h", wantErr: "one-minute minimum"},
		{name: "warn bytes empty is the 30GB default", field: "ci_cache_warn_bytes", want: "32212254720"},
		{name: "warn bytes override is read", field: "ci_cache_warn_bytes", value: "512MB", want: "536870912"},
		{name: "warn bytes zero is refused", field: "ci_cache_warn_bytes", value: "0GB", wantErr: "zero"},
		{name: "warn bytes negative is refused", field: "ci_cache_warn_bytes", value: "-30GB", wantErr: "not a size"},
		{name: "warn bytes malformed is refused", field: "ci_cache_warn_bytes", value: "lots", wantErr: "not a size"},
		{name: "warn bytes overflow is refused", field: "ci_cache_warn_bytes", value: "99999999TB", wantErr: "too large"},
		{name: "warn bytes digits past int64 are refused", field: "ci_cache_warn_bytes", value: "99999999999999999999", wantErr: "not a size"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := DiskMaintenanceConfig{}
			var (
				got string
				err error
			)
			switch tt.field {
			case "ci_cache_trim_interval":
				cfg.CICacheTrimInterval = tt.value
				var d time.Duration
				d, err = cfg.CICacheTrimEvery()
				got = d.String()
			case "ci_cache_max_age":
				cfg.CICacheMaxAge = tt.value
				var d time.Duration
				d, err = cfg.CICacheMaxAgeDuration()
				got = d.String()
			case "ci_cache_warn_bytes":
				cfg.CICacheWarnBytes = tt.value
				var n int64
				n, err = cfg.CICacheWarnLimit()
				got = strconv.FormatInt(n, 10)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) ||
					!strings.Contains(err.Error(), "patrols.disk_maintenance."+tt.field) {
					t.Fatalf("%s = %q: got %s, %v; want an error naming the key and %q", tt.field, tt.value, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s = %q: error %v", tt.field, tt.value, err)
			}
			if got != tt.want {
				t.Errorf("%s = %q: got %s, want %s", tt.field, tt.value, got, tt.want)
			}
		})
	}

	for name, doc := range map[string]string{
		"interval zero":   `{"disk_maintenance": {"ci_cache_trim_interval": "0s"}}`,
		"max age zero":    `{"disk_maintenance": {"ci_cache_max_age": "0h"}}`,
		"warn bytes zero": `{"disk_maintenance": {"ci_cache_warn_bytes": "0GB"}}`,
	} {
		var p PatrolsConfig
		if err := json.Unmarshal([]byte(doc), &p); err == nil {
			t.Errorf("%s decoded without an error: %+v", name, p.DiskMaintenance)
		}
	}
	var p PatrolsConfig
	doc := `{"disk_maintenance": {"ci_cache_trim_interval": "2h", "ci_cache_max_age": "6h", "ci_cache_warn_bytes": "10GB"}}`
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatalf("valid ci_cache settings do not decode: %v", err)
	}
	if p.DiskMaintenance.CICacheTrimInterval != "2h" || p.DiskMaintenance.CICacheMaxAge != "6h" || p.DiskMaintenance.CICacheWarnBytes != "10GB" {
		t.Errorf("ci_cache settings decoded as %+v", p.DiskMaintenance)
	}
}

// TestDiskMaintenanceCIGocacheCap: the ci-gocache size cap is the 40GB default
// when unset and the parsed size otherwise, at the accessor and at config load
// alike, so an empty setting is never an error (gt-zyu539).
func TestDiskMaintenanceCIGocacheCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		doc   string
		want  int64
	}{
		{name: "empty is the 40GB default", doc: `{"disk_maintenance": {}}`, want: 40 << 30},
		{name: "an explicit size is read", value: "20GB", doc: `{"disk_maintenance": {"ci_gocache_cap_bytes": "20GB"}}`, want: 20 << 30},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := (DiskMaintenanceConfig{CIGocacheCapBytes: tt.value}).CIGocacheCapLimit()
			if err != nil {
				t.Fatalf("CIGocacheCapLimit(%q): %v", tt.value, err)
			}
			if got != tt.want {
				t.Errorf("CIGocacheCapLimit(%q) = %d, want %d", tt.value, got, tt.want)
			}
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(tt.doc), &p); err != nil {
				t.Fatalf("config load with ci_gocache_cap_bytes %q: %v", tt.value, err)
			}
			got, err = p.DiskMaintenance.CIGocacheCapLimit()
			if err != nil {
				t.Fatalf("config load with ci_gocache_cap_bytes %q: CIGocacheCapLimit: %v", tt.value, err)
			}
			if got != tt.want {
				t.Errorf("config load with ci_gocache_cap_bytes %q = %d, want %d", tt.value, got, tt.want)
			}
		})
	}
}

// TestDiskMaintenanceCIGocacheCapRefuses: a cap the trim cannot act on is
// refused naming its own key, from the accessor and at config load, and is
// never read as the default (gt-zyu539).
func TestDiskMaintenanceCIGocacheCapRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "zero is refused", value: "0", wantErr: "zero"},
		{name: "negative is refused", value: "-1GB", wantErr: "not a size"},
		{name: "malformed is refused", value: "lots", wantErr: "not a size"},
		{name: "overflow is refused", value: "99999999TB", wantErr: "too large"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := (DiskMaintenanceConfig{CIGocacheCapBytes: tt.value}).CIGocacheCapLimit(); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_gocache_cap_bytes") ||
				!strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("CIGocacheCapLimit(%q) = %v; want an error naming the key and %q", tt.value, err, tt.wantErr)
			}
			doc := `{"disk_maintenance": {"ci_gocache_cap_bytes": "` + tt.value + `"}}`
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_gocache_cap_bytes") {
				t.Errorf("config load with ci_gocache_cap_bytes %q = %v; want an error naming the key", tt.value, err)
			}
		})
	}
}

// TestDiskMaintenanceCIEngineCacheKeep: the CI engine build cache's size bound is
// the 10GB default when unset and the parsed size otherwise, at the accessor and
// at config load alike, so an empty setting is never an error (gt-mwlgcy).
func TestDiskMaintenanceCIEngineCacheKeep(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		doc   string
		want  int64
	}{
		{name: "empty is the 10GB default", doc: `{"disk_maintenance": {}}`, want: 10 << 30},
		{name: "an explicit size is read", value: "20GB", doc: `{"disk_maintenance": {"ci_engine_cache_keep_bytes": "20GB"}}`, want: 20 << 30},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := (DiskMaintenanceConfig{CIEngineCacheKeepBytes: tt.value}).CIEngineCacheKeepLimit()
			if err != nil {
				t.Fatalf("CIEngineCacheKeepLimit(%q): %v", tt.value, err)
			}
			if got != tt.want {
				t.Errorf("CIEngineCacheKeepLimit(%q) = %d, want %d", tt.value, got, tt.want)
			}
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(tt.doc), &p); err != nil {
				t.Fatalf("config load with ci_engine_cache_keep_bytes %q: %v", tt.value, err)
			}
			got, err = p.DiskMaintenance.CIEngineCacheKeepLimit()
			if err != nil {
				t.Fatalf("config load with ci_engine_cache_keep_bytes %q: CIEngineCacheKeepLimit: %v", tt.value, err)
			}
			if got != tt.want {
				t.Errorf("config load with ci_engine_cache_keep_bytes %q = %d, want %d", tt.value, got, tt.want)
			}
		})
	}
}

// TestDiskMaintenanceCIEngineCacheKeepRefuses: a build cache bound the prune
// cannot act on is refused naming its own key, from the accessor and at config
// load, and is never read as the default (gt-mwlgcy).
func TestDiskMaintenanceCIEngineCacheKeepRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "zero is refused", value: "0", wantErr: "zero"},
		{name: "negative is refused", value: "-1GB", wantErr: "not a size"},
		{name: "malformed is refused", value: "lots", wantErr: "not a size"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := (DiskMaintenanceConfig{CIEngineCacheKeepBytes: tt.value}).CIEngineCacheKeepLimit(); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_cache_keep_bytes") ||
				!strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("CIEngineCacheKeepLimit(%q) = %v; want an error naming the key and %q", tt.value, err, tt.wantErr)
			}
			doc := `{"disk_maintenance": {"ci_engine_cache_keep_bytes": "` + tt.value + `"}}`
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_cache_keep_bytes") {
				t.Errorf("config load with ci_engine_cache_keep_bytes %q = %v; want an error naming the key", tt.value, err)
			}
		})
	}
}

// TestDiskMaintenanceCIEnginePruneSettings: the CI engine prune's settings default
// to 1h, 48h, 6h and ["ci-base"]; a value the patrol cannot act on is refused naming
// its own key, and an explicit empty keep list is refused rather than read as
// the default (gt-i02983, gt-w9nv86).
func TestDiskMaintenanceCIEnginePruneSettings(t *testing.T) {
	t.Parallel()
	t.Run("interval empty is the 1h default, override is read", func(t *testing.T) {
		t.Parallel()
		every, err := DiskMaintenanceConfig{}.CIEnginePruneEvery()
		if err != nil || every.String() != "1h0m0s" {
			t.Fatalf("empty interval = %v, %v; want 1h0m0s", every, err)
		}
		every, err = DiskMaintenanceConfig{CIEnginePruneInterval: "30m"}.CIEnginePruneEvery()
		if err != nil || every.String() != "30m0s" {
			t.Fatalf("interval 30m = %v, %v; want 30m0s", every, err)
		}
	})
	t.Run("interval refused naming its key", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"0s", "-1h", "hourly"} {
			_, err := DiskMaintenanceConfig{CIEnginePruneInterval: raw}.CIEnginePruneEvery()
			if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_prune_interval") {
				t.Errorf("interval %q: error %v, want one naming the key", raw, err)
			}
		}
	})
	t.Run("age empty is the 48h default, override is read, zero refused", func(t *testing.T) {
		t.Parallel()
		age, err := DiskMaintenanceConfig{}.CIEnginePruneAgeDuration()
		if err != nil || age.String() != "48h0m0s" {
			t.Fatalf("empty age = %v, %v; want 48h0m0s", age, err)
		}
		age, err = DiskMaintenanceConfig{CIEnginePruneAge: "24h"}.CIEnginePruneAgeDuration()
		if err != nil || age.String() != "24h0m0s" {
			t.Fatalf("age 24h = %v, %v; want 24h0m0s", age, err)
		}
		_, err = DiskMaintenanceConfig{CIEnginePruneAge: "0h"}.CIEnginePruneAgeDuration()
		if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_prune_age") {
			t.Errorf("age 0h: error %v, want one naming the key", err)
		}
	})
	t.Run("keep repos: absent is the three-name default, explicit list is read", func(t *testing.T) {
		t.Parallel()
		repos, err := DiskMaintenanceConfig{}.CIEngineKeepRepoList()
		want := []string{"ci-base", "dolthub/dolt-sql-server", "testcontainers/ryuk"}
		if err != nil || !slices.Equal(repos, want) {
			t.Fatalf("absent keep repos = %v, %v; want %v", repos, err, want)
		}
		repos, err = DiskMaintenanceConfig{CIEngineKeepRepos: []string{"ci-base", "org/tools"}}.CIEngineKeepRepoList()
		if err != nil || !slices.Equal(repos, []string{"ci-base", "org/tools"}) {
			t.Fatalf("keep repos = %v, %v; want the list", repos, err)
		}
	})
	t.Run("keep repos: explicit empty and a malformed name are refused", func(t *testing.T) {
		t.Parallel()
		for name, repos := range map[string][]string{
			"explicit empty":    {},
			"with a space":      {"ci base"},
			"with a dash lead":  {"-ci-base"},
			"with a tag":        {"ci-base:latest"},
			"with a slash lead": {"/ci-base"},
		} {
			_, err := DiskMaintenanceConfig{CIEngineKeepRepos: repos}.CIEngineKeepRepoList()
			if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_keep_repos") {
				t.Errorf("%s: error %v, want one naming the key", name, err)
			}
		}
	})
	t.Run("the patrol block refuses a bad value at decode", func(t *testing.T) {
		t.Parallel()
		for name, doc := range map[string]string{
			"interval zero":    `{"disk_maintenance": {"ci_engine_prune_interval": "0s"}}`,
			"age zero":         `{"disk_maintenance": {"ci_engine_prune_age": "0h"}}`,
			"keep repos empty": `{"disk_maintenance": {"ci_engine_keep_repos": []}}`,
		} {
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Errorf("%s decoded without an error: %+v", name, p.DiskMaintenance)
			}
		}
		var p PatrolsConfig
		doc := `{"disk_maintenance": {"ci_engine_prune_interval": "2h", "ci_engine_prune_age": "72h", "ci_engine_keep_repos": ["ci-base"]}}`
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatalf("valid ci_engine settings do not decode: %v", err)
		}
		if p.DiskMaintenance.CIEnginePruneInterval != "2h" || p.DiskMaintenance.CIEnginePruneAge != "72h" ||
			!slices.Equal(p.DiskMaintenance.CIEngineKeepRepos, []string{"ci-base"}) {
			t.Errorf("ci_engine settings decoded as %+v", p.DiskMaintenance)
		}
	})
	t.Run("unused age empty is 6h, an override is read, and a value under 1h is refused naming the key", func(t *testing.T) {
		t.Parallel()
		age, err := DiskMaintenanceConfig{}.CIEngineUnusedAgeDuration()
		if err != nil || age != 6*time.Hour {
			t.Fatalf("empty unused age = %v, %v; want 6h0m0s", age, err)
		}
		age, err = DiskMaintenanceConfig{CIEngineUnusedAge: "12h"}.CIEngineUnusedAgeDuration()
		if err != nil || age != 12*time.Hour {
			t.Fatalf("unused age 12h = %v, %v; want 12h0m0s", age, err)
		}
		for _, bad := range []string{"59m", "0h", "-1h", "six hours"} {
			_, err := DiskMaintenanceConfig{CIEngineUnusedAge: bad}.CIEngineUnusedAgeDuration()
			if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_unused_age") {
				t.Errorf("unused age %q: error %v, want one naming the key", bad, err)
			}
		}
		// gt config validate refuses the same values through the patrol block's
		// decode, which is the load it performs.
		for _, bad := range []string{"30m", "six hours"} {
			var p PatrolsConfig
			doc := `{"disk_maintenance": {"ci_engine_unused_age": "` + bad + `"}}`
			if err := json.Unmarshal([]byte(doc), &p); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_unused_age") {
				t.Errorf("unused age %q decoded with error %v, want a refusal naming the key", bad, err)
			}
		}
	})
}

// TestCIEngineOrphanJobAge: the orphan job age is 12h when the setting is absent
// and an explicit value otherwise, and a value under 6h or not a duration is
// refused naming the key, at the accessor and at config load alike (gt-cd2oqm).
func TestCIEngineOrphanJobAge(t *testing.T) {
	t.Parallel()

	t.Run("empty is 12h and 24h is read", func(t *testing.T) {
		t.Parallel()
		age, err := DiskMaintenanceConfig{}.CIEngineOrphanJobAgeDuration()
		if err != nil || age != 12*time.Hour {
			t.Fatalf("empty orphan job age = %v, %v; want 12h0m0s", age, err)
		}
		age, err = DiskMaintenanceConfig{CIEngineOrphanJobAge: "24h"}.CIEngineOrphanJobAgeDuration()
		if err != nil || age != 24*time.Hour {
			t.Fatalf("orphan job age 24h = %v, %v; want 24h0m0s", age, err)
		}
	})

	t.Run("1h and soon are refused naming the key", func(t *testing.T) {
		t.Parallel()
		for bad, want := range map[string]string{
			"1h":   "want at least",
			"soon": "is not a Go duration",
		} {
			_, err := DiskMaintenanceConfig{CIEngineOrphanJobAge: bad}.CIEngineOrphanJobAgeDuration()
			if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_orphan_job_age") ||
				!strings.Contains(err.Error(), want) {
				t.Errorf("orphan job age %q: error %v, want one naming the key and saying %q", bad, err, want)
			}
		}
	})

	// The patrol block's decode runs Validate, so config load refuses the same
	// values the accessor does.
	t.Run("the patrol block refuses a bad value at decode", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"1h", "soon"} {
			var p PatrolsConfig
			doc := `{"disk_maintenance": {"ci_engine_orphan_job_age": "` + bad + `"}}`
			if err := json.Unmarshal([]byte(doc), &p); err == nil ||
				!strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_orphan_job_age") {
				t.Errorf("orphan job age %q decoded with error %v, want a refusal naming the key", bad, err)
			}
		}
	})
}

// TestDiskMaintenanceCIEnginePruneCap: the engine prune's per-kind candidate cap
// is 50 when the setting is absent and the explicit value otherwise, at the
// accessor and at config load alike, so an absent key is never an error
// (gt-ul5n4r).
func TestDiskMaintenanceCIEnginePruneCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value *int
		doc   string
		want  int
	}{
		{name: "absent is the 50 default", value: nil, doc: `{"disk_maintenance": {}}`, want: 50},
		{name: "one is read", value: intPtr(1), doc: `{"disk_maintenance": {"ci_engine_prune_max_per_kind": 1}}`, want: 1},
		{name: "200 is read", value: intPtr(200), doc: `{"disk_maintenance": {"ci_engine_prune_max_per_kind": 200}}`, want: 200},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := (DiskMaintenanceConfig{CIEnginePruneMaxPerKind: tt.value}).CIEnginePruneCap()
			if err != nil {
				t.Fatalf("CIEnginePruneCap(%v): %v", tt.value, err)
			}
			if got != tt.want {
				t.Errorf("CIEnginePruneCap(%v) = %d, want %d", tt.value, got, tt.want)
			}
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(tt.doc), &p); err != nil {
				t.Fatalf("config load %s: %v", tt.doc, err)
			}
			got, err = p.DiskMaintenance.CIEnginePruneCap()
			if err != nil {
				t.Fatalf("config load %s: CIEnginePruneCap: %v", tt.doc, err)
			}
			if got != tt.want {
				t.Errorf("config load %s = %d, want %d", tt.doc, got, tt.want)
			}
		})
	}
}

// TestDiskMaintenanceCIEnginePruneCapRefuses: a per-kind cap of zero or less is
// refused with an error naming its key, from the accessor and at config load,
// and a JSON object holding an explicit 0 is refused rather than read as absent
// (gt-ul5n4r).
func TestDiskMaintenanceCIEnginePruneCapRefuses(t *testing.T) {
	t.Parallel()
	t.Run("accessor refuses zero and negative naming its key", func(t *testing.T) {
		t.Parallel()
		for _, value := range []int{0, -1} {
			_, err := (DiskMaintenanceConfig{CIEnginePruneMaxPerKind: intPtr(value)}).CIEnginePruneCap()
			if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_prune_max_per_kind") {
				t.Errorf("CIEnginePruneCap(%d) = %v; want an error naming the key", value, err)
			}
		}
	})
	t.Run("config load refuses an explicit zero or negative and accepts an absent key", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			doc     string
			refused bool
			want    int
		}{
			{name: "explicit zero", doc: `{"disk_maintenance": {"ci_engine_prune_max_per_kind": 0}}`, refused: true},
			{name: "negative", doc: `{"disk_maintenance": {"ci_engine_prune_max_per_kind": -1}}`, refused: true},
			{name: "absent key is the default, not a refusal", doc: `{"disk_maintenance": {}}`, want: 50},
		}
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var p PatrolsConfig
				err := json.Unmarshal([]byte(tt.doc), &p)
				if tt.refused {
					if err == nil || !strings.Contains(err.Error(), "patrols.disk_maintenance.ci_engine_prune_max_per_kind") {
						t.Errorf("config load %s = %v; want a refusal naming the key", tt.doc, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("config load %s: %v", tt.doc, err)
				}
				got, err := p.DiskMaintenance.CIEnginePruneCap()
				if err != nil || got != tt.want {
					t.Errorf("config load %s: CIEnginePruneCap = %d, %v; want %d", tt.doc, got, err, tt.want)
				}
			})
		}
	})
}

// TestDiskMaintenanceSweepRunsPruneSettings: the three sweep-runs prune settings
// read their defaults when empty, read an override, and refuse a value the patrol
// cannot use, each error naming its key.
func TestDiskMaintenanceSweepRunsPruneSettings(t *testing.T) {
	t.Parallel()
	t.Run("defaults are 6h, keep 30, min age 72h", func(t *testing.T) {
		t.Parallel()
		c := DiskMaintenanceConfig{}
		every, err := c.SweepRunsPruneEvery()
		if err != nil || every.String() != "6h0m0s" {
			t.Fatalf("empty interval = %v, %v; want 6h0m0s", every, err)
		}
		keep, err := c.SweepRunsKeepCount()
		if err != nil || keep != 30 {
			t.Fatalf("empty keep = %v, %v; want 30", keep, err)
		}
		age, err := c.SweepRunsMinAgeDuration()
		if err != nil || age.String() != "72h0m0s" {
			t.Fatalf("empty min age = %v, %v; want 72h0m0s", age, err)
		}
	})
	t.Run("overrides are read", func(t *testing.T) {
		t.Parallel()
		keep := 5
		c := DiskMaintenanceConfig{SweepRunsPruneInterval: "2h", SweepRunsKeep: &keep, SweepRunsMinAge: "24h"}
		if every, err := c.SweepRunsPruneEvery(); err != nil || every.String() != "2h0m0s" {
			t.Errorf("interval 2h = %v, %v", every, err)
		}
		if got, err := c.SweepRunsKeepCount(); err != nil || got != 5 {
			t.Errorf("keep 5 = %v, %v", got, err)
		}
		if age, err := c.SweepRunsMinAgeDuration(); err != nil || age.String() != "24h0m0s" {
			t.Errorf("min age 24h = %v, %v", age, err)
		}
	})
	t.Run("invalid values are refused naming their key", func(t *testing.T) {
		t.Parallel()
		zero := 0
		for name, tc := range map[string]struct {
			cfg DiskMaintenanceConfig
			key string
			run func(DiskMaintenanceConfig) error
		}{
			"interval zero": {DiskMaintenanceConfig{SweepRunsPruneInterval: "0s"}, "patrols.disk_maintenance.sweep_runs_prune_interval",
				func(c DiskMaintenanceConfig) error { _, err := c.SweepRunsPruneEvery(); return err }},
			"interval hourly": {DiskMaintenanceConfig{SweepRunsPruneInterval: "hourly"}, "patrols.disk_maintenance.sweep_runs_prune_interval",
				func(c DiskMaintenanceConfig) error { _, err := c.SweepRunsPruneEvery(); return err }},
			"keep zero": {DiskMaintenanceConfig{SweepRunsKeep: &zero}, "patrols.disk_maintenance.sweep_runs_keep",
				func(c DiskMaintenanceConfig) error { _, err := c.SweepRunsKeepCount(); return err }},
			"min age zero": {DiskMaintenanceConfig{SweepRunsMinAge: "0h"}, "patrols.disk_maintenance.sweep_runs_min_age",
				func(c DiskMaintenanceConfig) error { _, err := c.SweepRunsMinAgeDuration(); return err }},
		} {
			err := tc.run(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("%s: error %v, want one naming %s", name, err, tc.key)
			}
		}
	})
	t.Run("the patrol block refuses a bad value at decode", func(t *testing.T) {
		t.Parallel()
		for name, doc := range map[string]string{
			"interval zero": `{"disk_maintenance": {"sweep_runs_prune_interval": "0s"}}`,
			"keep zero":     `{"disk_maintenance": {"sweep_runs_keep": 0}}`,
			"min age zero":  `{"disk_maintenance": {"sweep_runs_min_age": "0h"}}`,
		} {
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Errorf("%s decoded without an error: %+v", name, p.DiskMaintenance)
			}
		}
		var p PatrolsConfig
		doc := `{"disk_maintenance": {"sweep_runs_prune_interval": "3h", "sweep_runs_keep": 12, "sweep_runs_min_age": "48h"}}`
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatalf("valid sweep_runs settings do not decode: %v", err)
		}
		if p.DiskMaintenance.SweepRunsPruneInterval != "3h" || p.DiskMaintenance.SweepRunsKeep == nil ||
			*p.DiskMaintenance.SweepRunsKeep != 12 || p.DiskMaintenance.SweepRunsMinAge != "48h" {
			t.Errorf("sweep_runs settings decoded as %+v", p.DiskMaintenance)
		}
	})
}

// TestDiskMaintenanceTargetEvery: a cadence is a Go duration of at least a
// minute, and an empty one keeps the daily window.
func TestDiskMaintenanceTargetEvery(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		interval string
		want     time.Duration
		wantErr  string
	}{
		{name: "empty keeps the daily window"},
		{name: "hours", interval: "2h", want: 2 * time.Hour},
		{name: "the minimum", interval: "1m", want: time.Minute},
		{name: "not a duration", interval: "soon", wantErr: "not a Go duration"},
		{name: "zero", interval: "0s", wantErr: "one-minute minimum"},
		{name: "negative", interval: "-2h", wantErr: "one-minute minimum"},
		{name: "sub-minute", interval: "30s", wantErr: "one-minute minimum"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := DiskMaintenanceTarget{Interval: tt.interval}.Every()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Every(%q) = %v, %v; want an error naming %q", tt.interval, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Every(%q) = %v", tt.interval, err)
			}
			if got != tt.want {
				t.Errorf("Every(%q) = %v, want %v", tt.interval, got, tt.want)
			}
		})
	}
}

// The daemon.supervisor setting selects the service manager a provisioned
// daemon runs under: the three kinds, and unset keeps the host's own
// detection.
func TestDaemonPatrolConfig_SupervisorKind(t *testing.T) {
	t.Parallel()

	// The constants A3's compose file and A2's detection are built on; a
	// rename here has to reach them.
	if ContainerModeEnv != "GT_DAEMON_SUPERVISOR" {
		t.Errorf("ContainerModeEnv = %q, want GT_DAEMON_SUPERVISOR", ContainerModeEnv)
	}
	if ContainerNameEnv != "GT_DAEMON_CONTAINER_NAME" {
		t.Errorf("ContainerNameEnv = %q, want GT_DAEMON_CONTAINER_NAME", ContainerNameEnv)
	}
	if LaunchdJobEnv != "XPC_SERVICE_NAME" {
		t.Errorf("LaunchdJobEnv = %q, want XPC_SERVICE_NAME", LaunchdJobEnv)
	}
	if SystemdInvocationEnv != "INVOCATION_ID" {
		t.Errorf("SystemdInvocationEnv = %q, want INVOCATION_ID", SystemdInvocationEnv)
	}
	if SupervisorContainer != "container" || SupervisorSystemd != "systemd" {
		t.Errorf("supervisor kinds = %q, %q", SupervisorSystemd, SupervisorContainer)
	}

	for _, tt := range []struct{ name, value string }{
		{"systemd", SupervisorSystemd},
		{"container", SupervisorContainer},
		{"unset", ""},
	} {
		value := tt.value
		body := `{}`
		if value != "" {
			body = `{"supervisor":"` + value + `"}`
		}
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
				t.Fatalf("decode %s = %v", body, err)
			}
			if got, err := cfg.SupervisorKind(); err != nil || got != value {
				t.Fatalf("SupervisorKind() = %q, %v; want %q, nil", got, err, value)
			}
			// The rewrite carries the operator's value, so the next load reads
			// the same kind.
			out, err := json.Marshal(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			hasKey := strings.Contains(string(out), `"supervisor"`)
			if hasKey != (value != "") {
				t.Fatalf("rewrite %s carries the key = %v, want %v", out, hasKey, value != "")
			}
			var reloaded DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", out, &reloaded); err != nil {
				t.Fatalf("reload %s = %v", out, err)
			}
			if got, err := reloaded.SupervisorKind(); err != nil || got != value {
				t.Errorf("after the rewrite SupervisorKind() = %q, %v; want %q, nil", got, err, value)
			}
		})
	}
}

// A kind gt does not run is refused, and the error names the two kinds that
// are accepted. launchd is one such kind: a town still carrying it is refused
// rather than read as a launchd job (gt-o17leb).
func TestDaemonPatrolConfig_SupervisorKindRefusesUnknown(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"kube", "launchd"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(`{"supervisor":"`+value+`"}`), &cfg); err != nil {
				t.Fatalf("decode = %v", err)
			}
			got, err := cfg.SupervisorKind()
			if err == nil {
				t.Fatalf("SupervisorKind() = %q, nil; want an error", got)
			}
			if got != "" {
				t.Errorf("SupervisorKind() kind = %q beside the error, want empty", got)
			}
			for _, want := range []string{`"` + value + `"`, `accepted values are "systemd" and "container"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %s", err, want)
				}
			}
		})
	}
}

func TestDaemonPatrolConfig_ContainerNames(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		body        string
		wantName    string
		wantProject string
	}{
		{"both unset", `{}`, "gt-town-daemon-1", "gt-town"},
		{"both set", `{"container_name":"gt-scratch-daemon-1","compose_project":"gt-scratch"}`,
			"gt-scratch-daemon-1", "gt-scratch"},
		{"only the name", `{"container_name":"gt-scratch-daemon-1"}`,
			"gt-scratch-daemon-1", "gt-town"},
		{"only the project", `{"compose_project":"gt-scratch"}`,
			"gt-town-daemon-1", "gt-scratch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tt.body), &cfg); err != nil {
				t.Fatalf("decode %s = %v", tt.body, err)
			}
			if got := cfg.ContainerName(); got != tt.wantName {
				t.Errorf("ContainerName() = %q, want %q", got, tt.wantName)
			}
			if got := cfg.ComposeProject(); got != tt.wantProject {
				t.Errorf("ComposeProject() = %q, want %q", got, tt.wantProject)
			}
		})
	}
}

// A town whose settings omit "daemon" hands the callers a nil config; it keeps
// the host's detection and the container defaults rather than panicking.
func TestDaemonPatrolConfig_NilConfigKeepsDetectionAndDefaults(t *testing.T) {
	t.Parallel()
	var cfg *DaemonPatrolConfig
	if got, err := cfg.SupervisorKind(); got != "" || err != nil {
		t.Errorf("SupervisorKind() = %q, %v; want the empty kind and no error", got, err)
	}
	if got := cfg.ContainerName(); got != DefaultContainerName {
		t.Errorf("ContainerName() = %q, want %q", got, DefaultContainerName)
	}
	if got := cfg.ComposeProject(); got != DefaultComposeProject {
		t.Errorf("ComposeProject() = %q, want %q", got, DefaultComposeProject)
	}
}

// A container_name and compose_project are set together or not at all, and each
// must have the shape docker and compose accept: the container supervisor
// builds argv from both, and a value that reads as a flag or a path would reach
// it unchecked otherwise.
func TestDaemonPatrolConfig_ValidateContainerNames(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		body    string
		wantErr string
	}{
		{"both unset", `{}`, ""},
		{"both set", `{"container_name":"gt-scratch-daemon-1","compose_project":"gt-scratch"}`, ""},
		{"only the name", `{"container_name":"gt-scratch-daemon-1"}`, "set both or neither"},
		{"only the project", `{"compose_project":"gt-scratch"}`, "set both or neither"},
		{"name leads with a dash", `{"container_name":"-rm","compose_project":"gt-scratch"}`, `daemon.container_name "-rm"`},
		{"name has a space", `{"container_name":"gt scratch","compose_project":"gt-scratch"}`, `daemon.container_name "gt scratch"`},
		{"name has a slash", `{"container_name":"gt/scratch","compose_project":"gt-scratch"}`, `daemon.container_name "gt/scratch"`},
		{"name is one character", `{"container_name":"g","compose_project":"gt-scratch"}`, `daemon.container_name "g"`},
		{"project is uppercase", `{"container_name":"gt-scratch-daemon-1","compose_project":"Gt-Scratch"}`, `daemon.compose_project "Gt-Scratch"`},
		{"project has a dot", `{"container_name":"gt-scratch-daemon-1","compose_project":"gt.scratch"}`, `daemon.compose_project "gt.scratch"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tt.body), &cfg); err != nil {
				t.Fatalf("decode %s = %v", tt.body, err)
			}
			err := cfg.ValidateContainerNames()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateContainerNames() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateContainerNames() = nil, want an error naming %s", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not name %s", err, tt.wantErr)
			}
		})
	}
}

func TestDaemonPatrolConfig_ValidateContainerNamesNilConfig(t *testing.T) {
	t.Parallel()
	var cfg *DaemonPatrolConfig
	if err := cfg.ValidateContainerNames(); err != nil {
		t.Errorf("ValidateContainerNames() on nil = %v, want nil", err)
	}
}

// The dev-tag step reads the polecat image from the CI registry the setting names.
// Unset, the setting is the images workflow's repository; set, it must be a bare
// host:port and a repository path, never a URL (gt-f1igu0).
func TestDaemonPatrolConfig_PolecatImageSource(t *testing.T) {
	t.Parallel()
	if got := (&DaemonPatrolConfig{}).PolecatImageSource(); got != DefaultPolecatImageSource {
		t.Errorf("PolecatImageSource() unset = %q, want the default %q", got, DefaultPolecatImageSource)
	}
	var nilCfg *DaemonPatrolConfig
	if got := nilCfg.PolecatImageSource(); got != DefaultPolecatImageSource {
		t.Errorf("PolecatImageSource() on nil = %q, want the default", got)
	}
	if DefaultPolecatImageSource != "forgejo:3000/bot-registry/gastown-polecat" {
		t.Errorf("DefaultPolecatImageSource = %q, want forgejo:3000/bot-registry/gastown-polecat", DefaultPolecatImageSource)
	}
	for _, tt := range []struct {
		name    string
		body    string
		wantErr string
	}{
		{"unset", `{}`, ""},
		{"host and repository", `{"polecat_image_source":"registry.internal:5000/owner/gastown-polecat"}`, ""},
		{"scheme", `{"polecat_image_source":"https://forgejo:3000/bot-registry/gastown-polecat"}`, "not a URL with a scheme"},
		{"no repository path", `{"polecat_image_source":"forgejo:3000"}`, "want a repository path after host:port"},
		{"no port", `{"polecat_image_source":"forgejo/bot-registry/gastown-polecat"}`, "want host:port"},
		{"uppercase repository", `{"polecat_image_source":"forgejo:3000/Bot-Registry/gastown-polecat"}`, "want a repository path of lowercase"},
		{"whitespace", `{"polecat_image_source":"forgejo:3000/bot registry/gastown-polecat"}`, "want no whitespace"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tt.body), &cfg); err != nil {
				t.Fatalf("decode %s = %v", tt.body, err)
			}
			err := ValidateDaemonPatrolConfig(&cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateDaemonPatrolConfig() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateDaemonPatrolConfig() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

// A town carries the container compose file only when it was set up as a
// container town, and the answer reads no settings, so it holds when they
// cannot be read. A compose file that cannot be statted for a reason other than
// being absent counts as present: the answer fails toward the container.
func TestMayBeContainerTown(t *testing.T) {
	t.Parallel()
	withCompose := t.TempDir()
	composePath := ContainerComposeFile(withCompose)
	if err := os.MkdirAll(filepath.Dir(composePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A regular file where the town's daemon directory should be makes the
	// stat fail with ENOTDIR, not ErrNotExist.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "daemon"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		town string
		want bool
	}{
		{"compose file present", withCompose, true},
		{"no compose file", t.TempDir(), false},
		{"stat fails for another reason", blocked, true},
	} {
		if got := MayBeContainerTown(tc.town); got != tc.want {
			t.Errorf("%s: MayBeContainerTown = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestContainerKubeconfigFile pins the one definition of the container's
// derived kubeconfig: the compose render writes this path and the daemon's
// container-mode patrol and cache trim read it, each pinned to the same literal
// in its own package.
func TestContainerKubeconfigFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	want := filepath.Join(town, ".runtime", "container", "kubeconfig.yaml")
	if got := ContainerKubeconfigFile(town); got != want {
		t.Errorf("ContainerKubeconfigFile = %q, want %q", got, want)
	}
}

// A spec_dispatch block that sets no max_in_flight runs the code default of
// two slings at once, and a zero or negative value is the default too: the cap
// never reads as unbounded (gt-16pqa).
func TestSpecDispatchInFlightCapDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		json string
		want int
	}{
		{"absent", `{}`, DefaultSpecMaxInFlight},
		{"zero", `{"max_in_flight":0}`, DefaultSpecMaxInFlight},
		{"negative", `{"max_in_flight":-3}`, DefaultSpecMaxInFlight},
		{"one", `{"max_in_flight":1}`, 1},
		{"set", `{"max_in_flight":7}`, 7},
	} {
		var sd SpecDispatchConfig
		if err := json.Unmarshal([]byte(tc.json), &sd); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := sd.InFlightCap(); got != tc.want {
			t.Errorf("%s: InFlightCap = %d, want %d", tc.name, got, tc.want)
		}
	}
	var nilBlock *SpecDispatchConfig
	if got := nilBlock.InFlightCap(); got != DefaultSpecMaxInFlight {
		t.Errorf("nil block: InFlightCap = %d, want the default %d", got, DefaultSpecMaxInFlight)
	}
}

// The story_points block under spec_dispatch decodes its embedder settings,
// survives a rewrite, and an absent block reads as nil so the estimate runs
// without an embedder (gt-5d9k2f.13). A misspelt key is refused, since the
// block decodes strictly.
func TestSpecDispatchStoryPointsBlockRoundTrips(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"spec_dispatch":{"enabled":true,` +
		`"story_points":{"embedder_url":"http://host.docker.internal:11434","embedder_model":"qwen3-embedding:4b-q8_0"}}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	sp := cfg.Patrols.SpecDispatch.StoryPoints
	if sp == nil || sp.EmbedderURL != "http://host.docker.internal:11434" || sp.EmbedderModel != "qwen3-embedding:4b-q8_0" {
		t.Fatalf("story_points decoded as %+v", sp)
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `"story_points":{"embedder_url":"http://host.docker.internal:11434","embedder_model":"qwen3-embedding:4b-q8_0"}`
	if !strings.Contains(string(out), want) {
		t.Errorf("rewrite dropped the story_points block: %s", out)
	}

	var bare DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"spec_dispatch":{"enabled":true}}}`), &bare); err != nil {
		t.Fatalf("decode without story_points: %v", err)
	}
	if bare.Patrols.SpecDispatch.StoryPoints != nil {
		t.Errorf("absent story_points read as %+v, want nil", bare.Patrols.SpecDispatch.StoryPoints)
	}

	var typo DaemonPatrolConfig
	typoBody := `{"patrols":{"spec_dispatch":{"story_points":{"embedder_ulr":"http://x"}}}}`
	if err := DecodeJSONFile("daemon.json", []byte(typoBody), &typo); err == nil {
		t.Error("a misspelt story_points key decoded without an error")
	}
}

// story_points.shadow decodes to the accessor the tick reads: on when set, and
// off when the key is absent or the block is nil (gt-5d9k2f.14).
func TestSpecDispatchStoryPointsShadowDecodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"set on", `{"patrols":{"spec_dispatch":{"story_points":{"shadow":true}}}}`, true},
		{"absent", `{"patrols":{"spec_dispatch":{"story_points":{"embedder_url":"http://x"}}}}`, false},
		{"no block", `{"patrols":{"spec_dispatch":{"enabled":true}}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.body), &cfg); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := cfg.Patrols.SpecDispatch.StoryPointsShadow(); got != tc.want {
				t.Errorf("StoryPointsShadow() = %v, want %v", got, tc.want)
			}
		})
	}
	var nilBlock *SpecDispatchConfig
	if nilBlock.StoryPointsShadow() {
		t.Error("nil spec_dispatch block reads shadow on")
	}
}

// story_points.auto_adopt decodes to the accessor the weekly run reads: on only
// when set true, and a misspelt key is refused by the strict walk (gt-4p24dc).
func TestSpecDispatchStoryPointsAutoAdoptDecodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"set on", `{"patrols":{"spec_dispatch":{"story_points":{"auto_adopt":true}}}}`, true},
		{"set off", `{"patrols":{"spec_dispatch":{"story_points":{"auto_adopt":false}}}}`, false},
		{"absent", `{"patrols":{"spec_dispatch":{"story_points":{"shadow":true}}}}`, false},
		{"no block", `{"patrols":{"spec_dispatch":{"enabled":true}}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.body), &cfg); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := cfg.Patrols.SpecDispatch.StoryPointsAutoAdopt(); got != tc.want {
				t.Errorf("StoryPointsAutoAdopt() = %v, want %v", got, tc.want)
			}
		})
	}
	var typo DaemonPatrolConfig
	typoBody := `{"patrols":{"spec_dispatch":{"story_points":{"auto_adpot":true}}}}`
	if err := DecodeJSONFile("daemon.json", []byte(typoBody), &typo); err == nil {
		t.Error("a misspelt story_points.auto_adopt key decoded without an error")
	}
	var nilBlock *SpecDispatchConfig
	if nilBlock.StoryPointsAutoAdopt() {
		t.Error("nil spec_dispatch block reads auto_adopt on")
	}
}

// story_points.split_over_minutes decodes to the accessor the tick reads; a
// zero or negative value is off, so the route ships disabled (gt-5d9k2f.18).
func TestSpecDispatchStoryPointsSplitOverDecodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want float64
	}{
		{"set", `{"patrols":{"spec_dispatch":{"story_points":{"split_over_minutes":15}}}}`, 15},
		{"fractional", `{"patrols":{"spec_dispatch":{"story_points":{"split_over_minutes":11.5}}}}`, 11.5},
		{"zero", `{"patrols":{"spec_dispatch":{"story_points":{"split_over_minutes":0}}}}`, 0},
		{"negative", `{"patrols":{"spec_dispatch":{"story_points":{"split_over_minutes":-3}}}}`, 0},
		{"absent", `{"patrols":{"spec_dispatch":{"story_points":{"shadow":true}}}}`, 0},
		{"no block", `{"patrols":{"spec_dispatch":{"enabled":true}}}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.body), &cfg); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := cfg.Patrols.SpecDispatch.StoryPointsSplitOver(); got != tc.want {
				t.Errorf("StoryPointsSplitOver() = %v, want %v", got, tc.want)
			}
		})
	}
	var nilBlock *SpecDispatchConfig
	if got := nilBlock.StoryPointsSplitOver(); got != 0 {
		t.Errorf("nil spec_dispatch block reads a trigger of %v, want 0", got)
	}
}

// story_points.lint_over_minutes loads through LoadDaemonPatrolConfig to the
// accessor the size gate reads; a zero or negative value is off, so the gate
// ships disabled (gt-ljb57x).
func TestSpecDispatchStoryPointsLintOverDecodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want float64
	}{
		{"set", `{"patrols":{"spec_dispatch":{"story_points":{"lint_over_minutes":11}}}}`, 11},
		{"fractional", `{"patrols":{"spec_dispatch":{"story_points":{"lint_over_minutes":11.5}}}}`, 11.5},
		{"zero", `{"patrols":{"spec_dispatch":{"story_points":{"lint_over_minutes":0}}}}`, 0},
		{"negative", `{"patrols":{"spec_dispatch":{"story_points":{"lint_over_minutes":-3}}}}`, 0},
		{"unset", `{"patrols":{"spec_dispatch":{"story_points":{"shadow":true}}}}`, 0},
		{"no story_points block", `{"patrols":{"spec_dispatch":{"enabled":true}}}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mayor", "daemon.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("creating mayor dir: %v", err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatalf("writing daemon.json: %v", err)
			}
			cfg, err := LoadDaemonPatrolConfig(path)
			if err != nil {
				t.Fatalf("LoadDaemonPatrolConfig: %v", err)
			}
			if got := cfg.Patrols.SpecDispatch.StoryPointsLintOver(); got != tc.want {
				t.Errorf("StoryPointsLintOver() = %v, want %v", got, tc.want)
			}
		})
	}
	var nilBlock *SpecDispatchConfig
	if got := nilBlock.StoryPointsLintOver(); got != 0 {
		t.Errorf("nil spec_dispatch block reads a trigger of %v, want 0", got)
	}
}

// The jev_scorecard patrol's block decodes its four keys, and a value the
// patrol cannot act on is refused at decode rather than read as a default.
func TestJevScorecardConfigDecodes(t *testing.T) {
	t.Parallel()
	body := `{"patrols":{"jev_scorecard":{"enabled":true,"hour":"03:15",` +
		`"interval":"12h","batteries":["attention","drift"]}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decoding jev_scorecard = %v", err)
	}
	c := cfg.Patrols.JevScorecard
	if c == nil || !c.Enabled || c.Hour != "03:15" || c.IntervalStr != "12h" {
		t.Fatalf("jev_scorecard = %+v, want enabled at 03:15 every 12h", c)
	}
	if got := c.BatteriesValue(); !slices.Equal(got, []string{"attention", "drift"}) {
		t.Errorf("batteries = %v, want [attention drift]", got)
	}
	if minute, err := c.ClockMinute(); err != nil || minute != 3*60+15 {
		t.Errorf("ClockMinute = %d (%v), want 03:15", minute, err)
	}
	if interval, err := c.IntervalDuration(); err != nil || interval != 12*time.Hour {
		t.Errorf("IntervalDuration = %v (%v), want 12h", interval, err)
	}
}

// A block that leaves the settings out runs on the patrol's defaults; an empty
// battery list means the patrol refreshes nothing, not that it scores every
// registered battery.
func TestJevScorecardConfigDefaults(t *testing.T) {
	t.Parallel()
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"jev_scorecard":{"enabled":true}}}`), &cfg); err != nil {
		t.Fatalf("decoding jev_scorecard = %v", err)
	}
	c := cfg.Patrols.JevScorecard
	if minute, err := c.ClockMinute(); err != nil || minute != 4*60+30 {
		t.Errorf("default clock minute = %d (%v), want 04:30", minute, err)
	}
	if interval, err := c.IntervalDuration(); err != nil || interval != JevScorecardDefaultInterval {
		t.Errorf("default interval = %v (%v), want %v", interval, err, JevScorecardDefaultInterval)
	}
	if got := c.BatteriesValue(); len(got) != 0 {
		t.Errorf("default batteries = %v, want none", got)
	}
}

// TestJevScorecardConfigRefusesBadValues names the key for each value the
// patrol cannot act on: a typo must not quietly read as the default.
func TestJevScorecardConfigRefusesBadValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"hour not a clock", `{"hour":"4am"}`, "jev_scorecard.hour"},
		{"interval not a duration", `{"interval":"daily"}`, "jev_scorecard.interval"},
		{"interval zero", `{"interval":"0h"}`, "jev_scorecard.interval"},
		{"interval zero seconds", `{"interval":"0s"}`, "jev_scorecard.interval"},
		{"interval negative", `{"interval":"-1h"}`, "jev_scorecard.interval"},
		{"empty battery name", `{"batteries":[""]}`, "battery name is empty"},
		{"repeated battery", `{"batteries":["attention","attention"]}`, "listed twice"},
		{"unknown key", `{"hours":"04:30"}`, "unknown field"},
	} {
		var cfg DaemonPatrolConfig
		err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"jev_scorecard":`+tc.body+`}}`), &cfg)
		if err == nil {
			t.Errorf("%s: decoded, want an error naming %s", tc.name, tc.want)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want it to name %s", tc.name, err, tc.want)
		}
	}
}

// TestReworkProgramReworkNumbersConfigKey: daemon.patrols.rework_numbers
// carries one switch, an unknown key is refused, and a town that names no block
// leaves the patrol off.
func TestReworkProgramReworkNumbersConfigKey(t *testing.T) {
	t.Parallel()

	var cfg DaemonPatrolConfig
	doc := `{"patrols":{"rework_numbers":{"enabled":true}}}`
	if err := DecodeJSONFile("daemon.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("the block does not decode: %v", err)
	}
	if cfg.Patrols == nil || cfg.Patrols.ReworkNumbers == nil || !cfg.Patrols.ReworkNumbers.Enabled {
		t.Fatalf("decoded %+v, want the block's enabled:true", cfg.Patrols)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{}}`), &absent); err != nil {
		t.Fatalf("an empty patrols block does not decode: %v", err)
	}
	if absent.Patrols != nil && absent.Patrols.ReworkNumbers != nil {
		t.Errorf("an absent rework_numbers block decoded as %+v, want nothing", absent.Patrols.ReworkNumbers)
	}

	var refused DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"rework_numbers":{"enaabled":true}}}`), &refused); err == nil {
		t.Fatal("an unknown key decoded, want a refusal naming it")
	}
}

// TestReworkProgramOmLessonsConfigRefusesWhatThePatrolCannotActOn: the block
// decodes as written, and an interval the pass cannot schedule is an error when
// the document is decoded rather than the default later.
func TestReworkProgramOmLessonsConfigRefusesWhatThePatrolCannotActOn(t *testing.T) {
	t.Parallel()

	var cfg PatrolsConfig
	design := `{"om_lessons": {"enabled": true, "interval": "48h"}}`
	if err := json.Unmarshal([]byte(design), &cfg); err != nil {
		t.Fatalf("the design's block does not decode: %v", err)
	}
	ol := cfg.OmLessons
	if ol == nil || !ol.Enabled || ol.Interval != "48h" {
		t.Fatalf("decoded %+v, want the block as written", ol)
	}

	bad := map[string]string{
		"not an object":                `{"om_lessons": "on"}`,
		"unknown key":                  `{"om_lessons": {"enable": true}}`,
		"not a duration":               `{"om_lessons": {"interval": "every week"}}`,
		"an interval under floor":      `{"om_lessons": {"interval": "30m"}}`,
		"an interval that is a number": `{"om_lessons": {"interval": 168}}`,
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p PatrolsConfig
			if err := json.Unmarshal([]byte(doc), &p); err == nil {
				t.Fatalf("%s decoded without an error: %+v", name, p.OmLessons)
			}
		})
	}
}

// TestReworkProgramOmLessonsInterval: an absent block reads the weekly default,
// a set block reads its own interval, and a value the pass cannot schedule is
// refused with its key named.
func TestReworkProgramOmLessonsInterval(t *testing.T) {
	t.Parallel()
	def, err := time.ParseDuration(OmLessonsDefaultInterval)
	if err != nil {
		t.Fatalf("OmLessonsDefaultInterval %q does not parse: %v", OmLessonsDefaultInterval, err)
	}
	for _, tt := range []struct {
		name      string
		block     *OmLessonsConfig
		wantEvery time.Duration
	}{
		{"no block", nil, def},
		{"an empty block", &OmLessonsConfig{}, def},
		{"a set block", &OmLessonsConfig{Interval: "48h"}, 48 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := tt.block.IntervalDuration()
			if err != nil || every != tt.wantEvery {
				t.Errorf("IntervalDuration = %v, %v; want %v and no error", every, err, tt.wantEvery)
			}
		})
	}
	for _, tt := range []struct{ name, interval string }{
		{"unparseable", "every week"},
		{"zero", "0s"},
		{"negative", "-1h"},
		{"under the floor", "30m"},
	} {
		t.Run("refused: "+tt.name, func(t *testing.T) {
			t.Parallel()
			every, err := (&OmLessonsConfig{Interval: tt.interval}).IntervalDuration()
			if err == nil || every != 0 || !strings.Contains(err.Error(), "patrols.om_lessons.interval") {
				t.Errorf("IntervalDuration(%q) = %v, %v; want a refusal naming the key", tt.interval, every, err)
			}
		})
	}
}

// TestOutboxPollIntervalDuration: the default when unset, the block's own value,
// and a refusal naming the key for a value the poll cannot schedule.
func TestOutboxPollIntervalDuration(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		block *OutboxPollConfig
		want  time.Duration
	}{
		{nil, 10 * time.Minute},
		{&OutboxPollConfig{}, 10 * time.Minute},
		{&OutboxPollConfig{Interval: "1m"}, time.Minute},
		{&OutboxPollConfig{Interval: "48h"}, 48 * time.Hour},
		{&OutboxPollConfig{Interval: "30s"}, 0},
		{&OutboxPollConfig{Interval: "every ten minutes"}, 0},
		{&OutboxPollConfig{Interval: "0s"}, 0},
		{&OutboxPollConfig{Interval: "-5m"}, 0},
	} {
		every, err := tt.block.IntervalDuration()
		if tt.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "patrols.outbox_poll.interval") {
				t.Errorf("IntervalDuration(%+v) = %v, %v; want a refusal naming the key", tt.block, every, err)
			}
		} else if err != nil || every != tt.want {
			t.Errorf("IntervalDuration(%+v) = %v, %v; want %v", tt.block, every, err, tt.want)
		}
	}
}

// TestImagePinDurabilityImagePinLayersConfigKey: daemon.patrols.image_pin_layers
// carries one switch, an unknown key is refused, and a town that names no block
// leaves the patrol off.
func TestImagePinDurabilityImagePinLayersConfigKey(t *testing.T) {
	t.Parallel()

	var cfg DaemonPatrolConfig
	doc := `{"patrols":{"image_pin_layers":{"enabled":true}}}`
	if err := DecodeJSONFile("daemon.json", []byte(doc), &cfg); err != nil {
		t.Fatalf("the block does not decode: %v", err)
	}
	if cfg.Patrols == nil || cfg.Patrols.ImagePinLayers == nil || !cfg.Patrols.ImagePinLayers.Enabled {
		t.Fatalf("decoded %+v, want the block's enabled:true", cfg.Patrols)
	}

	var absent DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{}}`), &absent); err != nil {
		t.Fatalf("an empty patrols block does not decode: %v", err)
	}
	if absent.Patrols != nil && absent.Patrols.ImagePinLayers != nil {
		t.Errorf("an absent image_pin_layers block decoded as %+v, want nothing", absent.Patrols.ImagePinLayers)
	}

	var refused DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(`{"patrols":{"image_pin_layers":{"enaabled":true}}}`), &refused); err == nil {
		t.Fatal("an unknown key decoded, want a refusal naming it")
	}
}

// TestNoBeadAccessOutboxPollConfig: the outbox_poll key fills
// PatrolsConfig.OutboxPoll, which is what IsPatrolEnabled reads, and a patrols
// block that does not name it leaves the field nil so the patrol stays off
// (gt-0hkj0c, gt-pju7xi).
func TestNoBeadAccessOutboxPollConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		doc  string
		want *bool
	}{
		{"the patrols block names outbox_poll", `{"patrols":{"outbox_poll":{"enabled":true}}}`, boolPtr(true)},
		{"the outbox_poll block sets an interval", `{"patrols":{"outbox_poll":{"enabled":true,"interval":"5m"}}}`, boolPtr(true)},
		{"the patrols block omits outbox_poll", `{"patrols":{}}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.doc), &cfg); err != nil {
				t.Fatalf("%s does not decode: %v", tc.doc, err)
			}
			if cfg.Patrols == nil {
				t.Fatalf("%s decoded Patrols nil", tc.doc)
			}
			if tc.want == nil {
				if cfg.Patrols.OutboxPoll != nil {
					t.Errorf("an omitted outbox_poll decoded as %+v, want nil", cfg.Patrols.OutboxPoll)
				}
				return
			}
			if cfg.Patrols.OutboxPoll == nil || cfg.Patrols.OutboxPoll.Enabled != *tc.want {
				t.Errorf("outbox_poll decoded as %+v, want enabled:%v", cfg.Patrols.OutboxPoll, *tc.want)
			}
		})
	}
}

// TestClusterDriftSetting: patrols.cluster_drift.enabled fills
// PatrolsConfig.ClusterDrift, and ClusterDriftEnabled answers false for a nil
// receiver, an absent block, an unset enabled and enabled:false, so the patrol
// is off unless a town names it (gt-be6pep).
func TestClusterDriftSetting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		doc  string
		want bool
	}{
		{"enabled true", `{"patrols":{"cluster_drift":{"enabled":true}}}`, true},
		{"enabled false", `{"patrols":{"cluster_drift":{"enabled":false}}}`, false},
		{"enabled unset", `{"patrols":{"cluster_drift":{}}}`, false},
		{"no cluster_drift block", `{"patrols":{"handler":{"enabled":true}}}`, false},
		{"no patrols block", `{}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.doc), &cfg); err != nil {
				t.Fatalf("%s does not decode: %v", tc.doc, err)
			}
			if got := cfg.Patrols.ClusterDriftEnabled(); got != tc.want {
				t.Errorf("ClusterDriftEnabled() = %v for %s, want %v", got, tc.doc, tc.want)
			}
		})
	}

	t.Run("nil receiver", func(t *testing.T) {
		t.Parallel()
		var none *PatrolsConfig
		if none.ClusterDriftEnabled() {
			t.Error("a nil PatrolsConfig reports the patrol on, want off")
		}
	})
}

// TestClusterDriftSettingRefusesBadBlocks: the cluster_drift block decodes
// strictly, so an operator who writes a non-boolean enabled or misspells a key
// gets a decode error rather than a patrol silently read as off (gt-g6q05l).
func TestClusterDriftSettingRefusesBadBlocks(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		doc  string
	}{
		{"non-boolean enabled", `{"patrols":{"cluster_drift":{"enabled":"yes"}}}`},
		{"unknown key", `{"patrols":{"cluster_drift":{"enaabled":true}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var cfg DaemonPatrolConfig
			if err := DecodeJSONFile("daemon.json", []byte(tc.doc), &cfg); err == nil {
				t.Errorf("%s decoded, want a refusal", tc.doc)
			}
		})
	}
}

// TestClusterDriftSettingRoundTripsWithoutTheKey: a daemon config that names no
// cluster_drift block rewrites without gaining one, so a daemon rewrite leaves
// an operator's file alone (gt-g6q05l).
func TestClusterDriftSettingRoundTripsWithoutTheKey(t *testing.T) {
	t.Parallel()

	body := `{"patrols":{"spec_dispatch":{"enabled":true}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(out), "cluster_drift") {
		t.Errorf("a rewrite gained a cluster_drift key: %s", out)
	}
	if !strings.Contains(string(out), `"spec_dispatch":{"enabled":true}`) {
		t.Errorf("a rewrite dropped the neighbouring block: %s", out)
	}
}

// TestJevScrubDefaultsOn: a battery scrubs unless its config says false. An
// absent key scrubs, and a false survives a marshal and decode, so a rewrite
// keeps the operator's choice.
func TestJevScrubDefaultsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		scrub *bool
		want  bool
	}{
		{name: "absent, scrubs", want: true},
		{name: "true, scrubs", scrub: boolPtr(true), want: true},
		{name: "false, does not scrub", scrub: boolPtr(false), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := (JevScrub{Scrub: tt.scrub}).ScrubEnabled(); got != tt.want {
				t.Errorf("ScrubEnabled() = %v, want %v", got, tt.want)
			}
			out, err := json.Marshal(JevScrub{Scrub: tt.scrub})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var back JevScrub
			if err := json.Unmarshal(out, &back); err != nil {
				t.Fatalf("decode %s: %v", out, err)
			}
			if got := back.ScrubEnabled(); got != tt.want {
				t.Errorf("after a rewrite %s, ScrubEnabled() = %v, want %v", out, got, tt.want)
			}
		})
	}
}
