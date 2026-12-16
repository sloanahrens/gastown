package daemon

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestParseClusterDriftRun: one run of gt town cluster drift answers with its
// exit status, its stdout and whether the child ran at all. Exit 0 is an empty
// result with no error; exit 1 is the non-empty stdout lines, kept as printed;
// every other answer, runErr or no line is an error with no result (gt-hhsi66).
func TestParseClusterDriftRun(t *testing.T) {
	t.Parallel()
	three := []string{
		"deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4",
		"deployment/gt-daemon: metadata.labels fingerprint a1b2 != e5f6",
		"cronjob/tracker-backup: spec.schedule fingerprint a1b2 != g7h8",
	}
	runErr := errors.New("fork/exec /usr/local/bin/gt: no such file or directory")
	tests := []struct {
		name    string
		exit    int
		stdout  string
		runErr  error
		want    []string
		wantErr bool
	}{
		{name: "exit 0 is in step", exit: 0},
		{
			name:   "exit 1 names each difference line",
			exit:   1,
			stdout: three[0] + "\n" + three[1] + "\n" + three[2] + "\n",
			want:   three,
		},
		{name: "exit 1 with no stdout names no drift", exit: 1, wantErr: true},
		{
			name:   "exit 1 skips explained and not compared lines",
			exit:   1,
			stdout: three[0] + "\nrole/gt-update: explained: spec.rules fingerprint a1b2 != e5f6\nsecret/sweep-runner-token: not compared: the cluster fills the data\n" + three[2] + "\n",
			want:   []string{three[0], three[2]},
		},
		{
			name:    "exit 1 with only explained and not compared lines names no drift",
			exit:    1,
			stdout:  "role/gt-update: explained: spec.rules fingerprint a1b2 != e5f6\nsecret/sweep-runner-token: not compared: the cluster fills the data\n",
			wantErr: true,
		},
		{
			name:   "exit 1 keeps a difference whose text holds the not compared marker",
			exit:   1,
			stdout: "deployment/gt-daemon: spec.template.spec.env[0].value contains ': not compared: x'\n",
			want:   []string{"deployment/gt-daemon: spec.template.spec.env[0].value contains ': not compared: x'"},
		},
		{name: "exit 1 keeps a line with no separator", exit: 1, stdout: "no separator here\n", want: []string{"no separator here"}},
		{name: "exit 1 with only blank lines names no drift", exit: 1, stdout: "\n \t\n", wantErr: true},
		{name: "exit 2 is not the parse's answer", exit: 2, stdout: three[0] + "\n", wantErr: true},
		{name: "exit 3 is not an answer", exit: 3, stdout: three[0] + "\n", wantErr: true},
		{name: "child killed under exit 1", exit: -1, runErr: runErr, wantErr: true},
		{name: "exit 1 did not run", exit: 1, stdout: three[0] + "\n", runErr: runErr, wantErr: true},
		{name: "exit 0 did not run", exit: 0, runErr: runErr, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseClusterDriftRun(tt.exit, []byte(tt.stdout), nil, tt.runErr)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseClusterDriftRun(%d, %q, %v) = %+v, nil; want an error and no result", tt.exit, tt.stdout, tt.runErr, got)
				}
				if len(got.Differing) != 0 {
					t.Errorf("result = %+v, want an empty result with the error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseClusterDriftRun(%d, %q, %v) error = %v, want nil", tt.exit, tt.stdout, tt.runErr, err)
			}
			if !reflect.DeepEqual(got.Differing, tt.want) {
				t.Errorf("Differing = %q, want %q", got.Differing, tt.want)
			}
		})
	}
}

// TestClusterDriftItemsSkipExplainedRole: an explained Role line is not drift,
// so a run whose only real difference is a deployment raises one medium item
// whose summary does not name the Role (gt-kfiwkc).
func TestClusterDriftItemsSkipExplainedRole(t *testing.T) {
	t.Parallel()
	stdout := "deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4\n" +
		"role/gt-update: explained: spec.rules fingerprint a1b2 != e5f6\n"
	res, err := parseClusterDriftRun(1, []byte(stdout), nil, nil)
	if err != nil {
		t.Fatalf("parseClusterDriftRun error = %v, want nil", err)
	}
	items := clusterDriftItems(res, nil)
	if len(items) != 1 {
		t.Fatalf("clusterDriftItems returned %d items, want 1: %+v", len(items), items)
	}
	if items[0].Severity != attention.SeverityMedium {
		t.Errorf("severity = %q, want %q", items[0].Severity, attention.SeverityMedium)
	}
	if strings.Contains(items[0].Summary, "role/gt-update") {
		t.Errorf("summary = %q, want it to omit role/gt-update", items[0].Summary)
	}
}

// TestParseClusterDriftRunExitTwo: exit 2 is the cannot-say answer, always an
// error with no result. It names the first stderr line past the beads version
// banner (or the banner header when it is all there is), cut to 200 characters,
// never stdout, and wraps errNoRecordedRender when either stream says no live
// render has recorded its flags (gt-b7p6jn, gt-9xw4b4).
func TestParseClusterDriftRunExitTwo(t *testing.T) {
	t.Parallel()
	recorded := "no live render has recorded its flags, so there is nothing to compare; run gt town cluster render --record-flags"
	forbidden := "forbidden: the read grant for the control cluster is missing"
	long := "forbidden " + strings.Repeat("a", 490)
	objects := "deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4\n"
	header := "⚠️  WARNING: beads (bd) version issue:"
	banner := "\n" + header + "\n   bd 1.2.0 is older than the minimum 1.4.0\n   Run gt doctor for details.\n\n"
	tests := []struct {
		name         string
		stdout       string
		stderr       string
		wantSentinel bool
		wantSub      string // the error must carry it; empty is not checked
		notSub       string // the error must not carry it; empty is not checked
	}{
		{name: "recorded words in stderr wrap the sentinel", stderr: recorded + "\n", wantSentinel: true, wantSub: recorded},
		{name: "recorded words in stdout wrap the sentinel", stdout: recorded + "\n", stderr: forbidden + "\n", wantSentinel: true, wantSub: forbidden},
		{name: "forbidden carries its first line, no sentinel", stderr: forbidden + "\n", wantSub: forbidden},
		{name: "only the first stderr line is carried", stderr: forbidden + "\nsecond line\n", wantSub: forbidden, notSub: "second line"},
		{name: "a 500 character line is cut to 200", stderr: long + "\n", wantSub: long[:200], notSub: long[:201]},
		{name: "stdout object values are never echoed", stdout: objects, stderr: forbidden + "\n", wantSub: forbidden, notSub: "a1b2"},
		{name: "empty stderr is still an error", stdout: objects},
		{name: "a cause after the banner is named, not the header", stderr: banner + forbidden + "\n", wantSub: forbidden, notSub: "version issue"},
		{name: "a banner only names its header", stderr: banner, wantSub: header},
		{name: "recorded words after the banner wrap the sentinel", stderr: banner + recorded + "\n", wantSentinel: true, wantSub: recorded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseClusterDriftRun(2, []byte(tt.stdout), []byte(tt.stderr), nil)
			if err == nil {
				t.Fatalf("parseClusterDriftRun(2, %q, %q, nil) = %+v, nil; want an error", tt.stdout, tt.stderr, got)
			}
			if len(got.Differing) != 0 {
				t.Errorf("result = %+v, want an empty result with the error", got)
			}
			if errors.Is(err, errNoRecordedRender) != tt.wantSentinel {
				t.Errorf("errors.Is(err, errNoRecordedRender) = %t, want %t: %v", !tt.wantSentinel, tt.wantSentinel, err)
			}
			if tt.wantSub != "" && !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("error = %q, want it to carry %q", err, tt.wantSub)
			}
			if tt.notSub != "" && strings.Contains(err.Error(), tt.notSub) {
				t.Errorf("error = %q, want it to omit %q", err, tt.notSub)
			}
		})
	}
}
