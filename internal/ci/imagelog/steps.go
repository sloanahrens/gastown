package imagelog

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// stepLine and stagedBracket match a step declaration and read its bracket:
// "2/7" is the unnamed stage, "make-build 1/2" the stage named make-build, and
// "[internal]" matches neither, so a bookkeeping step is no layer. With
// verdictOf and where, they are the gt-zcpj74 parser's (gt-zcpj74).
var (
	stepLine      = regexp.MustCompile(`^#(\d+) \[([^\]]*)\] (.*)$`)
	stagedBracket = regexp.MustCompile(`^(?:(\S+) )?(\d+)/(\d+)$`)
)

// Step is one Dockerfile instruction that builds a layer, with its verdict.
type Step struct {
	Stage       string  // the stage it is in; "" when unnamed
	Key         string  // the log's step key, e.g. "#6"
	Instruction string  // its text, e.g. "RUN apt-get update"
	Cached      bool    // the build cache held it
	Seconds     float64 // how long it took; 0 when cached
}

// Steps answers the block's layer steps in log order with the cache's verdict;
// an [internal] bookkeeping step or a FROM instruction builds no layer. A step
// with no verdict after it, and a DONE line whose value is not a duration, are
// errors naming the line: no shorter list comes back complete.
func (b Block) Steps() ([]Step, error) {
	type declared struct {
		line Line
		step Step
		seen bool // a verdict followed the declaration
	}
	var decls []declared
	index := map[string]int{}
	for _, l := range b.Lines {
		if m := stepLine.FindStringSubmatch(l.Text); m != nil {
			if sb := stagedBracket.FindStringSubmatch(m[2]); sb != nil && !strings.HasPrefix(m[3], "FROM ") {
				index["#"+m[1]] = len(decls)
				decls = append(decls, declared{line: l, step: Step{Stage: sb[1], Key: "#" + m[1], Instruction: m[3]}})
			}
			continue
		}
		v, ok, err := verdictOf(l)
		if err != nil {
			return nil, err
		}
		if i, found := index[v.key]; ok && found {
			decls[i].seen = true
			decls[i].step.Cached = v.cached
			decls[i].step.Seconds = v.seconds
		}
	}
	steps := make([]Step, 0, len(decls))
	for _, d := range decls {
		if !d.seen {
			return nil, fmt.Errorf("imagelog: %s: the step %q has no CACHED or DONE line after it", d.line.where(), d.step.Instruction)
		}
		steps = append(steps, d.step)
	}
	return steps, nil
}

type verdict struct {
	key     string
	cached  bool
	seconds float64
}

// verdictOf reads a step's verdict line, "#N CACHED" or "#N DONE <duration>";
// ok is false for every other line, including a step's printed output.
func verdictOf(l Line) (verdict, bool, error) {
	key, rest, found := event(l.Text)
	if !found {
		return verdict{}, false, nil
	}
	if rest == "CACHED" {
		return verdict{key: key, cached: true}, true, nil
	}
	if rest != "DONE" && !strings.HasPrefix(rest, "DONE ") {
		return verdict{}, false, nil
	}
	dur := strings.TrimSpace(strings.TrimPrefix(rest, "DONE"))
	d, err := time.ParseDuration(dur)
	if err != nil {
		return verdict{}, false, fmt.Errorf("imagelog: %s: the DONE line gives %q, which is not a duration", l.where(), dur)
	}
	return verdict{key: key, seconds: d.Seconds()}, true, nil
}

// where names a log line for an error: its number and the runner's timestamp.
func (l Line) where() string {
	if l.Stamp.IsZero() {
		return fmt.Sprintf("line %d", l.Num)
	}
	return fmt.Sprintf("line %d (%s)", l.Num, l.Stamp.Format(time.RFC3339Nano))
}
