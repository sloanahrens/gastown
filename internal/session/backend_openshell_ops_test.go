package session

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/tmux/tmuxfake"
)

// sandboxProbe is the in-sandbox tmux as liveness sees it: an in-memory
// server for sessions and pane text, with the agent process state set by the
// test.
type sandboxProbe struct {
	*tmuxfake.Server
	agentAlive bool
}

func (p *sandboxProbe) IsAgentAliveChecked(string) (bool, error)        { return p.agentAlive, nil }
func (p *sandboxProbe) GetSessionCreatedTime(string) (time.Time, error) { return time.Time{}, nil }
func (p *sandboxProbe) PaneDead(string) (bool, error)                   { return false, nil }

// opsBackend is an openshell backend whose openshell calls go to fake and
// whose in-sandbox tmux is srv. probed records the sessions the probe was
// built for, so a test can tell whether tmux was asked at all.
func opsBackend(t *testing.T, fake *sandbox.Fake, srv *sandboxProbe) (b *openshellBackend, probed *[]string) {
	t.Helper()
	b, _ = openshellTestBackend(t.TempDir(), openshellTestProfile, fake)
	probed = &[]string{}
	b.probe = func(session string) liveness.Probe {
		*probed = append(*probed, session)
		return srv
	}
	return b, probed
}

func newSandboxProbe(t *testing.T, withSession bool) *sandboxProbe {
	t.Helper()
	srv := &sandboxProbe{Server: tmuxfake.New(clockwork.NewFakeClockAt(time.Unix(1760000000, 0))), agentAlive: true}
	if withSession {
		if err := srv.NewSession(openshellTestSession, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

func TestOpenShellOpsSessionExistsMatrix(t *testing.T) {
	t.Parallel()
	const notReadyReply = `{"name":"gt-gastown-sandbox-ace","phase":"Stopped","conditions":[{"type":"Ready","status":"False"}]}`
	tests := []struct {
		name        string
		fake        *sandbox.Fake
		withSession bool
		want        bool
		wantErr     bool
		wantProbed  bool
	}{
		{
			name: "sandbox gone",
			fake: &sandbox.Fake{
				Err:    map[string]error{"get": errors.New("exit status 1")},
				Stderr: map[string]string{"get": "Error: sandbox not found: gt-gastown-sandbox-ace"},
			},
		},
		{
			name: "sandbox not ready",
			fake: &sandbox.Fake{Reply: map[string]string{"get": notReadyReply}},
		},
		{
			name:        "ready without a tmux session",
			fake:        &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}},
			withSession: false,
			wantProbed:  true,
		},
		{
			name:        "both present",
			fake:        &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}},
			withSession: true,
			want:        true,
			wantProbed:  true,
		},
		{
			name: "gateway unreachable is an error, not an answer",
			fake: &sandbox.Fake{
				Err:    map[string]error{"get": errors.New("exit status 1")},
				Stderr: map[string]string{"get": "connection refused"},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, probed := opsBackend(t, tt.fake, newSandboxProbe(t, tt.withSession))

			got, err := b.SessionExists(openshellTestSession)
			if (err != nil) != tt.wantErr {
				t.Fatalf("SessionExists err = %v, want error %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("SessionExists = %v, want %v", got, tt.want)
			}
			if asked := len(*probed) > 0; asked != tt.wantProbed {
				t.Fatalf("tmux asked = %v, want %v", asked, tt.wantProbed)
			}
			wantGet := []string{"openshell", "sandbox", "get", openshellTestSession, "--output", "json"}
			if len(tt.fake.Calls()) != 1 || !reflect.DeepEqual(tt.fake.Calls()[0], wantGet) {
				t.Fatalf("openshell calls = %v, want one %v", tt.fake.Calls(), wantGet)
			}
		})
	}
}

func TestOpenShellOpsProgressSampleReadsTheTranscriptThroughExec(t *testing.T) {
	t.Parallel()
	const path = sandboxProjectsDir + "/-sandbox-gt-gastown/9f2.jsonl"
	// The sample reads the transcript. The gateway is not asked for the phase
	// too: this sandbox's tmux answered, which is proof enough that it runs
	// (gt-tj446, om f9ae48011e3e).
	fake := &sandbox.Fake{Reply: map[string]string{
		"exec": "1760000123 40960 " + path + "\n",
		"get":  openshellReadyReply,
	}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	now := time.Unix(1760000200, 0)

	res := b.ProgressSample(openshellTestSession, liveness.Input{Now: now})

	if res.Verdict != liveness.Alive {
		t.Fatalf("verdict = %v (%s, err %v), want alive", res.Verdict, res.Reason, res.Err)
	}
	s := res.Sample
	if s == nil {
		t.Fatal("no sample")
	}
	if s.TranscriptPath != path || s.TranscriptBytes != 40960 || !s.TranscriptMtime.Equal(time.Unix(1760000123, 0)) {
		t.Fatalf("transcript sample = %q %d %v, want %q 40960 %v", s.TranscriptPath, s.TranscriptBytes, s.TranscriptMtime, path, time.Unix(1760000123, 0))
	}
	want := [][]string{sandboxExec("sh", "-c", transcriptScript)}
	if !reflect.DeepEqual(fake.Calls(), want) {
		t.Fatalf("openshell calls = %v, want %v", fake.Calls(), want)
	}
}

func TestOpenShellOpsProgressSampleWithoutATranscriptIsStillAnswered(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))

	res := b.ProgressSample(openshellTestSession, liveness.Input{Now: time.Unix(1760000200, 0)})

	if res.Verdict != liveness.Alive {
		t.Fatalf("verdict = %v (%s), want alive", res.Verdict, res.Reason)
	}
	if res.Sample == nil || res.Sample.TranscriptPath != "" {
		t.Fatalf("sample = %+v, want no transcript evidence", res.Sample)
	}
}

func TestOpenShellOpsProgressSampleTranscriptReadFailureIsUnknown(t *testing.T) {
	t.Parallel()
	// The probe answers, but the exec that reads the transcript does not: the
	// sandbox could not be asked, which is not the same as asking and finding
	// no transcript.
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 1")},
		Stderr: map[string]string{"exec": "gateway unreachable"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	prev := &intent.Progress{SampledAt: time.Unix(1760000100, 0), PaneHash: "pane"}

	res := b.ProgressSample(openshellTestSession, liveness.Input{Now: time.Unix(1760000200, 0), Prev: prev})

	if res.Verdict != liveness.Unknown {
		t.Fatalf("verdict = %v (%s), want unknown", res.Verdict, res.Reason)
	}
	if res.Err == nil || !strings.Contains(res.Err.Error(), "gateway unreachable") {
		t.Fatalf("err = %v, want the failed exec", res.Err)
	}
	if res.Sample != prev {
		t.Fatalf("sample = %+v, want the previous sample unchanged", res.Sample)
	}
}

func TestOpenShellOpsProgressSampleReportsNoSession(t *testing.T) {
	t.Parallel()
	// A Dead answer over a non-terminal gateway phase names the phase, so a
	// seat the gateway still calls Ready is told from one whose sandbox is gone
	// (gt-1qx6lm).
	tests := []struct {
		name        string
		fake        *sandbox.Fake
		withSession bool
		probe       liveness.Probe
		wantVerdict liveness.Verdict
		wantReason  string
		wantDead    int
	}{
		{name: "dead names the gateway phase", fake: &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}}, wantVerdict: liveness.Dead, wantReason: liveness.ReasonNoSession + "; sandbox phase Ready", wantDead: 1},
		{name: "dead keeps the plain reason when the phase read fails", fake: &sandbox.Fake{Err: map[string]error{"get": errors.New("exit status 1")}}, wantVerdict: liveness.Dead, wantReason: liveness.ReasonNoSession, wantDead: 1},
		{name: "dead keeps the plain reason when the gateway says nothing", fake: &sandbox.Fake{}, wantVerdict: liveness.Dead, wantReason: liveness.ReasonNoSession, wantDead: 1},
		{name: "an unanswered tmux keeps its reason", fake: &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}}, probe: unansweredProbe{err: errors.New("sandbox is not ready")}, wantVerdict: liveness.Unknown, wantReason: "session query failed"},
		{name: "an answering tmux keeps its reason", fake: &sandbox.Fake{}, withSession: true, wantVerdict: liveness.Alive, wantReason: "baseline sample"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := opsBackend(t, tt.fake, newSandboxProbe(t, tt.withSession))
			if tt.probe != nil {
				b.probe = func(string) liveness.Probe { return tt.probe }
			}
			res := b.ProgressSample(openshellTestSession, liveness.Input{Now: time.Unix(1760000200, 0)})
			if res.Verdict != tt.wantVerdict || res.Reason != tt.wantReason {
				t.Fatalf("result = %v %q, want %v %q", res.Verdict, res.Reason, tt.wantVerdict, tt.wantReason)
			}
			if tt.wantDead > 0 && (res.Sample == nil || res.Sample.DeadSamples != tt.wantDead) {
				t.Fatalf("sample = %+v, want %d dead samples", res.Sample, tt.wantDead)
			}
		})
	}
}

func TestOpenShellOpsProgressSampleAppliesNoSessionButWriting(t *testing.T) {
	t.Parallel()
	const path = sandboxProjectsDir + "/-sandbox-gt-gastown/9f2.jsonl"
	now := time.Unix(1760000200, 0)
	// The dead streak so far: a seat still writing keeps it, no transcript advances it.
	prev := &intent.Progress{SampledAt: now.Add(-time.Minute), DeadSamples: 2}
	tests := []struct {
		name     string
		fake     *sandbox.Fake
		want     liveness.Verdict
		wantDead int
	}{
		{name: "a no-session sample over a fresh transcript is unknown and keeps the dead streak", fake: &sandbox.Fake{Reply: map[string]string{"exec": "1760000170 40960 " + path + "\n", "get": openshellReadyReply}}, want: liveness.Unknown, wantDead: 2},
		{name: "the same sample with no transcript stays dead and advances the streak", fake: &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}}, want: liveness.Dead, wantDead: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := opsBackend(t, tt.fake, newSandboxProbe(t, false))
			res := b.ProgressSample(openshellTestSession, liveness.Input{Now: now, Prev: prev})
			if res.Verdict != tt.want {
				t.Fatalf("verdict = %v (%s), want %v", res.Verdict, res.Reason, tt.want)
			}
			if res.Sample == nil || res.Sample.DeadSamples != tt.wantDead {
				t.Fatalf("sample = %+v, want %d dead samples", res.Sample, tt.wantDead)
			}
		})
	}
}

func TestOpenShellOpsParseTranscriptStat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		out      string
		wantPath string
		wantTime time.Time
		wantSize int64
		wantErr  bool
	}{
		{name: "one line", out: "1760000123 40960 " + sandboxProjectsDir + "/p/a.jsonl\n", wantPath: sandboxProjectsDir + "/p/a.jsonl", wantTime: time.Unix(1760000123, 0), wantSize: 40960},
		{name: "path with a space", out: "5 6 " + sandboxProjectsDir + "/my proj/a.jsonl", wantPath: sandboxProjectsDir + "/my proj/a.jsonl", wantTime: time.Unix(5, 0), wantSize: 6},
		{name: "empty means none", out: ""},
		{name: "blank means none", out: " \n"},
		{name: "missing path", out: "5 6", wantErr: true},
		{name: "bad mtime", out: "soon 6 /x", wantErr: true},
		{name: "bad size", out: "5 big /x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path, mtime, size, err := parseTranscriptStat(tt.out)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if path != tt.wantPath || !mtime.Equal(tt.wantTime) || size != tt.wantSize {
				t.Fatalf("got %q %v %d, want %q %v %d", path, mtime, size, tt.wantPath, tt.wantTime, tt.wantSize)
			}
		})
	}
}

func TestOpenShellOpsStopRecordsSandboxStop(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))

	if err := b.Stop(openshellTestSession); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	want := [][]string{{"openshell", "sandbox", "stop", openshellTestSession}}
	if !reflect.DeepEqual(fake.Calls(), want) {
		t.Fatalf("openshell calls = %v, want %v", fake.Calls(), want)
	}
}

func TestOpenShellOpsStopFailureIsReturned(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{Err: map[string]error{"stop": errors.New("exit status 1")}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))

	if err := b.Stop(openshellTestSession); err == nil {
		t.Fatal("Stop = nil, want the failure")
	}
}

func TestOpenShellOpsDeleteRemovesTheSandboxAndItsRecord(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	writeOpsRecord(t, b)

	if err := b.Delete(openshellTestSession); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// The ended marker is read first, then the sandbox holds no transcript, so
	// the copy lists it and downloads nothing; its denial lines and peak row are
	// read before it goes.
	want := [][]string{
		sandboxExec("sh", "-c", endedMarkerTextScript),
		{"openshell", "sandbox", "exec", "-n", openshellTestSession, "--no-tty", "--no-login-shell", "--", "find", sandboxProjectsDir, "-type", "f", "-name", "*.jsonl", "-printf", `%T@ %s %p\n`},
		{"openshell", "logs", openshellTestSession, "--since", "24h", "--source", "sandbox", "-n", "2000"},
		sandboxExec(seatPeakArgv...),
		{"openshell", "sandbox", "delete", openshellTestSession},
	}
	if !reflect.DeepEqual(fake.Calls(), want) {
		t.Fatalf("openshell calls = %v, want %v", fake.Calls(), want)
	}
	if _, ok, _ := ReadSandboxRecord(b.townRoot, openshellTestSession); ok {
		t.Fatal("record survived Delete")
	}
}

// TestDeleteSeatSandbox: every seat delete logs how the seat ended, read from
// its ended marker before the sandbox that holds it goes. The marker's text is
// logged in full, a failed read is named "marker unread" and never stops the
// delete, and a sandbox that is already gone logs nothing (gt-s76jzi).
func TestDeleteSeatSandbox(t *testing.T) {
	t.Parallel()
	const markerText = "1700000000 1 2"
	tests := []struct {
		name      string
		marker    string
		markerErr error
		want      []string
		contains  string
	}{
		{
			name:   "the marker's text is logged in full",
			marker: markerText + "\n",
			want:   []string{`sandbox ` + openshellTestSession + ` ended: marker "` + markerText + `"`},
		},
		{
			name:      "a failed read logs marker unread and the delete goes on",
			markerErr: errors.New("gateway unreachable"),
			contains:  "marker unread",
		},
		{
			name:      "an already gone sandbox logs nothing",
			markerErr: errors.New(`sandbox "` + openshellTestSession + `" not found`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{}
			run := fake.Runner()
			b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
			b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
				if slices.Contains(argv, endedMarkerTextScript) {
					return []byte(tt.marker), nil, tt.markerErr
				}
				return run(ctx, argv, stdin, env)
			}
			warnings := seatPeakWarnings(b)
			writeOpsRecord(t, b)

			if err := b.Delete(openshellTestSession); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			switch {
			case tt.want != nil:
				if !slices.Equal(*warnings, tt.want) {
					t.Fatalf("warnings = %q, want the single line %q", *warnings, tt.want)
				}
			case tt.contains != "":
				if len(*warnings) != 1 || !strings.Contains((*warnings)[0], tt.contains) || !strings.Contains((*warnings)[0], openshellTestSession) {
					t.Fatalf("warnings = %q, want one line naming the sandbox and %q", *warnings, tt.contains)
				}
			default:
				if len(*warnings) != 0 {
					t.Fatalf("warnings = %q, want none for an already gone sandbox", *warnings)
				}
			}
			if _, ok, _ := ReadSandboxRecord(b.townRoot, openshellTestSession); ok {
				t.Error("record survived Delete")
			}
		})
	}
}

func TestOpenShellOpsDeleteOfAGoneSandboxIsNil(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"delete": errors.New("exit status 1")},
		Stderr: map[string]string{"delete": "Error: sandbox not found: gt-gastown-sandbox-ace"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	writeOpsRecord(t, b)

	if err := b.Delete(openshellTestSession); err != nil {
		t.Fatalf("Delete of a gone sandbox = %v, want nil", err)
	}
	if _, ok, _ := ReadSandboxRecord(b.townRoot, openshellTestSession); ok {
		t.Fatal("record survived Delete of a gone sandbox")
	}
}

func TestOpenShellOpsDeleteFailureKeepsTheRecord(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"delete": errors.New("exit status 1")},
		Stderr: map[string]string{"delete": "connection refused"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	writeOpsRecord(t, b)

	if err := b.Delete(openshellTestSession); err == nil {
		t.Fatal("Delete = nil, want the failure")
	}
	if _, ok, _ := ReadSandboxRecord(b.townRoot, openshellTestSession); !ok {
		t.Fatal("record removed although the sandbox may still exist")
	}
}

// A Delete of a sandbox with no record whose delete fails reports the failure:
// there is no seat to end, and no record is dropped to hide it.
func TestOpenShellOpsDeleteWithoutARecordReportsAFailedDelete(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"delete": errors.New("exit status 1")},
		Stderr: map[string]string{"delete": "connection refused"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))

	if err := b.Delete(openshellTestSession); err == nil {
		t.Fatal("Delete = nil, want the failed delete reported")
	}
}

// A record delete that stops on a failed copy returns the error and keeps the sandbox.
func TestOpenShellOpsSandboxDeleterStoppingOnCopyFailureKeepsTheSandbox(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 1")},
		Stderr: map[string]string{"exec": "connection refused"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	rec := SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}
	err := b.deleteRecordedStoppingOnCopyFailure(rec)
	if err == nil || !strings.Contains(err.Error(), "copying its transcripts out failed") {
		t.Fatalf("deleteRecordedStoppingOnCopyFailure = %v, want the failed copy returned", err)
	}
	if deleteCallIndex(fake.Calls()) >= 0 {
		t.Fatalf("openshell calls = %v, want no delete after a failed copy", fake.Calls())
	}
}

// A good copy still deletes the sandbox and revokes its seat token.
func TestOpenShellOpsSandboxDeleterStoppingOnCopyFailureDeletesAndRevokes(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	writeTrackerRoute(t, b.townRoot, openshellTestRig)
	revoker := &revokeFake{}
	b.revoker = revoker
	rec := SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}
	if err := b.deleteRecordedStoppingOnCopyFailure(rec); err != nil {
		t.Fatalf("deleteRecordedStoppingOnCopyFailure: %v", err)
	}
	if deleteCallIndex(fake.Calls()) < 0 {
		t.Fatalf("openshell calls = %v, want the sandbox deleted", fake.Calls())
	}
	if want := wantActors(openshellTestRig, openshellTestPolecat); !slices.Equal(revoker.actors, want) {
		t.Errorf("revoked %v, want %v", revoker.actors, want)
	}
}

func TestOpenShellOpsHooksAreWiredToTheRecordBackend(t *testing.T) {
	t.Parallel()
	// A nil check passes for a hook pointed at anything, so compare the
	// installed function with the one this file documents the hook as.
	if SandboxDeleter == nil || SandboxPusher == nil || SandboxLiveness == nil || SandboxGitExec == nil {
		t.Fatalf("hooks not installed: deleter nil=%v, pusher nil=%v, liveness nil=%v, git nil=%v", SandboxDeleter == nil, SandboxPusher == nil, SandboxLiveness == nil, SandboxGitExec == nil)
	}
	if got, want := reflect.ValueOf(SandboxDeleter).Pointer(), reflect.ValueOf(deleteSandboxRecord).Pointer(); got != want {
		t.Errorf("SandboxDeleter = %#x, want deleteSandboxRecord %#x", got, want)
	}
	if got, want := reflect.ValueOf(SandboxDeleterStoppingOnCopyFailure).Pointer(), reflect.ValueOf(deleteSandboxRecordStoppingOnCopyFailure).Pointer(); got != want {
		t.Errorf("SandboxDeleterStoppingOnCopyFailure = %#x, want deleteSandboxRecordStoppingOnCopyFailure %#x", got, want)
	}
	if got, want := reflect.ValueOf(SandboxPusher).Pointer(), reflect.ValueOf(pushSandboxRecord).Pointer(); got != want {
		t.Errorf("SandboxPusher = %#x, want pushSandboxRecord %#x", got, want)
	}
	if got, want := reflect.ValueOf(SandboxLiveness).Pointer(), reflect.ValueOf(sampleSandboxRecord).Pointer(); got != want {
		t.Errorf("SandboxLiveness = %#x, want sampleSandboxRecord %#x", got, want)
	}
	if got, want := reflect.ValueOf(SandboxGitExec).Pointer(), reflect.ValueOf(sandboxGitExecRecord).Pointer(); got != want {
		t.Errorf("SandboxGitExec = %#x, want sandboxGitExecRecord %#x", got, want)
	}
}

// pushRec is a record for a sandbox whose clone holds branch at workDir.
func pushRec(branch string) SandboxRecord {
	return SandboxRecord{
		Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat,
		Branch: branch, WorkDir: "/sandbox/gt/gastown/polecats/cheedo/gastown",
	}
}

func TestOpenShellOpsPushWorkPushesTheCloneBranchFromInsideTheSandbox(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

	if err := b.pushWork(rec); err != nil {
		t.Fatalf("pushWork: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("openshell calls = %v, want one exec", calls)
	}
	want := []string{"--", "git", "-C", rec.WorkDir, "push", "origin", rec.Branch}
	if got := calls[0][len(calls[0])-len(want):]; !reflect.DeepEqual(got, want) {
		t.Fatalf("exec argv ends %v, want %v", got, want)
	}
}

func TestOpenShellOpsPushWorkOfAGoneSandboxIsNothingToPush(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 1")},
		Stderr: map[string]string{"exec": "Error: sandbox not found: " + openshellTestSession},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))

	if err := b.pushWork(pushRec("polecat/cheedo/gt-hwpfq+abc")); !errors.Is(err, ErrNothingToPush) {
		t.Fatalf("pushWork of a gone sandbox = %v, want ErrNothingToPush: a push that ran is not this answer", err)
	}
}

func TestOpenShellOpsPushWorkOfALegacyRecordFindsItsCloneAndBranch(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{Reply: map[string]string{"exec": "polecat/cheedo/gt-hwpfq+abc\n"}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	// A record written before WorkDir and Branch existed names only its rig and polecat.
	rec := SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}
	dir := "/sandbox/gt/" + openshellTestRig + "/polecats/" + openshellTestPolecat + "/" + openshellTestRig

	if err := b.pushWork(rec); err != nil {
		t.Fatalf("pushWork of a legacy record: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("openshell calls = %v, want the branch read then the push", calls)
	}
	wants := [][]string{
		{"--", "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD"},
		{"--", "git", "-C", dir, "push", "origin", "polecat/cheedo/gt-hwpfq+abc"},
	}
	for i, want := range wants {
		if got := calls[i][len(calls[i])-len(want):]; !reflect.DeepEqual(got, want) {
			t.Errorf("exec %d argv ends %v, want %v", i, got, want)
		}
	}
}

func TestOpenShellOpsPushWorkOfALegacyRecordWithoutItsCloneRefusesWithoutPushing(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 128")},
		Stderr: map[string]string{"exec": "fatal: not a git repository"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}

	if err := b.pushWork(rec); err == nil {
		t.Fatal("pushWork of a legacy record with no clone = nil, want an error so the sandbox is kept")
	}
	if calls := fake.Calls(); len(calls) != 1 {
		t.Fatalf("openshell calls = %v, want the branch read only: nothing is pushed without a branch", calls)
	}
}

func TestOpenShellOpsPushWorkRefusesABranchThatIsNotAName(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"--receive-pack=sh", "-f", "HEAD:refs/heads/main", "a:b", "polecat/x..y"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))

			if err := b.pushWork(pushRec(branch)); err == nil {
				t.Fatalf("pushWork of branch %q = nil, want an error: git would read it as an option or refspec", branch)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Fatalf("openshell calls = %v, want none for branch %q", calls, branch)
			}
		})
	}
}

func TestOpenShellOpsPushWorkRefusedPushIsAnErrorNamingTheBranch(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 1")},
		Stderr: map[string]string{"exec": "! [rejected] polecat/cheedo/gt-hwpfq+abc (non-fast-forward)"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))

	err := b.pushWork(pushRec("polecat/cheedo/gt-hwpfq+abc"))
	if err == nil || !strings.Contains(err.Error(), "polecat/cheedo/gt-hwpfq+abc") {
		t.Fatalf("pushWork of a refused push = %v, want an error naming the branch", err)
	}
}

func TestOpenShellOpsPushWorkWithoutACloneRefusesWithoutCalling(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))

	// A record that names no rig or polecat has no clone to find.
	if err := b.pushWork(SandboxRecord{Session: openshellTestSession}); err == nil {
		t.Fatal("pushWork of a record with no clone = nil, want an error so the sandbox is kept")
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Fatalf("openshell calls = %v, want none", calls)
	}
}

// The in-sandbox runner passes git -C <clone dir> and the arguments to the
// sandbox client as separate elements, and returns what git wrote (gt-c8rbn5).
func TestSandboxGitExecPassesGitDashCAndTheArguments(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{Reply: map[string]string{"exec": " M gastown/x.go\n"}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

	out, err := b.sandboxGitExec(rec)(rec.WorkDir, "status", "--porcelain")
	if err != nil {
		t.Fatalf("sandbox git status: %v", err)
	}
	if got, want := string(out), " M gastown/x.go\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("openshell calls = %v, want one exec", calls)
	}
	want := []string{"--", "git", "-C", rec.WorkDir, "status", "--porcelain"}
	if got := calls[0][len(calls[0])-len(want):]; !reflect.DeepEqual(got, want) {
		t.Fatalf("exec argv ends %v, want %v", got, want)
	}
}

// An argument after the verb is never git's global option, so an attached form
// of -c or -C reaches the subcommand instead of being refused as the global
// flag (gt-c8rbn5).
func TestSandboxGitExecSendsAnAttachedShortOption(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{name: "directory short with the value attached", args: []string{"log", "-C/etc"}},
		{name: "config short with the value attached", args: []string{"status", "-ccore.pager=sh"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{Reply: map[string]string{"exec": "ok"}}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
			rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

			if _, err := b.sandboxGitExec(rec)(rec.WorkDir, tt.args...); err != nil {
				t.Fatalf("sandbox git %v: %v", tt.args, err)
			}
			calls := fake.Calls()
			if len(calls) != 1 {
				t.Fatalf("openshell calls = %v, want one exec for %v", calls, tt.args)
			}
			want := append([]string{"--", "git", "-C", rec.WorkDir}, tt.args...)
			if got := calls[0][len(calls[0])-len(want):]; !reflect.DeepEqual(got, want) {
				t.Fatalf("exec argv ends %v, want %v", got, want)
			}
		})
	}
}

// A sandbox the client reports as gone has no clone left to read, so the
// runner answers ErrNothingToPush rather than a git failure (gt-c8rbn5).
func TestSandboxGitExecOfAGoneSandboxIsNothingToPush(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 1")},
		Stderr: map[string]string{"exec": "Error: sandbox not found: " + openshellTestSession},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

	if _, err := b.sandboxGitExec(rec)(rec.WorkDir, "status", "--porcelain"); !errors.Is(err, ErrNothingToPush) {
		t.Fatalf("sandbox git of a gone sandbox = %v, want ErrNothingToPush", err)
	}
}

// Any other client failure comes back wrapped with the git verb and the
// sandbox name, since the caller never saw the command it ran (gt-c8rbn5).
func TestSandboxGitExecClientErrorNamesTheVerbAndTheSandbox(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{
		Err:    map[string]error{"exec": errors.New("exit status 128")},
		Stderr: map[string]string{"exec": "fatal: not a git repository"},
	}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

	_, err := b.sandboxGitExec(rec)(rec.WorkDir, "status", "--porcelain")
	if err == nil || !strings.Contains(err.Error(), "git status") || !strings.Contains(err.Error(), openshellTestSession) {
		t.Fatalf("sandbox git failure = %v, want it to name git status and %s", err, openshellTestSession)
	}
}

// With no runner linked a caller is refused, not handed the host worktree: a
// sandbox seat's stub holds none of its work. This binary links the openshell
// implementation, which TestOpenShellOpsHooksAreWiredToTheRecordBackend
// checks; the seam here is what an unlinked binary runs (gt-c8rbn5).
func TestSandboxGitRunnerRefusesWhenNoRunnerIsLinked(t *testing.T) {
	t.Parallel()
	runner, err := sandboxGitRunner(nil, "/town", SandboxRecord{Session: openshellTestSession})
	if !errors.Is(err, ErrNoSandboxGitExec) {
		t.Fatalf("unlinked runner = %v, want ErrNoSandboxGitExec", err)
	}
	if runner != nil {
		t.Fatal("unlinked runner is non-nil, want none to fall back from")
	}
	// A linked hook that builds no runner is refused the same way, so a caller
	// gets an error to report rather than a nil func that panics when called.
	buildsNone := func(string, SandboxRecord) func(string, ...string) ([]byte, error) { return nil }
	if runner, err := sandboxGitRunner(buildsNone, "/town", SandboxRecord{Session: openshellTestSession}); !errors.Is(err, ErrNoSandboxGitExec) || runner != nil {
		t.Fatalf("runner from a nil-building hook = (nil=%v, %v), want (nil, ErrNoSandboxGitExec)", runner == nil, err)
	}
	if _, err := SandboxGitRunner("/town", SandboxRecord{Session: openshellTestSession}); err != nil {
		t.Fatalf("SandboxGitRunner of the linked binary = %v, want a runner", err)
	}
}

// A clone dir that is empty, relative, or holds ".." or a newline is refused
// before anything is sent; a valid one reaches the client as separate argv
// elements (gt-c8rbn5).
func TestSandboxGitExecRefusesACloneDirBeforeSending(t *testing.T) {
	t.Parallel()
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")
	wantSent := []string{"--", "git", "-C", rec.WorkDir, "status", "--porcelain"}
	tests := []struct {
		name     string
		dir      string
		wantSent []string
	}{
		{name: "empty", dir: ""},
		{name: "relative", dir: "gastown/polecats/cheedo/gastown"},
		{name: "holds dot dot", dir: "/sandbox/gt/../host"},
		{name: "holds a newline", dir: "/sandbox/gt/gastown\npolecats"},
		{name: "an absolute clone dir", dir: rec.WorkDir, wantSent: wantSent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{Reply: map[string]string{"exec": "ok"}}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))

			out, err := b.sandboxGitExec(rec)(tt.dir, "status", "--porcelain")
			if tt.wantSent == nil {
				if err == nil {
					t.Fatalf("sandbox git in dir %q = %q, want a refusal", tt.dir, out)
				}
				if calls := fake.Calls(); len(calls) != 0 {
					t.Fatalf("openshell calls = %v, want none for dir %q", calls, tt.dir)
				}
				return
			}
			if err != nil {
				t.Fatalf("sandbox git in dir %q: %v", tt.dir, err)
			}
			calls := fake.Calls()
			if len(calls) != 1 {
				t.Fatalf("openshell calls = %v, want one exec", calls)
			}
			if got := calls[0][len(calls[0])-len(tt.wantSent):]; !reflect.DeepEqual(got, tt.wantSent) {
				t.Fatalf("exec argv ends %v, want %v", got, tt.wantSent)
			}
		})
	}
}

// A verb outside the allowlist, each option shape that can change what git
// runs, and an argument holding a newline or NUL are refused before anything
// is sent to the sandbox (gt-c8rbn5).
func TestSandboxGitExecRefusesAVerbOrAnOptionBeforeSending(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{name: "no verb"},
		{name: "verb outside the allowlist", args: []string{"checkout", "--", "x"}},
		{name: "an option is not a verb", args: []string{"--version"}},
		{name: "config short", args: []string{"status", "-c", "core.pager=sh"}},
		{name: "directory short", args: []string{"status", "-C", "/etc"}},
		{name: "git dir", args: []string{"status", "--git-dir=/etc/git"}},
		{name: "git dir as a separate argument", args: []string{"status", "--git-dir", "/etc/git"}},
		{name: "work tree", args: []string{"status", "--work-tree=/etc"}},
		{name: "exec path", args: []string{"log", "--exec-path=/tmp"}},
		{name: "upload pack", args: []string{"fetch", "--upload-pack=sh"}},
		{name: "receive pack", args: []string{"push", "--receive-pack=sh", "origin", "b"}},
		{name: "exec", args: []string{"log", "--exec=sh"}},
		{name: "config env", args: []string{"status", "--config-env=core.pager=sh"}},
		{name: "upload pack prefix", args: []string{"fetch", "--upload=sh"}},
		{name: "upload pack prefix with a value", args: []string{"fetch", "--upload-p=sh"}},
		{name: "receive pack prefix with a value", args: []string{"push", "--receive=sh", "origin", "b"}},
		{name: "exec path prefix", args: []string{"log", "--exec-pa=/tmp"}},
		{name: "git dir prefix", args: []string{"status", "--git-d=/etc/git"}},
		{name: "work tree prefix", args: []string{"status", "--work=/etc"}},
		{name: "config env prefix", args: []string{"status", "--config=core.pager=sh"}},
		{name: "holds a newline", args: []string{"status", "--porcelain\n"}},
		{name: "holds a NUL", args: []string{"status", "--porcelain\x00x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
			rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

			if out, err := b.sandboxGitExec(rec)(rec.WorkDir, tt.args...); err == nil {
				t.Fatalf("sandbox git %v = %q, want a refusal", tt.args, out)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Fatalf("openshell calls = %v, want none for %v", calls, tt.args)
			}
		})
	}
}

// The checkpoint revert guard runs its plumbing reads in a sandbox seat's
// clone through this same runner (gt-fzuvn5), so the verbs it issues must be
// ones the refusal lets through: a refused `write-tree` fails the guard closed
// and no checkpoint of the seat's work is ever created. internal/daemon's
// TestCheckpointRevertGuardSandboxRunsOnlyAllowedVerbs records what the guard
// really issues; these rows pin the rule at the call site that applies it, and
// keep a verb outside every caller's needs, such as gc, refused. The guard
// reads the base ref's URL with `remote get-url` (CleanDefaultBranchBaseRef),
// so that shape reaches the sandbox while a remote subcommand that writes the
// clone's configuration is refused naming the subcommand (gt-fzuvn5).
func TestSandboxGitRefusalAcceptsTheCheckpointRevertGuardVerbs(t *testing.T) {
	t.Parallel()
	const target = "0f9c2a3b4d5e6f708192a3b4c5d6e7f8091a2b3c"
	tests := []struct {
		name     string
		args     []string
		wantSent bool
		refers   string // the refusal must name this
	}{
		{name: "write-tree", args: []string{"write-tree"}, wantSent: true},
		{name: "ls-tree of a tree object", args: []string{"ls-tree", "-r", "-z", "--full-tree", target}, wantSent: true},
		{name: "the base ref's remote url", args: []string{"remote", "get-url", "origin"}, wantSent: true},
		{name: "a remote read with an option", args: []string{"remote", "get-url", "--push", "origin"}, refers: "get-url"},
		{name: "remote set-url rewrites the clone", args: []string{"remote", "set-url", "origin", "x"}, refers: "set-url"},
		{name: "remote add configures the clone", args: []string{"remote", "add", "x", "y"}, refers: "add"},
		{name: "remote remove deletes a remote", args: []string{"remote", "remove", "origin"}, refers: "remove"},
		{name: "a bare remote", args: []string{"remote"}, refers: "no subcommand"},
		{name: "a verb outside the allowlist", args: []string{"gc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{Reply: map[string]string{"exec": "ok"}}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
			rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

			out, err := b.sandboxGitExec(rec)(rec.WorkDir, tt.args...)
			if !tt.wantSent {
				if err == nil {
					t.Fatalf("sandbox git %v = %q, want a refusal", tt.args, out)
				}
				if tt.refers != "" && !strings.Contains(err.Error(), tt.refers) {
					t.Fatalf("refusal %q does not name %q", err, tt.refers)
				}
				if calls := fake.Calls(); len(calls) != 0 {
					t.Fatalf("openshell calls = %v, want none for %v", calls, tt.args)
				}
				return
			}
			if err != nil {
				t.Fatalf("sandbox git %v: %v, want it sent to the sandbox", tt.args, err)
			}
			calls := fake.Calls()
			if len(calls) != 1 {
				t.Fatalf("openshell calls = %v, want one exec for %v", calls, tt.args)
			}
			want := append([]string{"--", "git", "-C", rec.WorkDir}, tt.args...)
			if got := calls[0][len(calls[0])-len(want):]; !reflect.DeepEqual(got, want) {
				t.Fatalf("exec argv ends %v, want %v", got, want)
			}
		})
	}
}

// The overrun guard reads the pushed head's committer time with `log -1`, a
// verb the sandbox admits; `show -s` stays refused (gt-912rx7).
func TestSandboxGitRefusalAcceptsTheCommitTimeRead(t *testing.T) {
	t.Parallel()
	const head = "3b3697fe0c1d2e3f405162738495a6b7c8d9e0f1"
	fake := &sandbox.Fake{Reply: map[string]string{"exec": "ok"}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")
	send := b.sandboxGitExec(rec)
	if _, err := send(rec.WorkDir, "log", "-1", "--format=%cI", head); err != nil {
		t.Fatalf("log -1 read = %v, want it sent to the sandbox", err)
	}
	if _, err := send(rec.WorkDir, "show", "-s", "--format=%cI", head); err == nil || !strings.Contains(err.Error(), `"show"`) {
		t.Fatalf("show -s read = %v, want a refusal naming show", err)
	}
	if n := len(fake.Calls()); n != 1 {
		t.Fatalf("openshell calls = %d, want 1: the refused show sends nothing", n)
	}
}

// Only the overrun count's untracked listing reaches a sandbox clone (gt-grwpd0).
func TestSandboxGitRefusalLsFilesOnlyTheUntrackedListing(t *testing.T) {
	t.Parallel()
	const lsFiles = "ls-" + "files" // split so the tree-scan guard does not read this data as a listing
	rec := pushRec("polecat/cheedo/gt-hwpfq+abc")
	tests := []struct {
		name, dir string
		args      []string
		wantErr   bool
	}{
		{name: "the untracked listing", dir: rec.WorkDir, args: []string{lsFiles, "--others", "--exclude-standard", "-z"}},
		{name: "the bare verb", dir: rec.WorkDir, args: []string{lsFiles}, wantErr: true},
		{name: "only -z", dir: rec.WorkDir, args: []string{lsFiles, "-z"}, wantErr: true},
		{name: "the words in another order", dir: rec.WorkDir, args: []string{lsFiles, "-z", "--others", "--exclude-standard"}, wantErr: true},
		{name: "the listing plus a path", dir: rec.WorkDir, args: []string{lsFiles, "--others", "--exclude-standard", "-z", "x"}, wantErr: true},
		{name: "without -z", dir: rec.WorkDir, args: []string{lsFiles, "--others", "--exclude-standard"}, wantErr: true},
		{name: "the listing in an empty clone dir", args: []string{lsFiles, "--others", "--exclude-standard", "-z"}, wantErr: true},
		{name: "the listing in a relative clone dir", dir: "gastown/polecats/cheedo/gastown", args: []string{lsFiles, "--others", "--exclude-standard", "-z"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := opsBackend(t, &sandbox.Fake{}, newSandboxProbe(t, false))
			_, err := b.sandboxGitExec(rec)(tt.dir, tt.args...)
			if (err != nil) != tt.wantErr || (err != nil && !strings.Contains(err.Error(), openshellTestSession)) {
				t.Fatalf("sandbox git %v in dir %q = %v, wantErr %v naming the sandbox", tt.args, tt.dir, err, tt.wantErr)
			}
		})
	}
}

// Only the untracked-line count's grep reaches a sandbox clone, with an empty
// pattern over relative paths inside it (gt-lmjw6x).
func TestSandboxGitRefusalGrepCountOnlyTheUntrackedCount(t *testing.T) {
	t.Parallel()
	const literal = "--literal-pathspecs"
	tests := []struct {
		name string
		args []string
		sent bool
	}{
		{name: "one path", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a.go"}, sent: true},
		{name: "three paths", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a.go", "d/b.go", "c d.go"}, sent: true},
		{name: "without --no-index", args: []string{literal, "grep", "-c", "-z", "", "--", "a.go"}},
		{name: "without -c", args: []string{literal, "grep", "--no-index", "-z", "", "--", "a.go"}},
		{name: "without -z", args: []string{literal, "grep", "--no-index", "-c", "", "--", "a.go"}},
		{name: "a non-empty pattern", args: []string{literal, "grep", "--no-index", "-c", "-z", "x", "--", "a.go"}},
		{name: "no -- separator", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "a.go"}},
		{name: "no path after --", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--"}},
		{name: "an empty path", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a.go", ""}},
		{name: "a path holding a newline", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a\nb.go"}},
		{name: "a path up a directory", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "../x"}},
		{name: "an absolute path", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "/etc/passwd"}},
		{name: "a .. segment in the middle", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a/../../x"}},
		{name: "a .. segment after a directory", args: []string{literal, "grep", "--no-index", "-c", "-z", "", "--", "a/../b"}},
		{name: "a leading --literal-pathspecs before status", args: []string{literal, "status", "--porcelain"}},
		{name: "grep -e with the other options", args: []string{literal, "grep", "--no-index", "-c", "-z", "-e", "x", "--", "a.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{Reply: map[string]string{"exec": "ok"}}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, false))
			rec := pushRec("polecat/cheedo/gt-hwpfq+abc")

			out, err := b.sandboxGitExec(rec)(rec.WorkDir, tt.args...)
			calls := fake.Calls()
			if !tt.sent {
				if err == nil || !strings.Contains(err.Error(), openshellTestSession) || len(calls) != 0 {
					t.Fatalf("sandbox git %v = %q, %v, calls %v; want a refusal naming the sandbox and no exec", tt.args, out, err, calls)
				}
				return
			}
			want := append([]string{"--", "git", "-C", rec.WorkDir}, tt.args...)
			if err != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0][len(calls[0])-len(want):], want) {
				t.Fatalf("sandbox git %v = %v, calls %v; want one exec ending %v", tt.args, err, calls, want)
			}
		})
	}
}

func TestOpenShellOpsRecordBackendCarriesTheRecord(t *testing.T) {
	t.Parallel()
	rec := SandboxRecord{Session: openshellTestSession, Gateway: "gw", Profile: "p", Image: "img"}

	b := recordBackend("/town", rec)

	if b.townRoot != "/town" || b.cli.Gateway != "gw" {
		t.Fatalf("backend = town %q gateway %q, want /town and gw", b.townRoot, b.cli.Gateway)
	}
	want := Profile{Name: "p", Gateway: "gw", Image: "img"}
	if !reflect.DeepEqual(b.profile, want) {
		t.Fatalf("profile = %+v, want %+v", b.profile, want)
	}
}

func TestOpenShellOpsIsSandboxNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "get names the sandbox", err: errors.New(`openshell sandbox get: exit status 1: Error: sandbox not found: gt-gastown-sandbox-ace`), want: true},
		{name: "delete quotes the sandbox", err: errors.New(`openshell sandbox delete: exit status 1: sandbox "gt-gastown-sandbox-ace" not found`), want: true},
		{name: "gateway not found", err: errors.New(`openshell sandbox get: exit status 1: Error: gateway "openshell" not found`)},
		{name: "profile not found", err: errors.New(`openshell sandbox create: exit status 1: Error: profile not found: polecat-default`)},
		{name: "host not found", err: errors.New(`openshell sandbox exec: exit status 1: lookup host.docker.internal: no such host`)},
		{name: "unrelated not found", err: errors.New(`openshell sandbox exec: exit status 1: sh: 1: /sandbox/bin: not found`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isSandboxNotFound(tt.err); got != tt.want {
				t.Fatalf("isSandboxNotFound(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

const streamCutStat = "1760000000 4 " + sandboxProjectsDir + "/p/a.jsonl"

// streamCutBackend answers StreamCut's stat ("sh") and tail execs with the arguments.
func streamCutBackend(t *testing.T, stat string, statErr error, tail string, tailErr error) *openshellBackend {
	t.Helper()
	b, _ := openshellTestBackend(t.TempDir(), openshellTestProfile, &sandbox.Fake{})
	b.cli.Run = func(_ context.Context, argv []string, _ []byte, _ []string) ([]byte, []byte, error) {
		if slices.Contains(argv, "tail") {
			return []byte(tail), nil, tailErr
		}
		return []byte(stat), nil, statErr
	}
	return b
}

func TestBackendStreamCutAnswers(t *testing.T) {
	t.Parallel()
	cut := `{"type":"assistant","isApiErrorMessage":true,"streamCutCause":"stale_connection"}` + "\n"
	answers := func(t *testing.T, stat, tail string, want bool) {
		t.Helper()
		got, err := streamCutBackend(t, stat, nil, tail, nil).StreamCut(openshellTestSession)
		if err != nil || got != want {
			t.Fatalf("StreamCut = %v, %v, want %v", got, err, want)
		}
	}
	t.Run("cut stream", func(t *testing.T) { answers(t, streamCutStat, cut, true) })
	t.Run("normal tail", func(t *testing.T) { answers(t, streamCutStat, `{"type":"assistant"}`+"\n", false) })
	t.Run("no transcript", func(t *testing.T) { answers(t, "", "", false) })
}

func TestBackendStreamCutReadErrorIsAnError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("sandbox unreachable")
	fails := func(t *testing.T, statErr, tailErr error) {
		t.Helper()
		got, err := streamCutBackend(t, streamCutStat, statErr, "", tailErr).StreamCut(openshellTestSession)
		if got || !errors.Is(err, sentinel) || !strings.Contains(err.Error(), openshellTestSession) {
			t.Fatalf("StreamCut = %v, %v, want false and the read error naming the session", got, err)
		}
	}
	t.Run("transcript stat fails", func(t *testing.T) { fails(t, sentinel, nil) })
	t.Run("tail read fails", func(t *testing.T) { fails(t, nil, sentinel) })
}

func TestBackendStreamCutAtAnswers(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, 11, 24, 17, 30, 0, 0, time.UTC)
	cut := `{"type":"assistant","isApiErrorMessage":true,"streamCutCause":"stale_connection","timestamp":"` + stamp.Format(time.RFC3339Nano) + `"}` + "\n"
	answers := func(t *testing.T, stat, tail string, want bool, wantAt time.Time) {
		t.Helper()
		got, at, err := streamCutBackend(t, stat, nil, tail, nil).StreamCutAt(openshellTestSession)
		if err != nil || got != want || !at.Equal(wantAt) {
			t.Fatalf("StreamCutAt = %v, %v, %v, want %v, %v", got, at, err, want, wantAt)
		}
	}
	t.Run("cut stream returns its timestamp", func(t *testing.T) { answers(t, streamCutStat, cut, true, stamp) })
	t.Run("normal tail", func(t *testing.T) { answers(t, streamCutStat, `{"type":"assistant"}`+"\n", false, time.Time{}) })
	t.Run("no transcript", func(t *testing.T) { answers(t, "", "", false, time.Time{}) })
}

func TestBackendStreamCutAtReadErrorIsAnError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("sandbox unreachable")
	fails := func(t *testing.T, statErr, tailErr error) {
		t.Helper()
		got, at, err := streamCutBackend(t, streamCutStat, statErr, "", tailErr).StreamCutAt(openshellTestSession)
		if got || !at.IsZero() || !errors.Is(err, sentinel) || !strings.Contains(err.Error(), openshellTestSession) {
			t.Fatalf("StreamCutAt = %v, %v, %v, want false, zero time and the read error naming the session", got, at, err)
		}
	}
	t.Run("transcript stat fails", func(t *testing.T) { fails(t, sentinel, nil) })
	t.Run("tail read fails", func(t *testing.T) { fails(t, nil, sentinel) })
}

func writeOpsRecord(t *testing.T, b *openshellBackend) {
	t.Helper()
	if err := WriteSandboxRecord(b.townRoot, SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}); err != nil {
		t.Fatal(err)
	}
}

// nonMarkerWarnings drops the ended-marker line every seat delete logs, so a
// test of another warning counts only the lines it is about.
func nonMarkerWarnings(warnings []string) []string {
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		if !strings.Contains(w, " ended: marker ") {
			out = append(out, w)
		}
	}
	return out
}
