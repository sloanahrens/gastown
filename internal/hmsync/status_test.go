package hmsync

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testdata/status.json models the per-source fields `hm status --json` reports,
// trimmed to three sources with placeholder rig names; it is not a live capture,
// since running hm is out of scope for gt-z6qre.14.
const statusFixture = "testdata/status.json"

func TestParseStatusReadsTheFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(statusFixture)
	if err != nil {
		t.Fatalf("reading the fixture: %v", err)
	}
	got, err := ParseStatus(data)
	if err != nil {
		t.Fatalf("ParseStatus: %v", err)
	}
	want := []Source{
		{Source: "github", Rig: "alpha", Configured: true},
		{Source: "gitlab", Rig: "beta", Configured: true, Stale: true},
		{Source: "forgejo", Rig: "gamma", Stale: true, Failing: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseStatus = %+v, want %+v", got, want)
	}
}

func TestParseStatusIgnoresKeysItDoesNotDecideOn(t *testing.T) {
	t.Parallel()
	data := []byte(`{"generated_at":"2026-10-29T19:00:00Z","sources":[` +
		`{"source":"github","rig":"alpha","configured":true,"age":42,"extra":{"x":1}}]}`)
	got, err := ParseStatus(data)
	if err != nil {
		t.Fatalf("ParseStatus: %v", err)
	}
	want := []Source{{Source: "github", Rig: "alpha", Configured: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseStatus = %+v, want %+v", got, want)
	}
}

func TestParseStatusAcceptsNoSources(t *testing.T) {
	t.Parallel()
	got, err := ParseStatus([]byte(`{"sources":[]}`))
	if err != nil {
		t.Fatalf("ParseStatus: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ParseStatus = %+v, want no sources", got)
	}
}

func TestParseStatusRejectsUnreadableStatus(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"empty input":            "",
		"truncated json":         `{"sources":[`,
		"not json":               "no status here",
		"the whole doc null":     `null`,
		"top-level array":        `[{"source":"github"}]`,
		"no sources key":         `{"generated_at":"2026-10-29T19:00:00Z"}`,
		"empty object":           `{}`,
		"sources null":           `{"sources":null}`,
		"sources is a string":    `{"sources":"none"}`,
		"sources is an object":   `{"sources":{"github":{}}}`,
		"sources holds a number": `{"sources":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseStatus([]byte(in))
			if err == nil {
				t.Fatalf("ParseStatus(%q) = %+v, want an error", in, got)
			}
		})
	}
}

func TestProblemsReturnsWhatTheReportLists(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   string
		want []string
	}{
		"lists problems in order": {
			in:   `{"sources":[],"problems":["1445 chunks unembedded for 59m0s","index behind"]}`,
			want: []string{"1445 chunks unembedded for 59m0s", "index behind"},
		},
		"no problems key":       {in: `{"sources":[]}`},
		"empty problems list":   {in: `{"problems":[]}`},
		"problems are not text": {in: `{"problems":[{"text":"index behind"}]}`},
		"output does not parse": {in: `{"problems":["index behind"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := Problems([]byte(tc.in)); !slices.Equal(got, tc.want) {
				t.Fatalf("Problems(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestAlertKeyIsPinned(t *testing.T) {
	t.Parallel()
	if AlertKey != "hmsync:stale" {
		t.Fatalf("AlertKey = %q, want %q: the patrol and the alert store address one key", AlertKey, "hmsync:stale")
	}
}

func TestEvaluate(t *testing.T) {
	t.Parallel()
	stale := Source{Source: "github", Rig: "alpha", Configured: true, Stale: true}
	failing := Source{Source: "gitlab", Rig: "beta", Configured: true, Failing: true}
	staleAndFailing := Source{Source: "forgejo", Rig: "gamma", Configured: true, Stale: true, Failing: true}
	fresh := Source{Source: "github", Rig: "alpha", Configured: true}
	unconfiguredStale := Source{Source: "gitlab", Rig: "beta", Stale: true}
	unconfiguredFailing := Source{Source: "forgejo", Rig: "gamma", Failing: true}
	unconfiguredFresh := Source{Source: "forgejo", Rig: "gamma"}

	const (
		allDownDetail  = "2 stale, 2 failing, 0 fresh of 3 configured hm sources: alpha/github, beta/gitlab, gamma/forgejo"
		noSourceDetail = "no configured hm source: nothing is syncing"
	)

	sevenDown := make([]Source, 0, 7)
	for i := 1; i <= 7; i++ {
		sevenDown = append(sevenDown, Source{
			Source:     "github",
			Rig:        fmt.Sprintf("rig%d", i),
			Configured: true,
			Stale:      true,
		})
	}

	for name, tc := range map[string]struct {
		sources []Source
		active  bool
		want    Verdict
	}{
		"every configured source stale or failing raises": {
			sources: []Source{stale, failing, staleAndFailing},
			want:    Verdict{Raise: true, Detail: allDownDetail},
		},
		"an already active alert does not raise again": {
			sources: []Source{stale, failing, staleAndFailing},
			active:  true,
			want:    Verdict{Detail: allDownDetail},
		},
		"one failing source among fresh ones raises": {
			sources: []Source{fresh, failing},
			want:    Verdict{Raise: true, Detail: "0 stale, 1 failing, 1 fresh of 2 configured hm sources: beta/gitlab"},
		},
		"an active alert stays open while one configured source is down": {
			sources: []Source{stale, fresh},
			active:  true,
			want:    Verdict{Detail: "1 stale, 0 failing, 1 fresh of 2 configured hm sources: alpha/github"},
		},
		"an active alert clears when every configured source is fresh": {
			sources: []Source{fresh},
			active:  true,
			want:    Verdict{Clear: true, Detail: "0 stale, 0 failing, 1 fresh of 1 configured hm sources"},
		},
		"clearing an inactive alert is false": {
			sources: []Source{fresh},
			want:    Verdict{Detail: "0 stale, 0 failing, 1 fresh of 1 configured hm sources"},
		},
		"seven down sources name five and count the rest": {
			sources: sevenDown,
			want: Verdict{Raise: true, Detail: "7 stale, 0 failing, 0 fresh of 7 configured hm sources: " +
				"rig1/github, rig2/github, rig3/github, rig4/github, rig5/github, and 2 more"},
		},
		"unconfigured sources are ignored": {
			sources: []Source{unconfiguredStale, unconfiguredFailing, fresh},
			want:    Verdict{Detail: "0 stale, 0 failing, 1 fresh of 1 configured hm sources"},
		},
		"an unconfigured fresh source does not clear": {
			sources: []Source{unconfiguredFresh, stale},
			active:  true,
			want:    Verdict{Detail: "1 stale, 0 failing, 0 fresh of 1 configured hm sources: alpha/github"},
		},
		"no configured source raises": {
			sources: []Source{unconfiguredStale, unconfiguredFailing},
			want:    Verdict{Raise: true, Detail: noSourceDetail},
		},
		"an empty status raises": {
			want: Verdict{Raise: true, Detail: noSourceDetail},
		},
		"an active alert over no configured source stays raised": {
			sources: []Source{unconfiguredStale},
			active:  true,
			want:    Verdict{Detail: noSourceDetail},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := Evaluate(tc.sources, tc.active)
			if got != tc.want {
				t.Fatalf("Evaluate(%+v, %v) = %+v, want %+v", tc.sources, tc.active, got, tc.want)
			}
			if strings.Contains(got.Detail, "\n") {
				t.Errorf("Detail %q spans more than one line", got.Detail)
			}
		})
	}
}
