package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sandbox"
)

func TestSeatDenialsLines(t *testing.T) {
	t.Parallel()

	const (
		denied  = "[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]"
		blocked = "[1775014133.001] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] BLOCKED /usr/bin/wget(71) -> example.com:80 [policy:- engine:opa]"
		post    = "[1775014133.002] [sandbox] [OCSF ] [ocsf] HTTP:POST [MED] DENIED example.com/api [policy:- engine:opa]"
		allowed = "[1775014133.003] [sandbox] [OCSF ] [ocsf] NET:OPEN [LOW] ALLOWED /usr/bin/git(99) -> github.com:443 [policy:- engine:opa]"
		start   = "[1775014113.058] [sandbox] [INFO ] [openshell_sandbox] Starting sandbox"
		plain   = "[1775014133.900] [sandbox] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl"
	)

	tests := []struct {
		name string
		log  string
		want string
	}{
		{
			name: "denied and blocked in order among allowed and non-OCSF lines",
			log:  start + "\n" + denied + "\n" + allowed + "\n" + blocked + "\n",
			want: denied + "\n" + blocked + "\n",
		},
		{
			name: "empty log",
			log:  "",
			want: "",
		},
		{
			name: "no denial lines",
			log:  start + "\n" + allowed + "\n",
			want: "",
		},
		{
			name: "non-OCSF line holding DENIED is not a denial",
			log:  plain + "\n",
			want: "",
		},
		{
			name: "HTTP POST denied line",
			log:  post + "\n",
			want: post + "\n",
		},
		{
			name: "final matching line without newline gains one",
			log:  start + "\n" + denied,
			want: denied + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sandboxDenialLines(tt.log); got != tt.want {
				t.Errorf("sandboxDenialLines(%q) = %q, want %q", tt.log, got, tt.want)
			}
		})
	}
}

func TestSeatDenialsReadsTheSeatLog(t *testing.T) {
	t.Parallel()

	const denied = "[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]"
	base := time.Unix(1760000000, 0)
	exit1 := errors.New("exit status 1")
	// rec is a plain seat record, created 90 minutes before base unless mut changes it.
	rec := func(mut func(*SandboxRecord)) SandboxRecord {
		r := SandboxRecord{Session: "gt-gastown-sandbox-slit", Rig: "gastown", Polecat: "slit", CreatedAt: base.Add(-90 * time.Minute)}
		if mut != nil {
			mut(&r)
		}
		return r
	}

	tests := []struct {
		name, reply, stderr string
		err                 error
		rec                 SandboxRecord
		want, notInErr      string
		wantErr             []string
		wantCalls           int
		wantSince           string
	}{
		{"denials only", denied + "\n[1775014133.003] [sandbox] [OCSF ] [ocsf] NET:OPEN [LOW] ALLOWED /usr/bin/git(99) -> github.com:443 [policy:- engine:opa]\n", "", nil, rec(nil), denied + "\n", "", nil, 1, "90m"},
		{"a day when the record has no creation time", denied + "\n", "", nil, rec(func(r *SandboxRecord) { r.CreatedAt = time.Time{} }), denied + "\n", "", nil, 1, "24h"},
		{"missing sandbox", "", "Error: sandbox not found: gt-gastown-sandbox-slit", exit1, rec(nil), "", "", nil, 1, "90m"},
		{"read failure names the sandbox without the log", denied + "\n", "Error: connection refused", exit1, rec(nil), "", "DENIED", []string{"gt-gastown-sandbox-slit", "connection refused"}, 1, "90m"},
		{"non-plain rig reads nothing", denied + "\n", "", nil, rec(func(r *SandboxRecord) { r.Rig = "../gastown" }), "", "", nil, 0, ""},
		{"no polecat reads nothing", denied + "\n", "", nil, rec(func(r *SandboxRecord) { r.Polecat = "" }), "", "", nil, 0, ""},
		{"non-plain session reads nothing", denied + "\n", "", nil, rec(func(r *SandboxRecord) { r.Session = "gastown/slit" }), "", "", nil, 0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls [][]string
			var since string
			run := func(ctx context.Context, argv []string, _ []byte, _ []string) ([]byte, []byte, error) {
				calls = append(calls, argv)
				for i, a := range argv {
					if a == "--since" && i+1 < len(argv) {
						since = argv[i+1]
					}
				}
				d, ok := ctx.Deadline()
				if left := d.Sub(time.Now()); !ok || left > 30*time.Second || left < seatDenialTimeout/2 {
					t.Errorf("logs read bounded at %s (deadline present %v), want at most 30s", left, ok)
				}
				return []byte(tt.reply), []byte(tt.stderr), tt.err
			}
			b := &openshellBackend{cli: &sandbox.CLI{Run: run}, now: func() time.Time { return base }}
			got, err := b.seatDenialLines(tt.rec)
			if len(tt.wantErr) > 0 {
				if err == nil {
					t.Fatalf("seatDenialLines() error = nil, want one holding %q", tt.wantErr)
				}
				for _, s := range tt.wantErr {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("error %q does not hold %q", err, s)
					}
				}
			} else if err != nil {
				t.Fatalf("seatDenialLines() error = %v, want nil", err)
			}
			if err != nil && tt.notInErr != "" && strings.Contains(err.Error(), tt.notInErr) {
				t.Errorf("error %q holds the log's text %q", err, tt.notInErr)
			}
			if got != tt.want {
				t.Errorf("seatDenialLines() = %q, want %q", got, tt.want)
			}
			if len(calls) != tt.wantCalls {
				t.Fatalf("logs calls = %d, want %d", len(calls), tt.wantCalls)
			}
			if tt.wantCalls > 0 {
				if since != tt.wantSince {
					t.Errorf("logs --since = %q, want %q", since, tt.wantSince)
				}
				if !strings.Contains(strings.Join(calls[0], " "), tt.rec.Session) {
					t.Errorf("logs call %q names no sandbox %q", calls[0], tt.rec.Session)
				}
			}
		})
	}
}

// seatDenied is one denial line in the shape openshell logs print.
const seatDenied = "[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]"

// seatDenialRecord is the test seat's record.
var seatDenialRecord = SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat}

// seatDenialsBackend is a backend whose logs read answers reply, or fails with
// err, whose clock is at, and which records its warnings.
func seatDenialsBackend(t *testing.T, reply string, err error, at time.Time) (*openshellBackend, *[]string) {
	t.Helper()
	fake := &sandbox.Fake{Reply: map[string]string{"logs": reply}, Err: map[string]error{"logs": err}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	b.now = func() time.Time { return at }
	warnings := &[]string{}
	b.warnf = func(format string, args ...any) { *warnings = append(*warnings, fmt.Sprintf(format, args...)) }
	return b, warnings
}

// seatDenialsArchive is the archive directory of the test seat.
func seatDenialsArchive(b *openshellBackend) string {
	return SandboxTranscriptArchiveDir(b.townRoot, openshellTestRig, openshellTestPolecat)
}

// TestSeatDenialsSavesTheDenialLines: saveSeatDenials writes the picked lines
// under <session>-<UTC time>-denials.log, and a log with no denial line writes
// nothing and makes no directory (gt-bettng).
func TestSeatDenialsSavesTheDenialLines(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	name := openshellTestSession + "-20261129T010203Z-denials.log"
	for _, tt := range []struct {
		name, log string
		write     bool
	}{
		{"denial line", seatDenied + "\n", true},
		{"allowed line only", "[x] [OCSF ] NET:OPEN ALLOWED /usr/bin/git\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := seatDenialsBackend(t, tt.log, nil, at)
			if err := b.saveSeatDenials(seatDenialRecord); err != nil {
				t.Fatalf("saveSeatDenials() error = %v, want nil", err)
			}
			body, err := os.ReadFile(filepath.Join(seatDenialsArchive(b), name))
			if tt.write && (err != nil || string(body) != tt.log) {
				t.Fatalf("archived denial lines = %q, %v; want %q", body, err, tt.log)
			}
			if !tt.write {
				if _, err := os.Stat(seatDenialsArchive(b)); !os.IsNotExist(err) {
					t.Errorf("a log with no denial line made the archive directory (%v)", err)
				}
			}
		})
	}
}

// TestSeatDenialsErrors: a failed read is returned as seatDenialLines returns
// it, and a failed mkdir or write is returned naming the sandbox (gt-bettng).
func TestSeatDenialsErrors(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	name := openshellTestSession + "-20261129T010203Z-denials.log"
	readErr := errors.New("exit status 1")
	tests := []struct {
		name, want string
		logErr     error
		obstruct   func(t *testing.T, archive string)
	}{
		{"a failed read", "reading its denial lines", readErr, nil},
		{"a failed mkdir", "creating the denial archive directory failed", nil, func(t *testing.T, archive string) {
			if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(archive, nil, 0o644); err != nil { // a file where the seat's directory belongs
				t.Fatal(err)
			}
		}},
		{"a failed write", "writing its denial lines to the archive failed", nil, func(t *testing.T, archive string) {
			if err := os.MkdirAll(filepath.Join(archive, name), 0o755); err != nil { // a directory where the file belongs
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := seatDenialsBackend(t, seatDenied+"\n", tt.logErr, at)
			if tt.obstruct != nil {
				tt.obstruct(t, seatDenialsArchive(b))
			}
			var direct error
			if tt.logErr != nil {
				_, direct = b.seatDenialLines(seatDenialRecord)
			}
			err := b.saveSeatDenials(seatDenialRecord)
			if err == nil || (direct != nil && err.Error() != direct.Error()) {
				t.Fatalf("saveSeatDenials() error = %v, want %q returned", err, tt.want)
			}
			if !strings.Contains(err.Error(), openshellTestSession) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not hold the sandbox and %q", err, tt.want)
			}
		})
	}
}

// TestSeatDenialsPruneFailureWarns: a failed prune is warned once naming the
// sandbox, the save still succeeds, and the denial file is written (gt-bettng).
func TestSeatDenialsPruneFailureWarns(t *testing.T) {
	t.Parallel()
	now := time.Now()
	b, warnings := seatDenialsBackend(t, seatDenied+"\n", nil, now)
	archive := seatDenialsArchive(b)
	old := filepath.Join(archive, "old.jsonl")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, now.Add(-2*sandboxTranscriptKeep), now.Add(-2*sandboxTranscriptKeep)); err != nil {
		t.Fatal(err)
	}
	b.archiveFS = (&failingArchiveFS{removeFail: map[string]bool{old: true}}).fs()
	if err := b.saveSeatDenials(seatDenialRecord); err != nil {
		t.Fatalf("a failed prune failed the save: %v", err)
	}
	if len(*warnings) != 1 || !strings.Contains((*warnings)[0], openshellTestSession) || !strings.Contains((*warnings)[0], "pruning the transcript archive failed") {
		t.Fatalf("warnings = %q, want one naming the sandbox and the failed prune", *warnings)
	}
	if body, err := os.ReadFile(filepath.Join(archive, openshellTestSession+"-"+now.UTC().Format("20060102T150405Z")+"-denials.log")); err != nil || string(body) != seatDenied+"\n" {
		t.Fatalf("denial file = %q, %v; want it written despite the failed prune", body, err)
	}
}

// TestSeatDenialsSavedBeforeTheSandboxDelete: a recorded seat's delete reads
// its log after the transcript copy and before the peak read, and the denial
// lines outlive the sandbox (gt-dsahzw).
func TestSeatDenialsSavedBeforeTheSandboxDelete(t *testing.T) {
	t.Parallel()
	fake := &sandbox.Fake{Reply: map[string]string{"logs": seatDenied + "\n"}}
	b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
	b.now = func() time.Time { return time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC) }
	writeOpsRecord(t, b)
	if err := b.Delete(openshellTestSession); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	calls := fake.Calls()
	logs, del := callIndex(calls, "logs"), deleteCallIndex(calls)
	peak := slices.IndexFunc(calls, func(c []string) bool { return slices.Equal(c, sandboxExec(seatPeakArgv...)) })
	if !(logs < peak && peak < del) {
		t.Fatalf("openshell calls = %v, want the log read before the peak read and the delete after it", calls)
	}
	if body, err := os.ReadFile(filepath.Join(seatDenialsArchive(b), openshellTestSession+"-"+b.now().UTC().Format("20060102T150405Z")+"-denials.log")); err != nil || string(body) != seatDenied+"\n" {
		t.Fatalf("archived denial lines = %q, %v; want %q", body, err, seatDenied+"\n")
	}
}

// TestSeatDenialsAfterAFailedStep: a failed log read warns and the delete goes
// on with stopOnCopyFailure set and unset; a stopped copy reads no log (gt-dsahzw).
func TestSeatDenialsAfterAFailedStep(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, verb string
		stop       bool
	}{
		{"failed log read, stopOnCopyFailure set", "logs", true},
		{"failed log read, stopOnCopyFailure unset", "logs", false},
		{"failed transcript copy, stopOnCopyFailure set", "exec", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{
				Err:    map[string]error{tt.verb: errors.New("exit status 1")},
				Stderr: map[string]string{tt.verb: "connection refused"},
			}
			b, _ := opsBackend(t, fake, newSandboxProbe(t, true))
			warnings := seatPeakWarnings(b)
			err := b.deleteSeatSandbox(seatDenialRecord, seatSandboxDelete{stopOnCopyFailure: tt.stop})
			calls := fake.Calls()
			if tt.verb == "exec" {
				if err == nil || callIndex(calls, "logs") >= 0 || deleteCallIndex(calls) >= 0 {
					t.Fatalf("deleteSeatSandbox = %v, calls = %v; want the stopped copy returned before the log read and the delete", err, calls)
				}
				return
			}
			if err != nil || deleteCallIndex(calls) < 0 {
				t.Fatalf("deleteSeatSandbox = %v, calls = %v; want the sandbox deleted", err, calls)
			}
			*warnings = nonMarkerWarnings(*warnings)
			if len(*warnings) != 1 || !strings.Contains((*warnings)[0], openshellTestSession) || !strings.Contains((*warnings)[0], "denial lines") {
				t.Fatalf("warnings = %q, want one naming the sandbox and its denial lines", *warnings)
			}
		})
	}
}
