package cmd

import (
	"context"
	"go/ast"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/nudge"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

func TestCalculateEffectiveTimeout(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		timeout     string
		backoffBase string
		backoffMult int
		backoffMax  string
		idleCycles  int
		want        time.Duration
		wantErr     bool
	}{
		{
			name:    "simple timeout 60s",
			timeout: "60s",
			want:    60 * time.Second,
		},
		{
			name:    "simple timeout 5m",
			timeout: "5m",
			want:    5 * time.Minute,
		},
		{
			name:        "backoff base only, idle=0",
			timeout:     "60s",
			backoffBase: "30s",
			idleCycles:  0,
			want:        30 * time.Second,
		},
		{
			name:        "backoff with idle=1, mult=2",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMult: 2,
			idleCycles:  1,
			want:        60 * time.Second,
		},
		{
			name:        "backoff with idle=2, mult=2",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMult: 2,
			idleCycles:  2,
			want:        2 * time.Minute,
		},
		{
			name:        "backoff with max cap",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMult: 2,
			backoffMax:  "5m",
			idleCycles:  10, // Would be 30s * 2^10 = ~8.5h but capped at 5m
			want:        5 * time.Minute,
		},
		{
			name:        "backoff overflow guard: idle=34 with max cap",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMult: 2,
			backoffMax:  "5m",
			idleCycles:  34, // 30s * 2^34 overflows int64; must clamp to 5m
			want:        5 * time.Minute,
		},
		{
			name:        "backoff base exceeds max",
			timeout:     "60s",
			backoffBase: "8m",
			backoffMax:  "5m",
			want:        5 * time.Minute,
		},
		{
			// The deacon formula's 15m cap outlived the 10m agent tool-call
			// limit, so every capped wait was backgrounded (claude-9jq).
			name:        "backoff max above the single-wait bound is clamped",
			timeout:     "60s",
			backoffBase: "60s",
			backoffMult: 2,
			backoffMax:  "15m",
			idleCycles:  7,
			want:        9 * time.Minute,
		},
		{
			name:        "uncapped backoff is clamped to the single-wait bound",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMult: 2,
			idleCycles:  20,
			want:        9 * time.Minute,
		},
		{
			name:        "backoff base above the single-wait bound is clamped",
			timeout:     "60s",
			backoffBase: "15m",
			backoffMax:  "10m",
			want:        9 * time.Minute,
		},
		{
			name:    "invalid timeout",
			timeout: "invalid",
			wantErr: true,
		},
		{
			name:        "invalid backoff base",
			timeout:     "60s",
			backoffBase: "invalid",
			wantErr:     true,
		},
		{
			name:        "invalid backoff max",
			timeout:     "60s",
			backoffBase: "30s",
			backoffMax:  "invalid",
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bo := awaitSignalBackoff{timeout: tt.timeout, base: tt.backoffBase, mult: tt.backoffMult, max: tt.backoffMax}
			if tt.backoffMult == 0 {
				bo.mult = 2 // default
			}

			got, err := bo.effectiveTimeout(tt.idleCycles)
			if (err != nil) != tt.wantErr {
				t.Errorf("calculateEffectiveTimeout() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("calculateEffectiveTimeout() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Without --backoff-max, 30s * 2^idle wrapped negative at idle 29 and to 0
// from idle 54, so every wait expired at once and the patrol spun.
func TestEffectiveTimeoutNoMaxDoesNotOverflow(t *testing.T) {
	t.Parallel()
	bo := awaitSignalBackoff{base: "30s", mult: 2}
	for _, idle := range []int{28, 29, 30, 54, 100} {
		got, err := bo.effectiveTimeout(idle)
		if err != nil {
			t.Fatalf("effectiveTimeout(%d) error = %v", idle, err)
		}
		if got != awaitSignalMaxWait {
			t.Errorf("effectiveTimeout(%d) = %v, want %v", idle, got, awaitSignalMaxWait)
		}
	}

	// A --backoff-max too large for another multiply must not wrap either.
	huge := awaitSignalBackoff{base: "30s", mult: 2, max: "2562047h"}
	for _, idle := range []int{40, 54, 100} {
		got, err := huge.effectiveTimeout(idle)
		if err != nil {
			t.Fatalf("huge max: effectiveTimeout(%d) error = %v", idle, err)
		}
		if got != awaitSignalMaxWait {
			t.Errorf("huge max: effectiveTimeout(%d) = %v, want %v", idle, got, awaitSignalMaxWait)
		}
	}
}

// backoffTimeout is the layer that guards the overflow; effectiveTimeout's
// final clamp would mask a wrapped value only if it came out above the bound,
// so assert the guard's own result: a positive duration that stops at the
// limit instead of wrapping.
func TestBackoffTimeoutOverflowGuard(t *testing.T) {
	t.Parallel()
	const hugeMax = 2562047 * time.Hour // near math.MaxInt64 nanoseconds

	tests := []struct {
		name string
		bo   awaitSignalBackoff
		idle []int
		want time.Duration
	}{
		{
			name: "no max stops at the single-wait bound",
			bo:   awaitSignalBackoff{base: "30s", mult: 2},
			idle: []int{28, 29, 30, 54, 100},
			want: awaitSignalMaxWait,
		},
		{
			name: "huge max stops at max when another multiply would overflow",
			bo:   awaitSignalBackoff{base: "30s", mult: 2, max: hugeMax.String()},
			idle: []int{40, 54, 100},
			want: hugeMax,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for _, idle := range tt.idle {
				got, err := tt.bo.backoffTimeout(idle)
				if err != nil {
					t.Fatalf("backoffTimeout(%d) error = %v", idle, err)
				}
				if got <= 0 {
					t.Errorf("backoffTimeout(%d) = %v, wrapped non-positive", idle, got)
				}
				if got != tt.want {
					t.Errorf("backoffTimeout(%d) = %v, want %v", idle, got, tt.want)
				}
			}
		})
	}
}

func TestAwaitSignalResult(t *testing.T) {
	t.Parallel()
	// Test that result struct marshals correctly
	result := AwaitSignalResult{
		Reason:  "signal",
		Elapsed: 5 * time.Second,
		Signal:  "[12:34:56] + gt-abc created · New issue",
	}

	if result.Reason != "signal" {
		t.Errorf("expected reason 'signal', got %q", result.Reason)
	}
	if result.Signal == "" {
		t.Error("expected signal to be set")
	}
}

func TestEventRelevantToRig(t *testing.T) {
	t.Parallel()
	// Shapes below are copied from a live ~/gt/.events.jsonl, which is what an
	// idle rig's witness was being woken by (gt-qwfp).
	tests := []struct {
		name  string
		line  string
		rig   string
		want  bool
		notes string
	}{
		{
			name: "own rig actor wakes",
			line: `{"type":"done","actor":"om/polecats/garnet","payload":{"bead":"om-1"}}`,
			rig:  "om", want: true,
		},
		{
			name: "bare rig actor wakes",
			line: `{"type":"session_start","actor":"om","payload":{}}`,
			rig:  "om", want: true,
		},
		{
			name: "another rig's polecat is skipped",
			line: `{"type":"done","actor":"gastown/polecats/garnet","payload":{"bead":"gt-2bj"}}`,
			rig:  "om", want: false,
			notes: "the exact cross-rig wake that kept om patrolling at full effort",
		},
		{
			name: "dog nudge to the deacon is skipped",
			line: `{"type":"nudge","actor":"dog","payload":{"reason":"DOG_DONE: compactor-dog check-only","rig":"","target":"deacon"}}`,
			rig:  "om", want: false,
		},
		{
			name: "mail addressed to my rig wakes",
			line: `{"type":"mail","actor":"mayor/","payload":{"subject":"Deacon line rejected","to":"om/witness"}}`,
			rig:  "om", want: true,
		},
		{
			name: "mail addressed to another rig is skipped",
			line: `{"type":"mail","actor":"mayor/","payload":{"subject":"Deacon line rejected","to":"gastown/witness"}}`,
			rig:  "om", want: false,
		},
		{
			name: "nudge targeting my rig wakes",
			line: `{"type":"nudge","actor":"mayor","payload":{"reason":"wake up","rig":"","target":"om/witness"}}`,
			rig:  "om", want: true,
		},
		{
			name: "sling targeting my polecat wakes",
			line: `{"type":"sling","actor":"mayor","payload":{"bead":"om-hd2","target":"om/polecats/jasper"}}`,
			rig:  "om", want: true,
		},
		{
			name: "spawn in my rig wakes",
			line: `{"type":"spawn","actor":"gt","payload":{"polecat":"jasper","rig":"om"}}`,
			rig:  "om", want: true,
		},
		{
			name: "spawn in another rig is skipped",
			line: `{"type":"spawn","actor":"gt","payload":{"polecat":"flint","rig":"gastown"}}`,
			rig:  "om", want: false,
		},
		{
			name: "town-scoped nudge without a rig target is skipped",
			line: `{"type":"nudge","actor":"dog","payload":{"reason":"DOG_DONE","rig":"","target":"deacon"}}`,
			rig:  "om", want: false,
		},
		{
			name: "town-wide boot wakes only a town scope",
			line: `{"type":"boot","actor":"gt","payload":{"rig":"town","agents":[]}}`,
			rig:  "om", want: false,
		},
		{
			name: "empty rig accepts anything",
			line: `{"type":"done","actor":"gastown/polecats/garnet","payload":{}}`,
			rig:  "", want: true,
		},
		{
			name: "empty rig accepts an unparseable line",
			line: `not json at all`,
			rig:  "", want: true,
		},
		{
			name: "unparseable line is skipped under a rig scope",
			line: `not json at all`,
			rig:  "om", want: false,
		},
		{
			name: "trailing slash on a town actor is not my rig",
			line: `{"type":"mail","actor":"mayor/","payload":{"to":"mayor/"}}`,
			rig:  "om", want: false,
		},
		{
			name: "missing payload does not panic",
			line: `{"type":"done","actor":"dog"}`,
			rig:  "om", want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := eventRelevantToRig(tt.line, tt.rig); got != tt.want {
				t.Errorf("eventRelevantToRig(%s, %q) = %v, want %v", tt.line, tt.rig, got, tt.want)
			}
		})
	}
}

func TestAddressInRig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		addr, rig string
		want      bool
	}{
		{"om", "om", true},
		{"om/witness", "om", true},
		{"om/polecats/jasper", "om", true},
		{"mayor/", "om", false},
		{"gastown/witness", "om", false},
		// Prefix boundary: a longer rig name must not match a shorter one.
		{"beads/witness", "be", false},
		{"om2/witness", "om", false},
		{"", "om", false},
		{"om", "", false},
	}

	for _, tt := range tests {
		if got := addressInRig(tt.addr, tt.rig); got != tt.want {
			t.Errorf("addressInRig(%q, %q) = %v, want %v", tt.addr, tt.rig, got, tt.want)
		}
	}
}

// awaitSignalCountingBeads is a beads.Client that records every read or write,
// so a test can prove await-signal's wait never reaches an agent bead.
type awaitSignalCountingBeads struct {
	beads.Client
	calls int
}

func (c *awaitSignalCountingBeads) Show(string) (*beads.Issue, error) {
	c.calls++
	return &beads.Issue{}, nil
}

func (c *awaitSignalCountingBeads) Update(string, beads.UpdateOptions) error {
	c.calls++
	return nil
}

// TestAgentBeadRetireAwaitSignalNoBead: an await-signal whose wait returns a
// signal returns that result and touches no agent-bead client. The fake is
// wired through the db seam, so a read of the idle labels or a write of the
// backoff window or heartbeat would raise calls; the wait must leave it at
// zero (gt-00adnt).
func TestAgentBeadRetireAwaitSignalNoBead(t *testing.T) {
	t.Parallel()
	fake := &awaitSignalCountingBeads{Client: beadsfake.New()}
	r := awaitSignalRun{
		backoff:     awaitSignalBackoff{timeout: "1ms", mult: 2},
		quiet:       true,
		db:          func(string) beads.Client { return fake },
		out:         io.Discard,
		eventRig:    func(string, string) string { return "" },
		drainNudges: func(string) []nudge.QueuedNudge { return nil },
		wait: func(context.Context, string, string) (*AwaitSignalResult, error) {
			return &AwaitSignalResult{Reason: "signal", Signal: "WAKE"}, nil
		},
	}
	if err := r.run(t.TempDir()); err != nil {
		t.Fatalf("await-signal: %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("await-signal made %d agent-bead call(s), want none", fake.calls)
	}
}

// TestAgentBeadRetireAwaitSignalCallsNoBead scans molecule_await_signal.go so a
// client call added back to the wait fails here, where no behavioral test can
// see it: the NoBead fake is reachable only once the wait reads it (gt-00adnt).
func TestAgentBeadRetireAwaitSignalCallsNoBead(t *testing.T) {
	t.Parallel()
	repoRoot := modroot.Root(t)
	file, err := gosrc.For(repoRoot).Parse(filepath.Join(repoRoot, "internal", "cmd", "molecule_await_signal.go"), 0)
	if err != nil {
		t.Fatalf("parse molecule_await_signal.go: %v", err)
	}
	retired := map[string]bool{"getAgentLabels": true, "setAgentBackoffUntil": true, "setAgentIdleCycles": true, "updateAgentHeartbeat": true, "clearAgentBackoffUntil": true, "agentBeadsDB": true}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && retired[id.Name] {
			found = append(found, id.Name)
		}
		return true
	})
	if len(found) > 0 {
		t.Errorf("molecule_await_signal.go still names %s; the wait must touch no agent bead", strings.Join(found, ", "))
	}
}

// envSlice turns KEY=VALUE pairs into a map; a later pair wins, as exec's
// environment does.
func envSlice(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}
