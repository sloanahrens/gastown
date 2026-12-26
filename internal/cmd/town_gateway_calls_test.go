package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

// loggedCall is a call with the stamp the log filters on.
type loggedCall struct {
	at   time.Time
	call bdgateway.CallEntry
}

// gatewayCallLog answers a read as the gateway does: the calls stamped after
// since's whole second, oldest first, at most limit.
type gatewayCallLog []loggedCall

func (l gatewayCallLog) Calls(_ context.Context, since time.Time, limit int) (bdgateway.CallsPage, error) {
	var page bdgateway.CallsPage
	for _, c := range l {
		if c.at.After(since.Truncate(time.Second)) && len(page.Entries) < limit {
			page.Entries = append(page.Entries, c.call)
		}
	}
	return page, nil
}

// gatewayTestLog is n calls step apart from start; even calls are updates.
func gatewayTestLog(start time.Time, n int, step time.Duration) gatewayCallLog {
	log := make(gatewayCallLog, n)
	for i := range log {
		at := start.Add(time.Duration(i) * step)
		verb := "show"
		if i%2 == 0 {
			verb = "update"
		}
		log[i] = loggedCall{at: at, call: bdgateway.CallEntry{TS: at.Format(time.RFC3339Nano), Caller: "witness", Verb: verb}}
	}
	return log
}

// gatewayTestPage is every call of log as one answer.
func gatewayTestPage(log gatewayCallLog) bdgateway.CallsPage {
	var page bdgateway.CallsPage
	for _, c := range log {
		page.Entries = append(page.Entries, c.call)
	}
	return page
}

// gatewayTestLines is the JSON line of the calls at from through to of log.
func gatewayTestLines(t *testing.T, log gatewayCallLog, from, to int) []string {
	t.Helper()
	var out []string
	for _, c := range log[from : to+1] {
		b, err := json.Marshal(c.call)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

func TestTownGatewayCallsKeepsLastMatchingSinceOldestFirst(t *testing.T) {
	t.Parallel()
	log := gatewayTestLog(at("2026-09-30T13:00:00Z"), 20, 150*time.Millisecond)
	// since is exactly call 7's stamp: the "every call" row goes red if a call
	// stamped at since is kept.
	since := at("2026-09-30T13:00:01.050Z")
	update := regexp.MustCompile(`"verb":"update"`)
	for name, tc := range map[string]struct {
		match *regexp.Regexp
		tail  int
		from  int
		to    int
	}{
		"last two updates": {update, 2, 16, 18},
		"last three calls": {nil, 3, 17, 19},
		"every call":       {nil, 100, 8, 19},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := collectGatewayCalls(log, since, tc.tail, tc.match)
			if err != nil {
				t.Fatal(err)
			}
			want := gatewayTestLines(t, log, tc.from, tc.to)
			if tc.match != nil {
				want = slices.DeleteFunc(want, func(s string) bool { return !tc.match.MatchString(s) })
			}
			if !slices.Equal(got, want) {
				t.Errorf("lines = %q, want %q", got, want)
			}
		})
	}
}

func TestTownGatewayCallsPagesSharingBoundarySecond(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	// 1000 calls 100ms apart: the first page ends mid-second, so the second page
	// repeats that second's calls before its new ones.
	log := gatewayTestLog(start, 1000, 100*time.Millisecond)
	got, err := collectGatewayCalls(log, start.Add(-time.Second), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := gatewayTestLines(t, log, 0, 999); !slices.Equal(got, want) {
		t.Errorf("got %d lines, want the 1000 calls once each in order", len(got))
	}
}

func TestTownGatewayCallsPagesWithTailBelowTotal(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	log := gatewayTestLog(start, 503, 100*time.Millisecond)
	// Page one ends at call 499 (13:00:49.9); page two repeats the boundary
	// second's calls 490 to 499 before the three new ones.
	reader := &fakeGatewayReader{answers: []gatewayAnswer{
		{page: gatewayTestPage(log[:500])},
		{page: gatewayTestPage(log[490:503])},
	}}
	since := start.Add(-time.Second)
	got, err := collectGatewayCalls(reader, since, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := gatewayTestLines(t, log, 501, 502); !slices.Equal(got, want) {
		t.Errorf("lines = %q, want the last 2 calls oldest first", got)
	}
	if want := []time.Time{since, log[499].at}; !slices.Equal(reader.sinces, want) {
		t.Errorf("sinces = %v, want page two since %v", reader.sinces, want)
	}
}

func TestTownGatewayCallsRefusesWithNoLines(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	full := gatewayTestPage(gatewayTestLog(start, tailGatewayLimit, 100*time.Millisecond))
	boom := errors.New("gateway down")
	// past ends the "nothing new" loop if the fresh==0 guard regresses, so the
	// test fails at once instead of the fake repeating the full page forever.
	past := errors.New("gateway read past the second")
	for name, tc := range map[string]struct {
		tail    int
		answers []gatewayAnswer
		wrap    error
		want    string
		reads   int
	}{
		"no tail":                {0, []gatewayAnswer{{page: full}}, nil, "tail must be positive, got 0", 0},
		"negative tail":          {-1, []gatewayAnswer{{page: full}}, nil, "tail must be positive, got -1", 0},
		"unreadable time":        {5, []gatewayAnswer{{page: bdgateway.CallsPage{Entries: []bdgateway.CallEntry{{TS: "yesterday"}}}}}, nil, `unreadable time "yesterday"`, 1},
		"first page error":       {5, []gatewayAnswer{{err: boom}}, boom, "gateway down", 1},
		"second page error":      {5, []gatewayAnswer{{page: full}, {err: boom}}, boom, "cannot read the gateway's calls: gateway down", 2},
		"full page, nothing new": {5, []gatewayAnswer{{page: full}, {page: full}, {err: past}}, nil, "added no new calls", 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := &fakeGatewayReader{answers: tc.answers}
			got, err := collectGatewayCalls(reader, time.Time{}, tc.tail, nil)
			if len(reader.sinces) != tc.reads {
				t.Errorf("reads = %d, want %d", len(reader.sinces), tc.reads)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.wrap != nil && !errors.Is(err, tc.wrap)) {
				t.Fatalf("err = %v, want error containing %q", err, tc.want)
			}
			if len(got) != 0 {
				t.Errorf("lines = %q, want none", got)
			}
		})
	}
}

func TestTownGatewayCallsPrintsLastWindowTail(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	for name, tc := range map[string]struct {
		log      gatewayCallLog
		from, to int
	}{
		// The call stamped at now-15m exactly (index 5) and older ones are dropped.
		"last 15 minutes": {gatewayTestLog(now.Add(-20*time.Minute), 21, time.Minute), 6, 20},
		"last 200 calls":  {gatewayTestLog(now.Add(-5*time.Minute), 250, time.Second), 50, 249},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := runTownGatewayCalls(&out, tc.log, func() time.Time { return now }, 15*time.Minute, 200, ""); err != nil {
				t.Fatal(err)
			}
			if want := strings.Join(gatewayTestLines(t, tc.log, tc.from, tc.to), "\n") + "\n"; out.String() != want {
				t.Errorf("stdout = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestTownGatewayCallsReadErrorExitsOneWithEmptyStdout(t *testing.T) {
	t.Parallel()
	boom := errors.New("gateway not configured")
	var out bytes.Buffer
	err := runTownGatewayCalls(&out, &fakeGatewayReader{answers: []gatewayAnswer{{err: boom}}}, func() time.Time { return at("2026-09-30T13:15:00Z") }, 15*time.Minute, 200, "")
	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.Code != 1 || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want exit code 1 wrapping %v", err, boom)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
}

func TestTownGatewayCallsWriteErrorReturnsError(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	log := gatewayTestLog(now.Add(-time.Minute), 1, time.Second)
	if err := runTownGatewayCalls(failingWriter{}, log, func() time.Time { return now }, 15*time.Minute, 200, ""); err == nil || !strings.Contains(err.Error(), "writing the gateway calls") {
		t.Fatalf("err = %v, want a write error", err)
	}
}

func TestTownGatewayCallsFlagsSelectLines(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	// Ten calls a second apart, ending at now-1s; the even ones are updates.
	log := gatewayTestLog(now.Add(-10*time.Second), 10, time.Second)
	for name, tc := range map[string]struct {
		since    time.Duration
		tail     int
		match    string
		from, to int
	}{
		// since keeps the calls stamped after now-5s: indexes 6 to 9.
		"since": {5 * time.Second, 200, "", 6, 9},
		"tail":  {time.Minute, 2, "", 8, 9},
		"match": {5 * time.Second, 1, "update", 8, 8}, // 9 is newest but not an update
	} {
		var out bytes.Buffer
		err := runTownGatewayCalls(&out, log, func() time.Time { return now }, tc.since, tc.tail, tc.match)
		if want := strings.Join(gatewayTestLines(t, log, tc.from, tc.to), "\n") + "\n"; err != nil || out.String() != want {
			t.Errorf("%s: err = %v, stdout = %q, want %q", name, err, out.String(), want)
		}
	}
}

func TestTownGatewayCallsBadFlags(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		since time.Duration
		tail  int
		match string
		flag  string
	}{
		"bad regexp":      {time.Minute, 200, "(", "--match"},
		"tail zero":       {time.Minute, 0, "", "--tail"},
		"tail above 5000": {time.Minute, 5001, "", "--tail"},
		"zero since":      {0, 200, "", "--since"},
	} {
		reader := &fakeGatewayReader{answers: []gatewayAnswer{{}}}
		var out bytes.Buffer
		err := runTownGatewayCalls(&out, reader, time.Now, tc.since, tc.tail, tc.match)
		var exit *ExitCodeError
		if !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(err.Error(), tc.flag) {
			t.Errorf("%s: err = %v, want exit 1 naming %s", name, err, tc.flag)
		}
		if len(reader.sinces) != 0 || out.Len() != 0 {
			t.Errorf("%s: reads = %d, stdout = %q, want none", name, len(reader.sinces), out.String())
		}
	}
}

func TestTownGatewayCallsHelpNamesFlagsAndLiveLogLimit(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"--since", "--tail", "--match", "8 MiB", "rotated"} {
		if !strings.Contains(townGatewayCallsCmd.Long, want) {
			t.Errorf("long help does not mention %q", want)
		}
	}
}
