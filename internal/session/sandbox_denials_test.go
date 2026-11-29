package session

import (
	"context"
	"errors"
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
