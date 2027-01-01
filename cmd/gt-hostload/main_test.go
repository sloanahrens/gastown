package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

// noDial answers every dial at once, so these tests never reach the network.
func noDial(time.Duration, string) (time.Duration, error) { return 0, nil }

// at is the fixed reading time; UTC keeps the day file's name and the line's
// stamp in step.
var at = time.Date(2026, 11, 20, 16, 24, 0, 0, time.UTC)

// sampler answers the sampler's reads from its fields; fail names the one step
// whose read returns an error instead, so one test drives one refusal.
type sampler struct {
	load, ncpu, top, ps, busy string
	fail                      string
	net                       string
}

func (s *sampler) read(_ time.Duration, name string, args ...string) (string, error) {
	step, text := name, ""
	switch name {
	case "sysctl":
		if args[1] == "hw.ncpu" {
			step, text = "hw.ncpu", s.ncpu
		} else {
			step, text = "vm.loadavg", s.load
		}
	case "top":
		text = s.top
	case "ps":
		if args[1] == "pcpu=,comm=" {
			step, text = "ps busy", s.busy
		} else {
			text = s.ps
		}
	case "netstat":
		text = s.net
	}
	if step == s.fail {
		return "", errors.New("read failed")
	}
	return text, nil
}

// netstatSample is `netstat -an -p tcp`: SYN_SENT rows to 10.0.0.2.443 (two)
// and 203.0.113.9.80 (one), and an ESTABLISHED row the count skips.
const netstatSample = `Proto Recv-Q Send-Q  Local Address          Foreign Address        (state)
tcp4       0      0  192.168.1.5.52001      10.0.0.2.443           SYN_SENT
tcp4       0      0  192.168.1.5.52002      10.0.0.2.443           SYN_SENT
tcp6       0      0  2001:db8::5.52003      203.0.113.9.80         SYN_SENT
tcp4       0      0  192.168.1.5.52004      10.0.0.2.443           ESTABLISHED
`

// busySample is `ps -axo pcpu=,comm=`: two mds processes that add to 25.0, a
// command whose base name has a space, and a tiny share that prints 0.00.
const busySample = `  20.0 /usr/sbin/mds
   5.0 /usr/sbin/mds
   3.0 /Applications/Helper App/Tool Name
   0.3 /usr/sbin/tiny
`

// full answers every read a run makes with the samples; fail names the one step whose read fails instead.
func full(fail string) *sampler {
	return &sampler{
		load: "{ 21.53 22.70 21.14 }\n",
		ncpu: "24\n",
		top:  topReadSample,
		ps:   procsSample,
		busy: busySample,
		net:  netstatSample,
		fail: fail,
	}
}

// TestSysctlRefusesACommandThatCannotStart covers the exec error return: a
// path that cannot exist fails before any process starts.
func TestSysctlRefusesACommandThatCannotStart(t *testing.T) {
	t.Parallel()
	if out, err := sysctl(5*time.Second, "/nonexistent-gt-hostload-sysctl", "-n", "vm.loadavg"); err == nil || out != "" {
		t.Errorf("sysctl = %q, %v: want an error and no output", out, err)
	}
}

// TestHostLoadRunWritesBothLines: a full run writes the load line and the CPU line, and prints nothing.
func TestHostLoadRunWritesBothLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, noDial); code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, stderr %q: want 0 and nothing", code, stderr.String())
	}
	load, err := os.ReadFile(filepath.Join(dir, "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z load1=21.53 load5=22.70 load15=21.14 ncpu=24\n"; err != nil || string(load) != want {
		t.Errorf("load file = %q, %v: want %q", load, err, want)
	}
	cpu, err := os.ReadFile(filepath.Join(dir, "cpu", "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z idle=6.68 mem_used=135291469824 mem_compressor=42949672960 sbx_cpu_s=- control_cpu_s=- docker_cpu_s=- scanner_cpu_s=125.25\n"; err != nil || string(cpu) != want {
		t.Errorf("cpu file = %q, %v: want %q", cpu, err, want)
	}
}

// checkLoudFailure pins a failed read: 1, the step in one stderr line, no file.
func checkLoudFailure(t *testing.T, step string) {
	t.Helper()
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full(step).read, noDial); code != 1 {
		t.Errorf("run = %d, want 1", code)
	}
	if want := "gt-hostload: " + step + ": "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("dir = %v, %v: want empty, so no day file", entries, err)
	}
}

// TestHostLoadRunFailsLoudOnLoad: a failing vm.loadavg read returns 1, names the step, writes no file.
func TestHostLoadRunFailsLoudOnLoad(t *testing.T) {
	t.Parallel()
	checkLoudFailure(t, "vm.loadavg")
}

// TestHostLoadRunFailsLoudOnNcpu: a failing hw.ncpu read after a good load read returns 1, names the step, writes no file.
func TestHostLoadRunFailsLoudOnNcpu(t *testing.T) {
	t.Parallel()
	checkLoudFailure(t, "hw.ncpu")
}

// TestHostLoadRunCPUErrorStillWritesBothLines: a failing top read still writes
// both lines, returns 1, and names the step once.
func TestHostLoadRunCPUErrorStillWritesBothLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := full("top")
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, s.read, noDial); code != 1 {
		t.Fatalf("run = %d, want 1", code)
	}
	if want := "gt-hostload: top: read failed\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	load, err := os.ReadFile(filepath.Join(dir, "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z load1=21.53 load5=22.70 load15=21.14 ncpu=24\n"; err != nil || string(load) != want {
		t.Errorf("load file = %q, %v: want %q", load, err, want)
	}
	cpu, err := os.ReadFile(filepath.Join(dir, "cpu", "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z idle=- mem_used=- mem_compressor=- sbx_cpu_s=- control_cpu_s=- docker_cpu_s=- scanner_cpu_s=125.25\n"; err != nil || string(cpu) != want {
		t.Errorf("cpu file = %q, %v: want %q", cpu, err, want)
	}
}

// TestHostLoadRunRefusesCPUAppend: a cpu path that cannot become a directory names the step and returns 1.
func TestHostLoadRunRefusesCPUAppend(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cpu"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, noDial); code != 1 {
		t.Fatalf("run = %d, want 1", code)
	}
	if want := "gt-hostload: cpu append: "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
	}
}

// TestHostLoadRunRefuses: each failing step names itself in one stderr line,
// returns 1, and leaves no day file behind.
func TestHostLoadRunRefuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	badLoad := full("")
	badLoad.load = "nonsense"
	badNcpu := full("")
	badNcpu.ncpu = "many"
	for _, c := range []struct {
		step string
		args []string
		read func(time.Duration, string, ...string) (string, error)
	}{
		{"flags", []string{"--nope"}, full("").read},
		{"vm.loadavg", []string{"--dir", dir}, full("vm.loadavg").read},
		{"vm.loadavg", []string{"--dir", dir}, badLoad.read},
		{"hw.ncpu", []string{"--dir", dir}, full("hw.ncpu").read},
		{"hw.ncpu", []string{"--dir", dir}, badNcpu.read},
		{"append", []string{"--dir", file}, full("").read},
	} {
		var stderr bytes.Buffer
		if code := run(c.args, &stderr, func() time.Time { return at }, c.read, noDial); code != 1 {
			t.Errorf("%s: run = %d, want 1", c.step, code)
		}
		if want := "gt-hostload: " + c.step + ": "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
			t.Errorf("%s: stderr = %q, want one line starting %q", c.step, stderr.String(), want)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("dir = %v, %v: want only a-file, so no partial day file", entries, err)
	}
}

// TestHostLoadHalfOpen: a full run appends the half-open line to halfopen/.
// Each refusal returns 1 with one line naming its step and keeps the load and
// CPU lines.
func TestHostLoadHalfOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, noDial); code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, stderr %q: want 0 and nothing", code, stderr.String())
	}
	half, err := os.ReadFile(filepath.Join(dir, "halfopen", "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z half_open=3 dests=10.0.0.2.443*2,203.0.113.9.80*1\n"; err != nil || string(half) != want {
		t.Errorf("halfopen file = %q, %v: want %q", half, err, want)
	}
	noHeader := full("")
	noHeader.net = "tcp4 0 0 192.168.1.5.52001 10.0.0.2.443 SYN_SENT\n"
	for _, c := range []struct {
		name, step string
		read       func(time.Duration, string, ...string) (string, error)
		blockDir   bool
	}{
		{"failed netstat read", "netstat", full("netstat").read, false},
		{"netstat text without a Proto header", "netstat", noHeader.read, false},
		{"halfopen path is a file", "halfopen append", full("").read, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if c.blockDir {
				if err := os.WriteFile(filepath.Join(dir, "halfopen"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, c.read, noDial); code != 1 {
				t.Errorf("run = %d, want 1", code)
			}
			if want := "gt-hostload: " + c.step + ": "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
				t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
			}
			load, err := os.ReadFile(filepath.Join(dir, "2026-11-20.log"))
			if want := "2026-11-20T16:24:00Z load1=21.53 load5=22.70 load15=21.14 ncpu=24\n"; err != nil || string(load) != want {
				t.Errorf("load file = %q, %v: want %q", load, err, want)
			}
			cpu, err := os.ReadFile(filepath.Join(dir, "cpu", "2026-11-20.log"))
			if want := "2026-11-20T16:24:00Z idle=6.68 mem_used=135291469824 mem_compressor=42949672960 sbx_cpu_s=- control_cpu_s=- docker_cpu_s=- scanner_cpu_s=125.25\n"; err != nil || string(cpu) != want {
				t.Errorf("cpu file = %q, %v: want %q", cpu, err, want)
			}
		})
	}
}

// TestHostLoadRunWritesEgressLine: a full run dials the three outside hosts and appends their line.
func TestHostLoadRunWritesEgressLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := &fakeDialer{took: map[string]time.Duration{"data.forgejo.org:443": 1250 * time.Millisecond, "registry-1.docker.io:443": 3007 * time.Millisecond, "auth.docker.io:443": 42 * time.Millisecond}}
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, d.dial); code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, stderr %q: want 0 and nothing", code, stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, "egress", "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z data.forgejo.org:443=1250ms registry-1.docker.io:443=3007ms auth.docker.io:443=42ms\n"; err != nil || string(b) != want {
		t.Errorf("egress day file = %q, %v: want %q", b, err, want)
	}
}

// TestHostLoadRunBusy: a full run writes the busiest-commands line under procs/;
// a failed busy read returns 1 with one line and still writes the half-open and
// egress files; a procs path that is a file returns 1 naming the append.
func TestHostLoadRunBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, noDial); code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, stderr %q: want 0 and nothing", code, stderr.String())
	}
	procs, err := os.ReadFile(filepath.Join(dir, "procs", "2026-11-20.log"))
	if want := "2026-11-20T16:24:00Z cores=0.28 mds=0.25 Tool_Name=0.03\n"; err != nil || string(procs) != want {
		t.Errorf("procs file = %q, %v: want %q", procs, err, want)
	}
	t.Run("failed busy read", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		var stderr bytes.Buffer
		if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("ps busy").read, noDial); code != 1 {
			t.Errorf("run = %d, want 1", code)
		}
		if want := "gt-hostload: ps busy: "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
			t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
		}
		half, err := os.ReadFile(filepath.Join(dir, "halfopen", "2026-11-20.log"))
		if want := "2026-11-20T16:24:00Z half_open=3 dests=10.0.0.2.443*2,203.0.113.9.80*1\n"; err != nil || string(half) != want {
			t.Errorf("halfopen file = %q, %v: want %q", half, err, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "egress", "2026-11-20.log")); err != nil {
			t.Errorf("egress file not written: %v", err)
		}
	})
	t.Run("procs path is a file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "procs"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, noDial); code != 1 {
			t.Errorf("run = %d, want 1", code)
		}
		if want := "gt-hostload: procs append: "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
			t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
		}
	})
}

// TestHostLoadRunNamesEgressAppend: a failed egress append returns 1 naming the step.
func TestHostLoadRunNamesEgressAppend(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "egress"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"--dir", dir}, &stderr, func() time.Time { return at }, full("").read, (&fakeDialer{}).dial); code != 1 {
		t.Fatalf("run = %d, want 1", code)
	}
	if want := "gt-hostload: egress append: "; !strings.HasPrefix(stderr.String(), want) || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one line starting %q", stderr.String(), want)
	}
	for _, name := range []string{"2026-11-20.log", "cpu/2026-11-20.log", "halfopen/2026-11-20.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s not written before the egress append: %v", name, err)
		}
	}
}

// TestDialTCPRefusesAnAddressWithoutAPort drives the dial error return with a portless address.
func TestDialTCPRefusesAnAddressWithoutAPort(t *testing.T) {
	t.Parallel()
	if _, err := dialTCP(time.Second, "127.0.0.1"); err == nil {
		t.Error("dialTCP with no port returned no error")
	}
}
