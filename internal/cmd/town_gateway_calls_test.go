package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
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
	since := at("2026-09-30T13:00:01.100Z")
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

func TestTownGatewayCallsRefusesWithNoLines(t *testing.T) {
	t.Parallel()
	start := at("2026-09-30T13:00:00Z")
	full := gatewayTestPage(gatewayTestLog(start, tailGatewayLimit, 100*time.Millisecond))
	boom := errors.New("gateway down")
	for name, tc := range map[string]struct {
		tail    int
		answers []gatewayAnswer
		wantErr error
	}{
		"no tail":                {0, []gatewayAnswer{{page: full}}, nil},
		"negative tail":          {-1, []gatewayAnswer{{page: full}}, nil},
		"unreadable time":        {5, []gatewayAnswer{{page: bdgateway.CallsPage{Entries: []bdgateway.CallEntry{{TS: "yesterday"}}}}}, nil},
		"first page error":       {5, []gatewayAnswer{{err: boom}}, boom},
		"second page error":      {5, []gatewayAnswer{{page: full}, {err: boom}}, boom},
		"full page, nothing new": {5, []gatewayAnswer{{page: full}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := &fakeGatewayReader{answers: tc.answers}
			got, err := collectGatewayCalls(reader, time.Time{}, tc.tail, nil)
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("err = %v, want a refusal", err)
			}
			if len(got) != 0 {
				t.Errorf("lines = %q, want none", got)
			}
		})
	}
}
