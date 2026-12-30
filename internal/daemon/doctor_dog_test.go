package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/tmuxsweep"
)

// TestOnDoctorDogTick pins the tick's patrol gate: with doctor_dog off it runs
// no sweep part and no doctor check; with it on, both run. A stale PID file in
// the scratch town is one of the sweep's parts, so it survives only when off.
func TestOnDoctorDogTick(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("patrol on=%t", on), func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			d := newPollutionDaemon(t, &buf)
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{DoctorDog: &DoctorDogConfig{Enabled: on}}}
			pidFile := filepath.Join(d.config.TownRoot, ".runtime", "pids", "stale.pid")
			if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
				t.Fatal(err)
			}
			// "garbage" is no process record, so the PID sweep removes it.
			if err := os.WriteFile(pidFile, []byte("garbage"), 0o600); err != nil {
				t.Fatal(err)
			}
			ran := map[string]int{}
			d.seams.orphanReap = func() { ran["orphan"]++ }
			d.seams.imposterSweep = func(string) { ran["imposter"]++ }
			d.seams.testSocketSweep = func() (tmuxsweep.Report, error) { ran["sockets"]++; return tmuxsweep.Report{}, nil }
			d.doctorDogProbesFn = func() doctorProbes { ran["doctor"]++; return healthyDoctorProbes() }

			d.onDoctorDogTick()

			for _, part := range []string{"orphan", "imposter", "sockets", "doctor"} {
				if (ran[part] == 1) != on {
					t.Errorf("%s ran %d time(s) with patrol on=%t", part, ran[part], on)
				}
			}
			if _, err := os.Stat(pidFile); (err == nil) == on {
				t.Errorf("PID file present after the tick = %t, want %t", err == nil, !on)
			}
		})
	}
}

func TestDoctorDogInterval(t *testing.T) {
	t.Parallel()
	// Default interval
	if got := doctorDogInterval(nil); got != defaultDoctorDogInterval {
		t.Errorf("expected default interval %v, got %v", defaultDoctorDogInterval, got)
	}

	// Custom interval
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			DoctorDog: &DoctorDogConfig{
				Enabled:     true,
				IntervalStr: "10m",
			},
		},
	}
	if got := doctorDogInterval(config); got != 10*time.Minute {
		t.Errorf("expected 10m interval, got %v", got)
	}

	// Invalid interval falls back to default
	config.Patrols.DoctorDog.IntervalStr = "invalid"
	if got := doctorDogInterval(config); got != defaultDoctorDogInterval {
		t.Errorf("expected default interval for invalid config, got %v", got)
	}
}

func TestDoctorDogDatabases(t *testing.T) {
	t.Parallel()
	// Default databases
	dbs := doctorDogDatabases(nil)
	if len(dbs) != 3 {
		t.Errorf("expected 3 default databases, got %d", len(dbs))
	}

	// Custom databases
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			DoctorDog: &DoctorDogConfig{
				Enabled:   true,
				Databases: []string{"hq", "beads"},
			},
		},
	}
	dbs = doctorDogDatabases(config)
	if len(dbs) != 2 {
		t.Errorf("expected 2 custom databases, got %d", len(dbs))
	}
}

func TestIsPatrolEnabled_DoctorDog(t *testing.T) {
	t.Parallel()
	// Nil config: disabled (opt-in patrol)
	if IsPatrolEnabled(nil, "doctor_dog") {
		t.Error("expected doctor_dog to be disabled with nil config")
	}

	// Empty patrols: disabled
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{},
	}
	if IsPatrolEnabled(config, "doctor_dog") {
		t.Error("expected doctor_dog to be disabled by default")
	}

	// Explicitly enabled
	config.Patrols.DoctorDog = &DoctorDogConfig{Enabled: true}
	if !IsPatrolEnabled(config, "doctor_dog") {
		t.Error("expected doctor_dog to be enabled when configured")
	}

	// Explicitly disabled
	config.Patrols.DoctorDog = &DoctorDogConfig{Enabled: false}
	if IsPatrolEnabled(config, "doctor_dog") {
		t.Error("expected doctor_dog to be disabled when explicitly disabled")
	}
}

func TestDoctorDogDefaultThresholds(t *testing.T) {
	t.Parallel()
	// Verify default thresholds are sane
	if defaultDoctorDogLatencyAlertMs <= 0 {
		t.Error("latency alert threshold must be positive")
	}
	if defaultDoctorDogOrphanAlertCount <= 0 {
		t.Error("orphan alert count must be positive")
	}
	if defaultDoctorDogBackupStaleSeconds <= 0 {
		t.Error("backup stale threshold must be positive")
	}

	// Verify defaults match spec: latency > 5s, orphans > 20, backup > 1hr
	if defaultDoctorDogLatencyAlertMs != 5000.0 {
		t.Errorf("expected latency alert at 5000ms, got %.0f", defaultDoctorDogLatencyAlertMs)
	}
	if defaultDoctorDogOrphanAlertCount != 20 {
		t.Errorf("expected orphan alert at 20, got %d", defaultDoctorDogOrphanAlertCount)
	}
	if defaultDoctorDogBackupStaleSeconds != 36*3600.0 {
		t.Errorf("expected backup stale at 36h (nightly backup), got %.0fs", defaultDoctorDogBackupStaleSeconds)
	}
}

func TestDoctorDogThresholds(t *testing.T) {
	t.Parallel()
	// Nil config returns defaults
	lat, orphan, backup := doctorDogThresholds(nil)
	if lat != defaultDoctorDogLatencyAlertMs {
		t.Errorf("expected default latency %.0f, got %.0f", defaultDoctorDogLatencyAlertMs, lat)
	}
	if orphan != defaultDoctorDogOrphanAlertCount {
		t.Errorf("expected default orphan %d, got %d", defaultDoctorDogOrphanAlertCount, orphan)
	}
	if backup != defaultDoctorDogBackupStaleSeconds {
		t.Errorf("expected default backup %.0f, got %.0f", defaultDoctorDogBackupStaleSeconds, backup)
	}

	// Custom config overrides
	config := &DaemonPatrolConfig{
		Patrols: &PatrolsConfig{
			DoctorDog: &DoctorDogConfig{
				Enabled:            true,
				LatencyAlertMs:     3000.0,
				OrphanAlertCount:   10,
				BackupStaleSeconds: 1800.0,
			},
		},
	}
	lat, orphan, backup = doctorDogThresholds(config)
	if lat != 3000.0 {
		t.Errorf("expected custom latency 3000, got %.0f", lat)
	}
	if orphan != 10 {
		t.Errorf("expected custom orphan 10, got %d", orphan)
	}
	if backup != 1800.0 {
		t.Errorf("expected custom backup 1800, got %.0f", backup)
	}

	// Partial override: only latency, rest use defaults
	config.Patrols.DoctorDog = &DoctorDogConfig{
		Enabled:        true,
		LatencyAlertMs: 2000.0,
	}
	lat, orphan, backup = doctorDogThresholds(config)
	if lat != 2000.0 {
		t.Errorf("expected custom latency 2000, got %.0f", lat)
	}
	if orphan != defaultDoctorDogOrphanAlertCount {
		t.Errorf("expected default orphan, got %d", orphan)
	}
	if backup != defaultDoctorDogBackupStaleSeconds {
		t.Errorf("expected default backup, got %.0f", backup)
	}
}

func TestDoctorDogConfigBackwardsCompat(t *testing.T) {
	t.Parallel()
	// Verify that configs with the old max_db_count field can still be parsed
	// (JSON decoder ignores unknown fields by default).
	jsonData := `{"enabled": true, "interval": "3m", "max_db_count": 10}`

	var config DoctorDogConfig
	if err := json.Unmarshal([]byte(jsonData), &config); err != nil {
		t.Fatalf("failed to unmarshal config with old max_db_count field: %v", err)
	}

	if !config.Enabled {
		t.Error("expected enabled=true")
	}
	if config.IntervalStr != "3m" {
		t.Errorf("expected interval=3m, got %s", config.IntervalStr)
	}
}

func TestDoctorDogConfigThresholdFields(t *testing.T) {
	t.Parallel()
	// Verify new threshold fields parse from JSON correctly
	jsonData := `{"enabled": true, "latency_alert_ms": 3000, "orphan_alert_count": 15, "backup_stale_seconds": 1800}`

	var config DoctorDogConfig
	if err := json.Unmarshal([]byte(jsonData), &config); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if config.LatencyAlertMs != 3000.0 {
		t.Errorf("expected latency_alert_ms=3000, got %.0f", config.LatencyAlertMs)
	}
	if config.OrphanAlertCount != 15 {
		t.Errorf("expected orphan_alert_count=15, got %d", config.OrphanAlertCount)
	}
	if config.BackupStaleSeconds != 1800.0 {
		t.Errorf("expected backup_stale_seconds=1800, got %.0f", config.BackupStaleSeconds)
	}
}

// healthyDoctorProbes answers every doctor_dog check with a healthy value.
func healthyDoctorProbes() doctorProbes {
	return doctorProbes{
		latency:   func() (time.Duration, error) { return 20 * time.Millisecond, nil },
		conns:     func() (int, int, error) { return 12, 1000, nil },
		databases: func() ([]string, error) { return []string{"hq", "gt"}, nil },
		orphans:   func() (int, error) { return 0, nil },
		backupAge: func(string) (time.Duration, bool, error) { return 10 * time.Minute, true, nil },
		reap:      func() (slot.ReapReport, error) { return slot.ReapReport{}, nil },
	}
}

func defaultDoctorLimits() doctorLimits {
	return doctorLimits{latency: 5 * time.Second, orphans: 20, backupStale: time.Hour}
}

// The all-clear case is the one the precheck exists for: no finding means no
// molecule and no agent session (claude-l5w).
func TestDoctorDogFindings_AllClear(t *testing.T) {
	t.Parallel()
	r := doctorDogFindings(healthyDoctorProbes(), defaultDoctorLimits())
	if len(r.findings) != 0 {
		t.Fatalf("healthy probes produced findings: %v", r.findings)
	}
	if r.latency != 20*time.Millisecond || r.conns != 12 || r.connMax != 1000 {
		t.Errorf("report values not carried: %+v", r)
	}
}

func TestDoctorDogFindings_EachCheckTrips(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		mut  func(*doctorProbes)
		want string
	}{
		{"unreachable", func(p *doctorProbes) {
			p.latency = func() (time.Duration, error) { return 0, errors.New("connection refused") }
		}, "unreachable"},
		{"slow", func(p *doctorProbes) {
			p.latency = func() (time.Duration, error) { return 6 * time.Second, nil }
		}, "latency"},
		{"connections", func(p *doctorProbes) {
			p.conns = func() (int, int, error) { return 850, 1000, nil }
		}, "connections"},
		{"orphans", func(p *doctorProbes) {
			p.orphans = func() (int, error) { return 21, nil }
		}, "orphan"},
		{"stale backup", func(p *doctorProbes) {
			p.backupAge = func(db string) (time.Duration, bool, error) {
				if db == "gt" {
					return 3 * time.Hour, true, nil
				}
				return time.Minute, true, nil
			}
		}, "backup gt"},
		{"reap removal failed", func(p *doctorProbes) {
			p.reap = func() (slot.ReapReport, error) {
				return slot.ReapReport{Failed: []string{"gt-gate-1: permission denied"}}, nil
			}
		}, "reap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := healthyDoctorProbes()
			tc.mut(&p)
			r := doctorDogFindings(p, defaultDoctorLimits())
			if len(r.findings) != 1 || !strings.Contains(r.findings[0], tc.want) {
				t.Fatalf("want one finding containing %q, got %v", tc.want, r.findings)
			}
		})
	}
}

// Old nightly backups hold databases the server no longer serves. Judging
// those stale would pour a molecule on every run forever.
func TestDoctorDogFindings_BackupOnlyForServedDatabases(t *testing.T) {
	t.Parallel()
	p := healthyDoctorProbes()
	var asked []string
	p.backupAge = func(db string) (time.Duration, bool, error) {
		asked = append(asked, db)
		return time.Minute, true, nil
	}
	doctorDogFindings(p, defaultDoctorLimits())
	if strings.Join(asked, ",") != "hq,gt" {
		t.Errorf("backup ages checked for %v, want exactly the served databases [hq gt]", asked)
	}

	// A served database with no backup yet is not a finding: it may predate
	// its first night, which is not an outage.
	p.backupAge = func(string) (time.Duration, bool, error) { return 0, false, nil }
	if r := doctorDogFindings(p, defaultDoctorLimits()); len(r.findings) != 0 {
		t.Errorf("missing backup dirs produced findings: %v", r.findings)
	}
}

// An unreachable server makes every server-side check meaningless; report the
// outage alone rather than a pile of consequential failures.
func TestDoctorDogFindings_UnreachableSkipsServerChecks(t *testing.T) {
	t.Parallel()
	p := healthyDoctorProbes()
	p.latency = func() (time.Duration, error) { return 0, errors.New("dial tcp: connection refused") }
	p.conns = func() (int, int, error) { t.Error("conns probed on an unreachable server"); return 0, 0, nil }
	p.databases = func() ([]string, error) { t.Error("databases probed on an unreachable server"); return nil, nil }
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 1 {
		t.Errorf("want only the unreachable finding, got %v", r.findings)
	}
}

// A server-side probe that errors must not serialize as all clear (om review).
func TestDoctorDogFindings_ProbeErrorIsAFinding(t *testing.T) {
	t.Parallel()
	boom := errors.New("i/o timeout")
	cases := map[string]func(*doctorProbes){
		"conns":     func(p *doctorProbes) { p.conns = func() (int, int, error) { return 0, 0, boom } },
		"orphans":   func(p *doctorProbes) { p.orphans = func() (int, error) { return 0, boom } },
		"databases": func(p *doctorProbes) { p.databases = func() ([]string, error) { return nil, boom } },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			p := healthyDoctorProbes()
			mut(&p)
			r := doctorDogFindings(p, defaultDoctorLimits())
			if len(r.findings) != 1 || !strings.Contains(r.findings[0], "unavailable") {
				t.Errorf("want one 'unavailable' finding, got %v", r.findings)
			}
		})
	}
}

// A docker that cannot be listed (not installed, Docker Desktop stopped) is
// nothing an agent can fix from a dog session; it is logged, not poured. A
// removal that failed on a container classified as debris is.
func TestDoctorDogFindings_ReapListingErrorIsANoteNotAFinding(t *testing.T) {
	t.Parallel()
	p := healthyDoctorProbes()
	p.reap = func() (slot.ReapReport, error) {
		return slot.ReapReport{}, errors.New("listing gate containers: exec: \"docker\": executable file not found")
	}
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 0 {
		t.Errorf("docker listing error produced findings: %v", r.findings)
	}
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "docker") {
		t.Errorf("docker listing error not noted: %v", r.notes)
	}

	p.reap = func() (slot.ReapReport, error) {
		return slot.ReapReport{Removed: []string{"gt-gate-7 (3h)"}}, nil
	}
	r = doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 0 || len(r.notes) != 1 || !strings.Contains(r.notes[0], "gt-gate-7") {
		t.Errorf("successful reap should be a note: findings=%v notes=%v", r.findings, r.notes)
	}
}

// TestDoctorDogReapEngineAbsentIsOneSkipNote: with the engine socket absent the
// reap step is skipped with one note and the cycle has no finding; an engine
// error that is not the engine's absence is a finding (gt-1saf37).
func TestDoctorDogReapEngineAbsentIsOneSkipNote(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{
		`listing gate containers: exec: "docker": executable file not found in $PATH`,
		"listing gate containers: Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?",
		"listing gate containers: dial unix /var/run/docker.sock: connect: no such file or directory",
	} {
		p := healthyDoctorProbes()
		p.reap = func() (slot.ReapReport, error) { return slot.ReapReport{}, errors.New(absent) }
		r := doctorDogFindings(p, defaultDoctorLimits())
		if len(r.findings) != 0 {
			t.Errorf("%q: findings = %v, want none", absent, r.findings)
		}
		if len(r.notes) != 1 || !strings.Contains(r.notes[0], "slot reap skipped") {
			t.Errorf("%q: notes = %v, want one skip note", absent, r.notes)
		}
	}

	p := healthyDoctorProbes()
	p.reap = func() (slot.ReapReport, error) {
		return slot.ReapReport{}, errors.New("listing gate containers: permission denied while trying to connect to the Docker daemon API")
	}
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 1 || !strings.Contains(r.findings[0], "slot reap failed") {
		t.Errorf("another engine error: findings = %v, want one finding", r.findings)
	}
}

// A backup probe that errors is a finding, as every other failed probe is: an
// unreadable backup root must not read as a database with nothing to judge.
func TestDoctorDogFindings_BackupProbeErrorIsFinding(t *testing.T) {
	t.Parallel()
	p := healthyDoctorProbes()
	p.backupAge = func(string) (time.Duration, bool, error) {
		return 0, false, errors.New("permission denied")
	}
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 1 {
		t.Fatalf("want one finding for the shared failure, got %v", r.findings)
	}
	for _, s := range []string{"backup hq, gt", "unavailable", "permission denied"} {
		if !strings.Contains(r.findings[0], s) {
			t.Errorf("finding %q does not say %q", r.findings[0], s)
		}
	}
}

// Failures that differ per database stay separate findings: only identical
// errors (an unreadable backup root) collapse into one.
func TestDoctorDogFindings_DistinctBackupErrorsStaySeparate(t *testing.T) {
	t.Parallel()
	p := healthyDoctorProbes()
	p.backupAge = func(db string) (time.Duration, bool, error) {
		return 0, false, errors.New("cannot read " + db)
	}
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 2 {
		t.Fatalf("want one finding per distinct error, got %v", r.findings)
	}
	for i, db := range []string{"hq", "gt"} {
		if !strings.Contains(r.findings[i], "backup "+db+" unavailable: cannot read "+db) {
			t.Errorf("finding %d = %q", i, r.findings[i])
		}
	}
}

// A town whose Dolt runs in a container must never have that container reaped
// by name: the doctor's probe protects it (gt-90ph2).
func TestDoctorDogReapProtectsExternalContainer(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeExternalContainerTown(t, townRoot, 3307, "gt-dolt")

	var calls []slot.ReapOptions
	p := doctorDogProbes(townRoot, func(_ string, opts slot.ReapOptions) (slot.ReapReport, error) {
		calls = append(calls, opts)
		return slot.ReapReport{}, nil
	})
	if _, err := p.reap(); err != nil {
		t.Fatalf("reap probe: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("reap called %d times, want 1", len(calls))
	}
	if got := calls[0].Protected; len(got) != 1 || got[0] != "gt-dolt" {
		t.Errorf("reap Protected = %q, want [gt-dolt]", got)
	}
}

// A town with no dolt.external_container protects nothing, and its reap still
// runs: the host-process server has no container for the reaper to remove.
func TestDoctorDogReapProtectsNothingWithoutSetting(t *testing.T) {
	t.Parallel()
	var calls []slot.ReapOptions
	p := doctorDogProbes(t.TempDir(), func(_ string, opts slot.ReapOptions) (slot.ReapReport, error) {
		calls = append(calls, opts)
		return slot.ReapReport{}, nil
	})
	if _, err := p.reap(); err != nil {
		t.Fatalf("reap probe: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("reap called %d times, want 1", len(calls))
	}
	if got := calls[0].Protected; len(got) != 0 {
		t.Errorf("reap Protected = %q, want empty", got)
	}
}

// A dolt.external_container that does not parse must not read as "no
// container", and must not pass a clean cycle: the cycle reaps nothing and
// files a finding naming the setting, so the pour gate sees it.
func TestDoctorDogReapProtectUnparsableSettingSkipsReap(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeExternalContainerTown(t, townRoot, 3307, "-v")

	p := healthyDoctorProbes()
	p.reap = doctorDogProbes(townRoot, func(string, slot.ReapOptions) (slot.ReapReport, error) {
		t.Error("reap ran on an unparsable dolt.external_container")
		return slot.ReapReport{}, nil
	}).reap
	r := doctorDogFindings(p, defaultDoctorLimits())
	if len(r.findings) != 1 || !strings.Contains(r.findings[0], "slot reap skipped") ||
		!strings.Contains(r.findings[0], "dolt.external_container") {
		t.Fatalf("findings = %v, want one slot reap skipped finding naming dolt.external_container", r.findings)
	}
}

// The daemon's container has no engine by design, so an engine-absent reap
// logs no skip note there; outside it the one note stays (gt-o5rg9c).
func TestRunDoctorDogEngineAbsentNoteFollowsContainerMode(t *testing.T) {
	t.Parallel()
	for _, inContainer := range []bool{false, true} {
		t.Run(fmt.Sprintf("containerMode=%t", inContainer), func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			d := newPollutionDaemon(t, &buf)
			d.containerMode = inContainer
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{DoctorDog: &DoctorDogConfig{Enabled: true}}}
			d.doctorDogProbesFn = func() doctorProbes {
				p := healthyDoctorProbes()
				p.reap = func() (slot.ReapReport, error) {
					return slot.ReapReport{}, errors.New(`exec: "docker": executable file not found in $PATH`)
				}
				return p
			}
			d.runDoctorDog()
			want := 1
			if inContainer {
				want = 0
			}
			if got := strings.Count(buf.String(), "slot reap"); got != want {
				t.Errorf("%d slot reap line(s) logged, want %d:\n%s", got, want, buf.String())
			}
		})
	}
}

// In the container only the engine's absence is expected: any other reap error,
// and a bad dolt.external_container, stays a finding (gt-o5rg9c).
func TestDoctorDogReapOtherErrorIsFindingInContainer(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeExternalContainerTown(t, townRoot, 3307, "-v")
	lim := defaultDoctorLimits()
	lim.inContainer = true
	for _, reap := range []func() (slot.ReapReport, error){
		func() (slot.ReapReport, error) {
			return slot.ReapReport{}, errors.New("listing gate containers: permission denied while trying to connect to the Docker daemon API")
		},
		doctorDogProbes(townRoot, func(string, slot.ReapOptions) (slot.ReapReport, error) {
			t.Error("reap ran on an unparsable dolt.external_container")
			return slot.ReapReport{}, nil
		}).reap,
	} {
		p := healthyDoctorProbes()
		p.reap = reap
		r := doctorDogFindings(p, lim)
		if len(r.findings) != 1 || !strings.Contains(r.findings[0], "slot reap") || len(r.notes) != 0 {
			t.Errorf("findings = %v, notes = %v; want one slot reap finding and no note", r.findings, r.notes)
		}
	}
}
