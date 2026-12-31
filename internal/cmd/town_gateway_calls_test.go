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

// gatewayCallLog answers a calls read as a gateway that applies match: the calls
// stamped after since's whole second whose line matches, oldest first, newest
// limit kept.
type gatewayCallLog []loggedCall

func (l gatewayCallLog) NewestCalls(ctx context.Context, since time.Time, limit int) (bdgateway.CallsPage, error) {
	return l.MatchingCalls(ctx, since, limit, "")
}

func (l gatewayCallLog) MatchingCalls(_ context.Context, since time.Time, limit int, match string) (bdgateway.CallsPage, error) {
	re := regexp.MustCompile(match)
	var page bdgateway.CallsPage
	for _, c := range l {
		if c.at.After(since.Truncate(time.Second)) && re.MatchString(gatewayCallLine(c.call)) {
			page.Entries = append(page.Entries, c.call)
		}
	}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[len(page.Entries)-limit:]
	}
	page.Matched = match != ""
	return page, nil
}

// gatewayOlderFake is a gateway that predates match: it ignores the parameter and
// answers the newest calls unmatched, as an older gateway does.
type gatewayOlderFake struct{ gatewayCallLog }

func (f gatewayOlderFake) MatchingCalls(ctx context.Context, since time.Time, limit int, _ string) (bdgateway.CallsPage, error) {
	return f.NewestCalls(ctx, since, limit)
}

// gatewayNewestFake records each read's limit and answers with reader or err.
type gatewayNewestFake struct {
	reader gatewayCallsReader
	err    error
	limits []int
}

func (f *gatewayNewestFake) read(limit int) error {
	f.limits = append(f.limits, limit)
	return f.err
}

func (f *gatewayNewestFake) NewestCalls(ctx context.Context, since time.Time, limit int) (bdgateway.CallsPage, error) {
	if err := f.read(limit); err != nil {
		return bdgateway.CallsPage{}, err
	}
	return f.reader.NewestCalls(ctx, since, limit)
}

func (f *gatewayNewestFake) MatchingCalls(ctx context.Context, since time.Time, limit int, match string) (bdgateway.CallsPage, error) {
	if err := f.read(limit); err != nil {
		return bdgateway.CallsPage{}, err
	}
	return f.reader.MatchingCalls(ctx, since, limit, match)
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
	for name, tc := range map[string]struct {
		match string
		tail  int
		from  int
		to    int
	}{
		"last two updates": {`"verb":"update"`, 2, 16, 18},
		"last three calls": {"", 3, 17, 19},
		"every call":       {"", 100, 8, 19},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, _, err := collectGatewayCalls(log, since, tc.tail, tc.match)
			if err != nil {
				t.Fatal(err)
			}
			want := gatewayTestLines(t, log, tc.from, tc.to)
			if tc.match != "" {
				re := regexp.MustCompile(tc.match)
				want = slices.DeleteFunc(want, func(s string) bool { return !re.MatchString(s) })
			}
			if !slices.Equal(got, want) {
				t.Errorf("lines = %q, want %q", got, want)
			}
		})
	}
}

// TestTownGatewayCallsReadsOnce: a gateway that applies --match is read once, for
// tail calls; an older one is read again for the newest match limit to filter here.
func TestTownGatewayCallsReadsOnce(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	log := gatewayTestLog(now.Add(-10*time.Minute), 600, time.Second)
	for name, tc := range map[string]struct {
		reader gatewayCallsReader
		match  string
		limits []int
	}{
		"no match":      {log, "", []int{5}},
		"applied":       {log, "update", []int{5}},
		"older gateway": {gatewayOlderFake{log}, "update", []int{5, gatewayCallsMatchLimit}},
	} {
		reader := &gatewayNewestFake{reader: tc.reader}
		var out bytes.Buffer
		err := runTownGatewayCalls(&out, &bytes.Buffer{}, reader, func() time.Time { return now }, 15*time.Minute, 5, tc.match)
		if err != nil || !slices.Equal(reader.limits, tc.limits) {
			t.Errorf("%s: err = %v, limits = %v, want reads at %v", name, err, reader.limits, tc.limits)
		}
	}
}

// TestTownGatewayCallsPrintsMatchOlderThanTail: a call older than the newest
// --tail calls is printed, whether the gateway applies --match or the command
// filters its newest calls itself.
func TestTownGatewayCallsPrintsMatchOlderThanTail(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	log := gatewayTestLog(now.Add(-10*time.Minute), 600, time.Second)
	log[10].call.Caller = "old-seat"
	want := gatewayTestLines(t, log, 10, 10)
	for name, reader := range map[string]gatewayCallsReader{"applied": log, "older gateway": gatewayOlderFake{log}} {
		var out bytes.Buffer
		err := runTownGatewayCalls(&out, &bytes.Buffer{}, reader, func() time.Time { return now }, 15*time.Minute, 5, `"caller":"old-seat"`)
		if err != nil || out.String() != want[0]+"\n" {
			t.Errorf("%s: err = %v, stdout = %q, want %q", name, err, out.String(), want[0]+"\n")
		}
	}
}

func TestTownGatewayCallsRefusesWithNoLines(t *testing.T) {
	t.Parallel()
	boom := errors.New("gateway down")
	for name, tc := range map[string]struct {
		tail   int
		reader gatewayCallsReader
		err    error
		want   string
		reads  int
	}{
		"no tail":         {0, nil, nil, "tail must be positive, got 0", 0},
		"negative tail":   {-1, nil, nil, "tail must be positive, got -1", 0},
		"unreadable time": {5, gatewayCallLog{{at: at("2026-09-30T13:00:00Z"), call: bdgateway.CallEntry{TS: "yesterday"}}}, nil, `unreadable time "yesterday"`, 1},
		"read error":      {5, nil, boom, "cannot read the gateway's calls: gateway down", 1},
	} {
		reader := &gatewayNewestFake{reader: tc.reader, err: tc.err}
		got, _, err := collectGatewayCalls(reader, time.Time{}, tc.tail, "")
		if len(reader.limits) != tc.reads {
			t.Errorf("%s: reads = %d, want %d", name, len(reader.limits), tc.reads)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.err != nil && !errors.Is(err, tc.err)) {
			t.Fatalf("%s: err = %v, want error containing %q", name, err, tc.want)
		}
		if len(got) != 0 {
			t.Errorf("%s: lines = %q, want none", name, got)
		}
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
			if err := runTownGatewayCalls(&out, &bytes.Buffer{}, tc.log, func() time.Time { return now }, 15*time.Minute, 200, ""); err != nil {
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
	err := runTownGatewayCalls(&out, &bytes.Buffer{}, &gatewayNewestFake{err: boom}, func() time.Time { return at("2026-09-30T13:15:00Z") }, 15*time.Minute, 200, "")
	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.Code != 1 || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want exit code 1 wrapping %v", err, boom)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out.String())
	}
}

// TestTownGatewayCallsMatchReadErrorExitsOne: a --match search whose read fails
// exits 1 with nothing written, after one read at the tail.
func TestTownGatewayCallsMatchReadErrorExitsOne(t *testing.T) {
	t.Parallel()
	boom := errors.New("gateway down")
	reader := &gatewayNewestFake{err: boom}
	var out bytes.Buffer
	err := runTownGatewayCalls(&out, &bytes.Buffer{}, reader, time.Now, time.Minute, 5, "update")
	if !errors.Is(err, boom) || out.Len() != 0 || !slices.Equal(reader.limits, []int{5}) {
		t.Fatalf("err = %v, stdout = %q, limits = %v, want the read error, nothing written and one read at 5", err, out.String(), reader.limits)
	}
}

func TestTownGatewayCallsWriteErrorReturnsError(t *testing.T) {
	t.Parallel()
	now := at("2026-09-30T13:15:00Z")
	log := gatewayTestLog(now.Add(-time.Minute), 1, time.Second)
	if err := runTownGatewayCalls(failingWriter{}, &bytes.Buffer{}, log, func() time.Time { return now }, 15*time.Minute, 200, ""); err == nil || !strings.Contains(err.Error(), "writing the gateway calls") {
		t.Fatalf("err = %v, want a write error", err)
	}
}

func TestTownGatewayCallsNoticeWhenMatchWindowIsFullAndShort(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	logStart := start.Add(400 * time.Millisecond)
	now := logStart.Add(gatewayCallsMatchLimit * time.Second)
	// narrow puts since inside the second of the first call: the page is full
	// while that call falls before since, so lines alone would look short.
	narrow := now.Sub(start.Add(600 * time.Millisecond))
	const notice = "gateway calls: only the newest 5000 calls of the window were searched\n"
	for name, tc := range map[string]struct {
		n, tail, lines int
		match          string
		since          time.Duration
		want           string
	}{
		"full and short":  {gatewayCallsMatchLimit, 3000, 2500, "update", 2 * time.Hour, notice},
		"full and enough": {gatewayCallsMatchLimit, 200, 200, "update", 2 * time.Hour, ""},
		"not full":        {gatewayCallsMatchLimit - 1, 3000, 2500, "update", 2 * time.Hour, ""},
		"no match":        {gatewayCallsMatchLimit, 5000, 4999, "", narrow, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, stderr bytes.Buffer
			err := runTownGatewayCalls(&out, &stderr, gatewayOlderFake{gatewayTestLog(logStart, tc.n, time.Second)}, func() time.Time { return now }, tc.since, tc.tail, tc.match)
			if err != nil {
				t.Fatal(err)
			}
			if stderr.String() != tc.want {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.want)
			}
			if got := strings.Count(out.String(), "\n"); got != tc.lines {
				t.Errorf("stdout lines = %d, want %d", got, tc.lines)
			}
		})
	}
}

func TestTownGatewayCallsNoticeWriteErrorReturnsError(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	log := gatewayTestLog(start, gatewayCallsMatchLimit, time.Second)
	var out bytes.Buffer
	err := runTownGatewayCalls(&out, failingWriter{}, gatewayOlderFake{log}, func() time.Time { return start.Add(gatewayCallsMatchLimit * time.Second) }, 2*time.Hour, 3000, "update")
	if err == nil || !strings.Contains(err.Error(), "notice") {
		t.Fatalf("err = %v, want a notice write error", err)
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
		err := runTownGatewayCalls(&out, &bytes.Buffer{}, log, func() time.Time { return now }, tc.since, tc.tail, tc.match)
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
		reader := &gatewayNewestFake{}
		var out bytes.Buffer
		err := runTownGatewayCalls(&out, &bytes.Buffer{}, reader, time.Now, tc.since, tc.tail, tc.match)
		var exit *ExitCodeError
		if !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(err.Error(), tc.flag) {
			t.Errorf("%s: err = %v, want exit 1 naming %s", name, err, tc.flag)
		}
		if len(reader.limits) != 0 || out.Len() != 0 {
			t.Errorf("%s: reads = %d, stdout = %q, want none", name, len(reader.limits), out.String())
		}
	}
}

func TestTownGatewayCallsHelpNamesFlagsAndLiveLogLimit(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"--since", "--tail", "--match", "from the whole --since window", "newest 5000", "8 MiB", "rotated",
		"only when that search read the full 5000", "printed fewer than --tail lines",
		"each raw call-log line on a gateway that applies it", "the entry encoded again"} {
		if !strings.Contains(townGatewayCallsCmd.Long, want) {
			t.Errorf("long help does not mention %q", want)
		}
	}
}
