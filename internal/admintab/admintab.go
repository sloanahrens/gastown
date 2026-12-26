// Package admintab classifies a terminal screen for the admin commands
// watcher: whether it needs the operator, is idle at a shell prompt, or runs.
package admintab

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jonboulle/clockwork"
)

// Kind is what a screen asks of the operator, or Running when it asks none.
type Kind string

const (
	// NeedsPassword waits for a password, passphrase, code, username or token.
	NeedsPassword Kind = "NeedsPassword"
	// NeedsYes is a confirmation prompt waiting for yes.
	NeedsYes Kind = "NeedsYes"
	// Idle is a shell prompt with no command running.
	Idle Kind = "Idle"
	// Running is any screen that is not one of the above.
	Running Kind = "Running"
)

// State is the classification of a screen. Exit is the last EXIT=<n> number
// among the last three non-blank lines, set only for Idle; nil when none.
type State struct {
	Kind Kind
	Exit *int
}

var (
	passwordWords = []string{
		"password", "passphrase", "verification code",
		"authorization code", "username for", "token",
	}
	yesWords = []string{"type yes", "type exactly 'yes'", "[y/n]", "(yes/no)"}
	exitRE   = regexp.MustCompile(`\bEXIT=([0-9]+)\b`)
)

// Classify reads the end of the last non-blank line of screen. It is pure:
// it reads no files, environment or clock.
func Classify(screen string) State {
	lines := nonBlankLines(screen)
	if len(lines) == 0 {
		return State{Kind: Running}
	}
	prompt := lines[len(lines)-1]
	if strings.HasSuffix(prompt, "':") && len(lines) >= 2 {
		prompt = lines[len(lines)-2] + prompt
	}
	lower := strings.ToLower(prompt)
	if strings.HasSuffix(prompt, ":") && containsAny(lower, passwordWords) {
		return State{Kind: NeedsPassword}
	}
	if endsWithAny(prompt, ":?])") && containsAny(lower, yesWords) {
		return State{Kind: NeedsYes}
	}
	switch prompt[len(prompt)-1] {
	case '$', '#':
		return idleState(lines)
	case '%':
		if len(prompt) >= 2 && isDigit(prompt[len(prompt)-2]) {
			return State{Kind: Running}
		}
		return idleState(lines)
	}
	return State{Kind: Running}
}

// nonBlankLines drops trailing whitespace and empty or space-only lines.
func nonBlankLines(screen string) []string {
	var lines []string
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// idleState finds the last EXIT=<n> in the last three non-blank lines;
// a number too large for int is ignored.
func idleState(lines []string) State {
	st := State{Kind: Idle}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	for _, line := range lines {
		for _, m := range exitRE.FindAllStringSubmatch(line, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			st.Exit = &n
		}
	}
	return st
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func endsWithAny(s, set string) bool {
	return s != "" && strings.IndexByte(set, s[len(s)-1]) >= 0
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

const alertInterval, maxAlerts = 60 * time.Second, 5

// Watch writes WATCHING <kind> to out at start, then one line on each tick
// where Classify reports a state change; it returns when ctx ends or ticks
// closes. While the screen needs the operator it rings alert on prompt appearance
// and every alertInterval, up to maxAlerts times per prompt, printing ALERT FAILED on failure.
func Watch(ctx context.Context, readScreen func() string, out io.Writer, ticks <-chan time.Time, alert func() error, clk clockwork.Clock) {
	prev := Classify(readScreen())
	fmt.Fprintf(out, "WATCHING %s\n", prev.Kind)
	rings := 0
	var timer clockwork.Timer
	var timerC <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer, timerC = nil, nil
		}
	}
	defer stopTimer()
	ring := func() {
		rings++
		if rings < maxAlerts {
			timer = clk.NewTimer(alertInterval)
			timerC = timer.Chan()
		}
		if err := alert(); err != nil {
			fmt.Fprintln(out, "ALERT FAILED")
		}
	}
	if needsOperator(prev.Kind) {
		ring()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
		case <-timerC:
			timer, timerC = nil, nil
			ring()
			continue
		}
		cur := Classify(readScreen())
		changed := cur.Kind != prev.Kind || (cur.Exit == nil) != (prev.Exit == nil) ||
			(cur.Exit != nil && *cur.Exit != *prev.Exit)
		if !changed {
			continue
		}
		fmt.Fprintln(out, changeLine(cur))
		if !needsOperator(cur.Kind) || cur.Kind != prev.Kind {
			stopTimer()
			rings = 0
			if needsOperator(cur.Kind) {
				ring()
			}
		}
		prev = cur
	}
}

func needsOperator(k Kind) bool { return k == NeedsPassword || k == NeedsYes }

func changeLine(st State) string {
	switch st.Kind {
	case NeedsPassword:
		return "NEEDS THE OPERATOR: password"
	case NeedsYes:
		return "NEEDS THE OPERATOR: typed yes"
	case Idle:
		if st.Exit == nil {
			return "FINISHED: at the shell"
		}
		return fmt.Sprintf("FINISHED: at the shell EXIT=%d", *st.Exit)
	default:
		return "ANSWERED: running"
	}
}
