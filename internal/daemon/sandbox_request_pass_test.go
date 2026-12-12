package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

const requestPassSeat = "gt-abc"

// requestPassAnswers answers a pass's probes and records what it lowered and logged.
type requestPassAnswers struct {
	recs          []session.SandboxRecord
	listErr       error
	live          func(string) (bool, error)
	marker        func(string, string) (bool, error)
	lowerErr      error
	lowered, logs []string
}

func (a *requestPassAnswers) pass() *sandboxRequestPass {
	return &sandboxRequestPass{records: func() ([]session.SandboxRecord, error) { return a.recs, a.listErr }, live: a.live, marker: a.marker,
		lower: func(rec session.SandboxRecord) error {
			a.lowered = append(a.lowered, rec.Session)
			return a.lowerErr
		},
		logf: func(f string, x ...any) { a.logs = append(a.logs, fmt.Sprintf(f, x...)) }}
}

func requestPassRecord() []session.SandboxRecord {
	return []session.SandboxRecord{{Session: requestPassSeat, Gateway: "gw"}}
}

func noSession(string) (bool, error)         { return false, nil }
func markerSet(string, string) (bool, error) { return true, nil }

func TestSandboxRequestPassOnce(t *testing.T) {
	t.Parallel()
	a := &requestPassAnswers{recs: requestPassRecord(), live: noSession, marker: markerSet}
	p := a.pass()
	p.run()
	p.run()
	if len(a.lowered) != 1 || len(a.logs) != 1 {
		t.Fatalf("two passes lowered %v and logged %v, want one each", a.lowered, a.logs)
	}
}

func TestSandboxRequestPassKeeps(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		live    func(string) (bool, error)
		marker  func(string, string) (bool, error)
		listErr error
	}{
		{live: func(string) (bool, error) { return true, nil }},
		{live: func(string) (bool, error) { return false, fmt.Errorf("tmux") }},
		{live: noSession, marker: func(string, string) (bool, error) { return false, fmt.Errorf("exec") }},
		{live: noSession, marker: func(string, string) (bool, error) { return false, nil }},
		{listErr: fmt.Errorf("registry")},
	} {
		a := &requestPassAnswers{recs: requestPassRecord(), live: tc.live, marker: tc.marker, listErr: tc.listErr}
		a.pass().run()
		if len(a.lowered) != 0 || len(a.logs) != 1 {
			t.Fatalf("row %d lowered %v and logged %v, want nothing and one line", i, a.lowered, a.logs)
		}
		// A row that reached a record names its seat; a list that failed names no seat.
		if named := strings.Contains(a.logs[0], "seat "+requestPassSeat); named != (tc.listErr == nil) {
			t.Errorf("row %d logged %q; names the seat = %v, want %v", i, a.logs[0], named, tc.listErr == nil)
		}
	}
}

// TestSandboxRequestPassRefusedOnce logs a refusal again only after a pass that did not list the seat.
func TestSandboxRequestPassRefusedOnce(t *testing.T) {
	t.Parallel()
	a := &requestPassAnswers{recs: requestPassRecord(), live: noSession, marker: markerSet, lowerErr: fmt.Errorf("%w: not a seat", errSandboxRequestRefused)}
	p := a.pass()
	p.run()
	p.run()
	a.recs = nil
	p.run()
	a.recs = requestPassRecord()
	p.run()
	if len(a.lowered) != 3 || len(a.logs) != 2 || !strings.Contains(a.logs[1], "refused") {
		t.Fatalf("checked %d times and logged %v, want three checks and the refusal logged again", len(a.lowered), a.logs)
	}
}

func TestSandboxRequestPassRetry(t *testing.T) {
	t.Parallel()
	a := &requestPassAnswers{recs: requestPassRecord(), live: noSession, marker: markerSet, lowerErr: fmt.Errorf("refused")}
	p := a.pass()
	p.run()
	if len(a.lowered) != 1 {
		t.Fatalf("a failed lower ran %v, want once", a.lowered)
	}
	if len(a.logs) != 1 || !strings.Contains(a.logs[0], "seat "+requestPassSeat) || !strings.Contains(a.logs[0], "the next pass tries again") {
		t.Fatalf("a failed lower logged %v, want one line naming the seat and the retry", a.logs)
	}
	a.lowerErr, a.lowered = nil, nil
	p.run()
	if len(a.lowered) != 1 {
		t.Fatalf("the failed lower was not tried again: %v", a.lowered)
	}
	a.recs, a.lowered = nil, nil
	p.run()
	a.recs = requestPassRecord()
	p.run()
	if len(a.lowered) != 1 {
		t.Fatalf("a record that disappeared and returned lowered %v, want once", a.lowered)
	}
}

func TestSandboxRequestPassGoneSandbox(t *testing.T) {
	t.Parallel()
	passes := 0
	marker := func(string, string) (bool, error) {
		passes++
		if passes < 3 {
			return false, errors.New(`asking sandbox gt-abc for its ended marker: openshell sandbox exec: exit status 1: Error: × code: 'Some requested entity was not found', message: "sandbox not found"`)
		}
		return true, nil
	}
	a := &requestPassAnswers{recs: requestPassRecord(), live: noSession, marker: marker}
	p := a.pass()
	p.run()
	p.run()
	p.run()
	if len(a.lowered) != 1 || len(a.logs) != 1 || !strings.Contains(a.logs[0], "lowered its pod's CPU request") {
		t.Fatalf("gone twice then set lowered %v and logged %v, want one lower and its line only", a.lowered, a.logs)
	}
}

func TestSandboxRequestPassMarkerErrorLogs(t *testing.T) {
	t.Parallel()
	for i, err := range []error{
		errors.New(`openshell sandbox exec: exit status 1: Error: command failed`),
		errors.New(`gateway "gw" not found`),
		errors.New(`openshell sandbox exec: context deadline exceeded`),
	} {
		a := &requestPassAnswers{recs: requestPassRecord(), live: noSession, marker: func(string, string) (bool, error) { return false, err }}
		a.pass().run()
		if len(a.lowered) != 0 || len(a.logs) != 1 || !strings.Contains(a.logs[0], "seat "+requestPassSeat+": cannot read its ended marker") {
			t.Fatalf("row %d lowered %v and logged %v, want nothing and one marker line naming the seat", i, a.lowered, a.logs)
		}
	}
}
