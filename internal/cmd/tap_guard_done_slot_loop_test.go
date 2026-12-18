package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// doneSlotLoopCase is one command of this guard's own corpus and the verdict it
// has. The parsed-tokens property test judges every one of them, so the two
// readings cannot drift on a shape this guard was built around.
type doneSlotLoopCase struct {
	name    string
	command string
	blocked bool
}

// doneSlotLoopCases is this guard's own corpus: the incident's shapes, the zsh
// loop forms, the wrappers, the file-written heredocs, and the prose and
// one-shot commands that must stay allowed.
var doneSlotLoopCases = []doneSlotLoopCase{
	// The incident: a slot-polling loop that re-ran gt done whenever the
	// slot read free (ruby, /tmp/gtpnkd-retry.sh, 2026-09-17).
	{"slot poll loop re-running gt done", `for i in $(seq 1 300); do if gt slot status | grep -q free; then gt done; fi; done`, true},
	{"while true gt done", "while true; do gt done; sleep 5; done", true},
	{"until slot free", "until gt slot status | grep -q free; do sleep 5; done", true},
	{"for range gt done", "for i in 1 2 3; do gt done --status DEFERRED; done", true},
	{"loop over rigs polling the slot", "for r in gastown beads; do gt slot status; done", true},
	{"while read re-running gt done", "while read -r x; do gt done; done < /tmp/beads", true},
	{"nested loop", "for i in 1 2; do for j in a b; do gt done; done; done", true},

	// zsh repeat and foreach run their body a count or a list of times
	// with no `done` to close them (gt-yjep0). The body is the braced
	// group, or the rest of the line, or the words up to `end`.
	{"zsh repeat with a braced gt done", "repeat 20 { gt done; sleep 60 }", true},
	{"zsh repeat gt done on the line", "repeat 20 gt done", true},
	{"zsh repeat polling the slot", "repeat 5 gt slot status", true},
	{"zsh repeat behind then", "if true; then repeat 20 gt done; fi", true},
	{"zsh repeat in a brace group", "{ repeat 3 gt done; }", true},
	{"zsh foreach gt done", "foreach f (a b c); gt done; end", true},
	{"zsh foreach slot poll", "foreach r (gastown beads) gt slot status; end", true},

	// The loop word sits behind a leading assignment, which the shell
	// evaluates and discards before it runs the command. A substitution
	// assignment spans every token of its substitution, so skipping one
	// token per assignment reads the substitution's text as the command
	// and the repeat goes unjudged (gt-pnly6).
	{"zsh repeat behind a plain assignment", "y=1 repeat 3 gt done", true},
	{"zsh repeat behind a substitution assignment", "y=$(echo a b) repeat 3 gt done", true},
	// A substitution that closes in a later segment (its `;` splits this
	// one) opens with the command word inside it, which is the loop keyword
	// or repeater the rule reads (gt-9ujo2).
	{"substitution opened by a for loop", "y=$(for i in 1 2; do gt done; done)", true},
	{"substitution opened by a while loop", "y=$(while true; do gt done; done)", true},
	{"substitution opened by a zsh repeat", "y=$(repeat 3 gt done; true)", true},
	{"substitution opened by a command with no loop", "y=$(echo hi; gt done)", false},
	{"substitution opened by a backticked for loop", "y=`for i in 1 2; do gt done; done; true`", true},

	// The other shapes zsh accepts, and the modifiers that prefix them
	// (gt-ezhf4). Each was verified to loop in zsh.
	{"zsh repeat of an && list", "repeat 20 make lint && gt done", true},
	{"zsh repeat of a pipeline", "repeat 20 echo hi | gt done", true},
	{"zsh repeat do block", "repeat 3 do gt done; done", true},
	{"zsh repeat do block, gate after another command", "repeat 3 do echo hi; gt done; done", true},
	{"zsh repeat do block around a for", "repeat 3 do for i in 1; do echo hi; done; gt done; done", true},
	{"zsh repeat do block around a repeat do block", "repeat 3 do repeat 2 do echo hi; done; gt done; done", true},
	{"zsh foreach braced", "foreach f (a b c) { gt done }", true},
	{"zsh foreach, gate after a nested foreach", "foreach a (1 2); foreach b (3 4); echo hi; end; gt done; end", true},
	{"noglob repeat", "noglob repeat 20 gt done", true},
	{"nocorrect repeat", "nocorrect repeat 20 gt done", true},
	{"builtin repeat", "builtin repeat 20 gt done", true},
	{"exec repeat", "exec repeat 20 gt done", true},
	{"noglob foreach", "noglob foreach f (a b); gt done; end", true},
	{"time then noglob repeat", "time noglob repeat 20 gt done", true},
	{"repeat of a noglob gate", "repeat 20 noglob gt done", true},

	// zsh `for` with no `do`: a braced body, or the short form that runs
	// one sublist per word. No `done` closes these, so the zsh walk judges
	// their bodies (gt-yx8jn).
	{"zsh for paren list, braced gt done", "for f (a b) { gt done }", true},
	{"zsh for paren list, short-form gt done", "for f (a b) gt done", true},
	{"zsh for in-list, braced gt done", "for f in a b; { gt done }", true},
	{"zsh for in-list, short-form gt done", "for f in a b; gt done", true},
	{"zsh for short form, gt done after an && list", "for f (a b) make lint && gt done", true},
	{"zsh for short form slot poll", "for r (gastown beads) gt slot status", true},
	{"zsh for paren list do block closed", "for f (a b) do gt done; done", true},
	{"zsh for in-list gate after a pipe inside a substitution", "for f in $(git diff | head -3); gt done", true},
	{"zsh for paren list gate after a pipe inside a substitution", "for f ($(git diff | head -3)) gt done", true},
	{"zsh for paren list with a substitution before the gate", "for f (a $(seq 3) b) gt done", true},

	// A keyword that follows then/do/else or an opening brace or paren
	// starts a loop as surely as one that starts the line (deep-review
	// gt-dilqk).
	{"loop behind then", "if true; then for i in 1 2 3; do gt done && break; sleep 30; done; fi", true},
	{"loop in a background subshell", "(while true; do gt slot status; sleep 5; done) &", true},
	{"loop in a brace group", "{ until gt done; do sleep 5; done; }", true},
	{"xargs behind then", "if true; then xargs -I{} gt done; fi", true},
	// segmentCommandWord now steps over timeout, so the gt done behind it
	// is the command the repeater runs.
	{"xargs running a timeout-wrapped gt done", "seq 1 300 | xargs -I{} timeout 5 gt done", true},
	{"watch in a subshell", "(watch gt slot status)", true},
	{"loop behind else", "if false; then :; else while true; do gt done; done; fi", true},

	// A case-arm pattern is not the command word: the loop behind it is
	// (gt-vjrpj).
	{"loop behind a later case arm", "case $x in a) true ;; b) for i in 1 2 3; do gt done; done ;; esac", true},
	{"loop behind a wildcard case arm", "case $x in a) true ;; *) while true; do gt done; sleep 5; done ;; esac", true},
	{"loop behind the first case arm", "case $x in a) for i in 1 2 3; do gt done; done ;; esac", true},
	{"loop behind an alternation case arm", "case $x in a|b) until gt done; do sleep 5; done ;; esac", true},
	{"slot poll behind a case arm", "case $x in a) true ;; b) while true; do gt slot status; done ;; esac", true},
	{"xargs behind a case arm", "case $x in a) true ;; b) seq 1 5 | xargs gt done ;; esac", true},

	// Repeat wrappers, whose payload tokenizes as one quoted token.
	{"xargs gt done", "seq 1 300 | xargs -I{} bash -c 'gt done'", true},
	{"xargs gt slot", "seq 1 300 | xargs -I{} gt slot status", true},
	{"xargs with a separate-value flag", "seq 1 300 | xargs -n 1 gt done", true},
	{"xargs with two flags before the payload", "seq 1 300 | xargs -0 -I{} gt slot status", true},
	{"watch the slot", "watch gt slot status", true},
	{"watch with an interval", "watch -n 5 gt slot status", true},
	{"watch gt done", "watch gt done", true},
	{"watch a shell payload", "watch -n 5 bash -c 'gt done'", true},
	{"xargs a shell payload", "seq 1 300 | xargs -I{} sh -c 'gt done'", true},

	// A redirection ahead of the command is setup, not the command, so the
	// loop or repeater behind it is judged exactly as the plain line is
	// (gt-cwi1q).
	{"loop behind a redirection", "2>/dev/null for i in 1 2; do gt done; done", true},
	{"loop behind a separate-target redirection", "2> /dev/null while true; do gt done; sleep 5; done", true},
	{"xargs behind a redirection", "seq 1 5 | 2>/dev/null xargs gt done", true},
	{"zsh repeat behind a redirection", "2>/dev/null repeat 20 gt done", true},
	{"tee-written script behind a redirection", "2>/dev/null tee /tmp/retry.sh <<'EOF'\nwhile true; do gt done; done\nEOF", true},

	// A heredoc written to a file: how the incident's script was authored.
	{"heredoc-written retry script", "cat > /tmp/retry.sh <<'EOF'\nfor i in $(seq 1 300); do gt done; done\nEOF", true},
	{"heredoc-written script, redirect on the right", "cat <<'EOF' > /tmp/retry.sh\nwhile true; do gt done; sleep 5; done\nEOF", true},
	{"tee-written script", "tee /tmp/retry.sh <<'EOF'\nuntil gt slot status | grep -q free; do sleep 1; done\nEOF", true},
	{"heredoc piped into tee", "cat <<'EOF' | tee /tmp/retry.sh\nwhile true; do gt done; sleep 5; done\nEOF", true},
	{"heredoc-written script with a repeater", "cat > /tmp/retry.sh <<'EOF'\nseq 1 300 | xargs -I{} gt done\nEOF", true},

	// Allowed: `gt done` is the sanctioned path and must never trip this.
	{"gt done alone", "gt done", false},
	{"gt done with a target", "gt done --target main", false},
	{"gt done behind a redirection", "2>/dev/null gt done", false},
	{"loop that never runs the gate behind a redirection", "2>/dev/null for f in a b; do echo $f; done", false},
	{"gt slot status alone", "gt slot status", false},
	{"gt slot run wrapped suite", "gt slot run --role gastown/granite -- env GT_TEST_DOCKER=1 go test ./internal/beads/ -run TestOne", false},
	{"gt done after a closed loop, semicolon", `for f in a b; do gofmt -w "$f"; done; gt done`, false},
	{"gt done after a closed loop, &&", `for f in a b; do gofmt -w "$f"; done && gt done`, false},
	{"gt done before a loop", "gt done && for f in a b; do echo $f; done", false},
	{"loop with no gate command", "while read -r x; do bd close \"$x\"; done < list", false},
	{"for loop over files", `for f in $(git diff --name-only); do gofmt -w "$f"; done`, false},
	{"a quoted for is not a block", `grep -rn "for" --include="*.go" .`, false},
	{"zsh repeat with a closed body and a sanctioned gt done", "repeat 3 { echo hi; }; gt done", false},
	{"zsh repeat with no gate command", "repeat 3 gofmt -l", false},
	{"zsh repeat with no gate command, braced", "repeat 3 { gofmt -l; echo hi }", false},
	{"zsh foreach with no gate command", "foreach f (a b); echo $f; end", false},
	{"zsh repeat word as an argument", "echo repeat 20 gt done", false},
	{"zsh repeat do block closed before a sanctioned gt done", "repeat 3 do echo hi; done; gt done", false},
	{"zsh repeat do block around a nested block, closed before gt done", "repeat 3 do repeat 2 do echo hi; done; done; gt done", false},
	{"zsh repeat do block never closed", "repeat 3 do gt done", false},
	{"zsh foreach braced, closed before a sanctioned gt done", "foreach f (a b) { echo hi }; gt done", false},
	{"zsh foreach nest closed before a sanctioned gt done", "foreach a (1 2); foreach b (3 4); echo hi; end; end; gt done", false},
	{"zsh for braced, closed before a sanctioned gt done", "for f (a b) { echo hi }; gt done", false},
	{"zsh for in-list braced, closed before a sanctioned gt done", "for f in a b; { echo hi }; gt done", false},
	{"zsh for short form with no gate command", "for f (a b) echo hi; gt done", false},
	{"zsh for in-list short form with no gate command", "for f in a b; echo hi; gt done", false},
	{"zsh for in-list with no body after the list", "for f in a b;", false},
	{"zsh for paren list with no body", "for f (a b)", false},
	{"zsh for paren list never closed", "for f (a b gt done", false},
	{"noglob with a sanctioned gt done", "noglob gt done", false},
	{"noglob repeat that never runs the gate", "noglob repeat 3 gofmt -l", false},
	{"seq with no gate command", "seq 1 5", false},
	{"xargs with no gate command", "seq 1 5 | xargs -I{} echo {}", false},
	{"timeout around a single gt done is not a loop", "timeout 300 gt done", false},

	// A case arm that holds no gate loop is not flagged, and a gate after
	// the case is the sanctioned one (gt-vjrpj).
	{"case arm with a loop that has no gate", "case $x in a) true ;; b) for f in 1 2; do echo $f; done ;; esac", false},
	{"first case arm with a loop that has no gate", "case $x in a) for f in 1 2; do echo $f; done ;; esac", false},
	{"case arm with a single gt done", "case $x in a) true ;; b) gt done ;; esac", false},
	{"case arm closed loop then gt done", "case $x in a) true ;; b) for f in 1 2; do echo $f; done; gt done ;; esac", false},

	// A repeat wrapper is judged on its OWN payload. The gate after the
	// pipeline runs once, and a pipeline that merely names the gate in an
	// argument is a search pattern, not an invocation (gt-7dxw review).
	{"xargs pipeline followed by the sanctioned gt done", `git diff --name-only | xargs gofmt -w && gt done`, false},
	{"xargs reading code that names the gate", `rg -l Foo | xargs grep -n "gt slot"`, false},
	{"xargs pipeline before a commit message naming the gate", `seq 1 5 | xargs gofmt -l; git commit -m "fix gt done retry message"`, false},
	{"xargs beside a mail body naming the gate", "seq 1 5 | xargs echo; gt mail send gastown/witness -s HELP --stdin <<'BODY'\ngt done failed, do not retry\nBODY", false},
	{"a closed loop followed by the sanctioned gt done", "while true; do echo hi; done && gt done", false},

	// Taking and releasing the slot is bounded work, so repeating those
	// subcommands is not a busy-wait (gt-7dxw review).
	{"sequential slot runs over packages", "for p in ./internal/a ./internal/b; do gt slot run --role gastown/pearl -- go test $p; done", false},
	{"slot reap over stale holders", "for h in a b; do gt slot reap --dry-run; done", false},

	// Prose must stay readable: a mail body or a notes file that merely
	// discusses the rule is not itself a retry loop.
	{"mail body mentioning gt done", "gt mail send gastown/witness -s \"HELP\" --stdin <<'BODY'\ngt done failed; do not retry\nBODY", false},
	{"notes file with prose", "cat > /tmp/notes.md <<'EOF'\nNever poll the slot. Run gt done once. For instance, the incident.\nEOF", false},
	{"notes file with prose starting a clause", "cat > /tmp/notes.md <<'EOF'\nDo not loop. while the gate is busy, wait; gt done is bounded.\nEOF", false},
	{"notes file with line-initial prose", "cat > /tmp/notes.md <<'EOF'\nWhile gt done waits for the slot, do not retry.\nEOF", false},
	{"notes file with a line-initial For", "cat > /tmp/notes.md <<'EOF'\nFor gt slot to free, wait; do not poll.\nEOF", false},
	{"a stderr redirect does not make the body a script", "gt mail send gastown/witness -s HELP --stdin <<'BODY' 2>/dev/null\ngt done failed; do not retry\nBODY", false},
	{"a commit-message heredoc is data", "cat <<'EOF' | git commit -F -\ngt done failed; do not retry\nEOF", false},
	{"a notes file whose prose names a loop", "cat > /tmp/notes.md <<'EOF'\nNever run a loop around gt done; the gate is what stalls.\nEOF", false},
}

// The rule and its boundaries (gt-7dxw). A loop or watcher that runs `gt done`
// or `gt slot` is refused; a single `gt done`, a loop that has already closed
// before it, and a loop that never touches the gate all pass. The count
// assertion fails a version that blocks everything or nothing.
func TestMatchesDoneSlotLoop(t *testing.T) {
	t.Parallel()
	blocked := 0
	for _, tt := range doneSlotLoopCases {
		t.Run(tt.name, func(t *testing.T) {
			tokens := shellTokenize(tt.command)
			reason, _ := matchesDoneSlotLoop(tt.command, tokens, doneSlotLoopLower(tokens))
			got := reason != ""
			if got != tt.blocked {
				t.Errorf("matchesDoneSlotLoop(%q) blocked=%v (reason %q), want %v", tt.command, got, reason, tt.blocked)
			}
			if got {
				blocked++
			}
		})
	}
	if blocked != 77 {
		t.Errorf("blocked %d of %d cases, want exactly 77", blocked, len(doneSlotLoopCases))
	}
}

// The wiring: evaluateDangerousCommand is what runTapGuardDangerous calls, and
// it must reach the rule for every role and every cwd (the incident ran from a
// polecat sandbox, but a scripted retry is never the sanctioned path for
// anyone).
// A heredoc piped into a stage that writes no file hands its body over as data,
// even when the body holds a gate loop. Only `tee FILE` / `dd of=FILE` stages
// make `cat <<EOF | …` a file write (gt-c7jiy). Judged through
// evaluateDangerousCommand, which strips the heredoc bodies the way the hook
// does; the table above calls the matcher on the raw text.
func TestDoneSlotLoopHeredocPipedIntoNonWriter(t *testing.T) {
	t.Parallel()
	const body = "while true; do gt done; sleep 5; done\nEOF"
	tests := []struct {
		name    string
		reader  string
		blocked bool
	}{
		{"tee FILE writes the body", "cat <<'EOF' | tee /tmp/retry.sh", true},
		{"tee with a flag and a FILE writes the body", "cat <<'EOF' | tee -a /tmp/retry.sh", true},
		{"timeout around tee FILE writes the body", "cat <<'EOF' | timeout 5 tee /tmp/retry.sh", true},
		{"dd of= writes the body", "cat <<'EOF' | dd of=/tmp/retry.sh", true},
		{"grep reads the body as data", "cat <<'EOF' | grep gate", false},
		{"timeout around grep reads the body as data", "cat <<'EOF' | timeout 5 grep gate", false},
		{"tee with no file writes nothing", "cat <<'EOF' | tee", false},
		{"tee with only flags writes nothing", "cat <<'EOF' | tee -a", false},
		{"dd with no of= writes nothing", "cat <<'EOF' | dd bs=1k", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			command := tt.reader + "\n" + body
			reason, _ := evaluateDangerousCommand(command, 0, noTownSession)
			if got := reason == doneSlotLoopReason; got != tt.blocked {
				t.Errorf("evaluateDangerousCommand(%q) reason = %q, blocked=%v, want %v", command, reason, got, tt.blocked)
			}
		})
	}
}

// A `done)` closes a loop inside a group, but behind `in` or a `;;` the same
// text is a case-arm pattern and stays what it was written as (gt-9ujo2).
func TestDoneSlotLoopLowerReadsDoneParen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		index   int
		want    string
	}{
		{"closing a group", "x; done) y", 2, "done"},
		{"the first case arm", "case a in done) gt done;; esac", 3, "done)"},
		{"a later case arm", "case a in b) true;; done) gt done;; esac", 7, "done)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tokens := shellTokenize(tt.command)
			if got := doneSlotLoopLower(tokens)[tt.index]; got != tt.want {
				t.Errorf("doneSlotLoopLower(%q)[%d] = %q, want %q (tokens %q)", tt.command, tt.index, got, tt.want, tokens)
			}
		})
	}
}

func TestDoneSlotLoopReachesGuard(t *testing.T) {
	t.Parallel()
	const incident = `for i in $(seq 1 300); do if gt slot status | grep -q free; then gt done; fi; done`
	reason, alt := evaluateDangerousCommand(incident, 0, noTownSession)
	if reason != doneSlotLoopReason {
		t.Fatalf("evaluateDangerousCommand(%q) reason = %q, want %q", incident, reason, doneSlotLoopReason)
	}
	if alt == "" {
		t.Error("no alternative line: the refusal must name the sanctioned path")
	}
	// A single `gt done` is the sanctioned path and must stay untouched.
	if reason, _ := evaluateDangerousCommand("gt done", 0, noTownSession); reason != "" {
		t.Errorf("evaluateDangerousCommand(\"gt done\") blocked: %q", reason)
	}
	// Nested payloads are judged the same way: the loop lives inside a
	// quoted -c argument, a command substitution, or an xargs payload, and
	// none of those is visible to the matcher on the top-level tokens alone.
	for _, nested := range []string{
		`bash -c "while true; do gt done; done"`,
		`bash -c "for i in $(seq 1 5); do gt done; done"`,
		"echo $(for i in 1 2; do gt slot status; done)",
		// An assignment's substitution that opens a loop, backticked or nested
		// in another substitution, whose close the matcher cannot see (gt-9ujo2).
		"y=`for i in 1 2; do gt done; done`",
		"y=$(echo $(for i in 1 2; do gt done; done))",
		`seq 1 300 | xargs -I{} bash -c 'gt done'`,
		"repeat 20 gt done",
		"repeat 20 { gt done; sleep 60 }",
	} {
		if reason, _ := evaluateDangerousCommand(nested, 0, noTownSession); reason != doneSlotLoopReason {
			t.Errorf("evaluateDangerousCommand(%q) reason = %q, want %q", nested, reason, doneSlotLoopReason)
		}
	}
}

// Through the real hook entry point, asserting the text a polecat actually
// receives on stderr: the block banner, the reason, and the alternative that
// names the one-shot escalation path (gt-7dxw, and the gt-pnkd ruling the
// incident produced).
func TestRunTapGuardDangerous_DoneSlotLoopRefusalText(t *testing.T) {
	t.Parallel()
	proc := fakeGuardProcess(map[string]string{
		"GT_POLECAT":      "ruby",
		"GT_ROLE":         "gastown/polecats/ruby",
		"GT_POLECAT_PATH": "/tmp/polecats/ruby",
	}, t.TempDir())

	command := `for i in $(seq 1 300); do gt done; done`
	input := `{"tool_name":"Bash","tool_input":{"command":` + jsonQuote(command) + `}}`

	var buf strings.Builder
	err := tapGuardDangerous(strings.NewReader(input), &buf, proc)
	stderr := buf.String()
	if err == nil {
		t.Fatal("the slot-polling gt done loop was allowed through the hook")
	}
	for _, want := range []string{
		"DANGEROUS COMMAND BLOCKED",
		doneSlotLoopReason,
		"run `gt done` once",
		"gt escalate -s medium",
		"No flag skips the gate",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("refusal text is missing %q:\n%s", want, stderr)
		}
	}
}

// A single `gt done` must survive the whole hook path in a polecat session:
// the rule exists to stop the loop around it, not the command itself.
func TestRunTapGuardDangerous_PlainGtDoneAllowed(t *testing.T) {
	t.Parallel()
	proc := fakeGuardProcess(map[string]string{
		"GT_POLECAT":      "ruby",
		"GT_ROLE":         "gastown/polecats/ruby",
		"GT_POLECAT_PATH": "/tmp/polecats/ruby",
	}, t.TempDir())

	input := `{"tool_name":"Bash","tool_input":{"command":"gt done"}}`
	var buf strings.Builder
	err := tapGuardDangerous(strings.NewReader(input), &buf, proc)
	stderr := buf.String()
	if err != nil {
		t.Errorf("plain `gt done` was blocked: err=%v stderr=%s", err, stderr)
	}
}

// The heredoc-written script path, through the hook: this is the incident's
// own authoring shape, and the body is invisible to every other rule because
// stripHeredocBodies removes it before the tokens are built.
func TestRunTapGuardDangerous_HeredocWrittenRetryScriptBlocked(t *testing.T) {
	t.Parallel()
	proc := fakeGuardProcess(map[string]string{
		"GT_POLECAT":      "ruby",
		"GT_POLECAT_PATH": "/tmp/polecats/ruby",
	}, t.TempDir())

	command := "cat > /tmp/retry.sh <<'EOF'\nfor i in $(seq 1 300); do gt done; done\nEOF"
	input := `{"tool_name":"Bash","tool_input":{"command":` + jsonQuote(command) + `}}`
	var buf strings.Builder
	err := tapGuardDangerous(strings.NewReader(input), &buf, proc)
	stderr := buf.String()
	if err == nil {
		t.Fatalf("writing a retry script was allowed through the hook: %s", stderr)
	}
	if !strings.Contains(stderr, doneSlotLoopReason) {
		t.Errorf("refusal text is missing the reason:\n%s", stderr)
	}
}

// jsonQuote produces a JSON string literal (with surrounding quotes) for use
// building hand-written hook-input JSON in tests.
func jsonQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// zsh accepts a `;` between the closing paren of `for NAME (WORDS)` and its
// body, so the body after that `;` must be read as the loop body (gt-0a957).
// Every case fails on the code before that fix, which started the body read at
// the `;` and saw no words behind it.
func TestDoneSlotLoopZshParenListSemicolon(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
	}{
		{"short-form gt done", "for f (a b); gt done"},
		{"braced gt done", "for f (a b); { gt done }"},
		{"gate after an && list", "for f (a b); make lint && gt done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens := shellTokenize(tt.command)
			reason, _ := matchesDoneSlotLoop(tt.command, tokens, doneSlotLoopLower(tokens))
			if reason == "" {
				t.Errorf("matchesDoneSlotLoop(%q) blocked=false, want true", tt.command)
			}
		})
	}
}

// The `;` skip must not change the verdict for any other shape of the same
// line. These cases pass on the pre-fix code too, so they pin the boundary
// rather than the regression: a `do` body still belongs to the depth walk, and
// a gate after a body that closes — or after no body at all — runs outside the
// loop.
func TestDoneSlotLoopZshParenListSemicolonBounds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		{"semicolon before a do block stays with the depth walk", "for f (a b); do gt done; done", true},
		{"semicolon before a body with no gate command", "for f (a b); echo hi; gt done", false},
		{"semicolon before a braced body closed before gt done", "for f (a b); { echo hi }; gt done", false},
		{"semicolon with no body after it", "for f (a b);", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens := shellTokenize(tt.command)
			reason, _ := matchesDoneSlotLoop(tt.command, tokens, doneSlotLoopLower(tokens))
			if got := reason != ""; got != tt.blocked {
				t.Errorf("matchesDoneSlotLoop(%q) blocked=%v (reason %q), want %v", tt.command, got, reason, tt.blocked)
			}
		})
	}
}

// A quoted paren in a zsh short-form `for ... in` list is a word, not a
// substitution's paren: the list still ends at its `;`, so the body is read
// and the loop refused like the same loop without the paren.
func TestDoneSlotLoopZshShortFormWithAQuotedParenIsRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		{"double-quoted open paren", `for x in 1 "(" 2; gt done`, true},
		{"single-quoted open paren", `for x in 1 '(' 2; gt done`, true},
		{"escaped open paren", `for x in 1 \( 2; gt done`, true},
		{"quoted close paren", `for x in 1 ")" 2; gt done`, true},
		{"same loop without a paren", `for x in 1 2; gt done`, true},
		{"a substitution's separator still stays in the list", `for x in 1 "(" $(echo a; echo b) 2; echo hi; gt done`, false},
		{"gate after the loop body", `for x in 1 "(" 2; echo hi; gt done`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tokens := shellTokenize(tt.command)
			reason, _ := matchesDoneSlotLoop(tt.command, tokens, doneSlotLoopLower(tokens))
			if got := reason != ""; got != tt.blocked {
				t.Errorf("matchesDoneSlotLoop(%q) blocked=%v (reason %q), want %v", tt.command, got, reason, tt.blocked)
			}
		})
	}
}

// gt-a7jzr5: a file-written heredoc the parser cannot read is refused, because
// the rule cannot say whether its body holds a retry loop. A text with no "<<"
// has no body to write, so the same unreadable shape is not refused for that.
func TestDoneSlotLoopRefusesUnreadableFileWrittenBody(t *testing.T) {
	t.Parallel()
	// The body holds no loop of its own, so the loop checks pass and the parse
	// error is what refuses the text.
	withHeredoc := "cat > retry.sh <<'EOF'\necho ok\nEOF\necho '"
	if _, err := doneSlotLoopFileWrittenBodies(withHeredoc); err == nil {
		t.Fatalf("doneSlotLoopFileWrittenBodies(%q) returned no error, want the parse error", withHeredoc)
	}
	tokens := shellTokenize(withHeredoc)
	if reason, _ := matchesDoneSlotLoop(withHeredoc, tokens, toLowerTokens(tokens)); !strings.Contains(reason, "cannot be read (unterminated quote)") {
		t.Errorf("matchesDoneSlotLoop(%q) reason = %q, want the unreadable-body refusal", withHeredoc, reason)
	}
	withoutHeredoc := "echo '"
	if _, err := doneSlotLoopFileWrittenBodies(withoutHeredoc); err != nil {
		t.Errorf("doneSlotLoopFileWrittenBodies(%q) error = %v, want none: no heredoc to read", withoutHeredoc, err)
	}
	tokens = shellTokenize(withoutHeredoc)
	if reason, _ := matchesDoneSlotLoop(withoutHeredoc, tokens, toLowerTokens(tokens)); reason != "" {
		t.Errorf("matchesDoneSlotLoop(%q) refused with %q, want allowed", withoutHeredoc, reason)
	}
}

// TestDoneSlotLoopReadsParsedSubstitutions pins the substitution half of the
// done/slot rule after it moved from the text scan to the parsed command
// (gt-bogfce): a loop in any substitution the shell runs is refused at any
// depth, a loop in a literal span is not, and a substitution the line holds
// without a loop is not refused by this rule.
func TestDoneSlotLoopReadsParsedSubstitutions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		command     string
		wantBlocked bool
	}{
		{"loop in dollar-paren", "echo $(for i in 1; do gt done; done)", true},
		{"loop in a nested dollar-paren", "echo $(echo $(for i in 1; do gt done; done))", true},
		{"loop in backquotes", "echo `for i in 1; do gt done; done`", true},
		{"loop in a process substitution", "cat <(while true; do gt done; done)", true},
		{"loop in an assignment", "X=$(for i in 1; do gt done; done) ; echo", true},
		{"loop in a substitution behind a declaration heredoc", "let y=1<<x\n$(for i in 1; do gt done; done)\nfoo", true},
		{"single gt done in a substitution", "echo $(gt done)", false},
		{"loop in a single-quoted span is literal", "echo '$(for i in 1; do gt done; done)'", false},
		{"loop in a substitution of a quoted heredoc body", "cat <<'EOF'\n$(for i in 1; do gt done; done)\nEOF", true},
		{"quoted heredoc body that cannot be read and may hold a substitution", "cat <<'EOF'\n$(for i in 1; do gt done; done\nEOF", true},
		{"direct loop in a quoted heredoc body is data", "cat <<'EOF'\nfor i in 1; do gt done; done\nEOF", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reason, _ := evaluateDangerousCommand(tt.command, 0, noTownSession)
			if tt.wantBlocked && reason == "" {
				t.Errorf("evaluateDangerousCommand(%q) allowed, want the done/slot loop refused", tt.command)
			}
			if !tt.wantBlocked && reason != "" {
				t.Errorf("evaluateDangerousCommand(%q) refused with %q, want allowed", tt.command, reason)
			}
		})
	}
}

// TestQuotedHeredocUnreadableBodyNamesAlternative pins the alternative the
// guard gives a quoted here-document body it refuses (gt-qhhl3y). The refusal
// stays: an unreadable body names what to write instead, and a readable body
// with a loop in a substitution is refused without that alternative.
func TestQuotedHeredocUnreadableBodyNamesAlternative(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		command    string
		wantReason string
		wantAlt    []string
		notAlt     string
	}{
		{"unreadable body", "cat <<'EOF'\n$(for i in 1; do gt done; done\nEOF", "cannot be read", []string{"Write tool", "unquoted"}, ""},
		{"readable body with a loop in a substitution", "cat <<'EOF'\n$(for i in 1; do gt done; done)\nEOF", "", nil, "Write tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reason, alt := evaluateDangerousCommand(tt.command, 0, noTownSession)
			if reason == "" {
				t.Fatalf("evaluateDangerousCommand(%q) allowed, want refused", tt.command)
			}
			if tt.wantReason != "" && !strings.Contains(reason, tt.wantReason) {
				t.Errorf("reason %q does not contain %q", reason, tt.wantReason)
			}
			for _, want := range tt.wantAlt {
				if !strings.Contains(alt, want) {
					t.Errorf("alternative %q does not contain %q", alt, want)
				}
			}
			if tt.notAlt != "" && strings.Contains(alt, tt.notAlt) {
				t.Errorf("alternative %q contains %q, want none for a body that can be read", alt, tt.notAlt)
			}
		})
	}
}
