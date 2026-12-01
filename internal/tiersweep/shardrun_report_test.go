package tiersweep

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// shardFaultLog runs the fixture with the TestA shard running fault in place of
// the fake, and returns the package log, which must come from a failed package.
func shardFaultLog(t *testing.T, fault func(out io.Writer) int) string {
	f := &shardFake{listed: fixtureTests}
	var stderr bytes.Buffer
	r := shardRunner(t, f, &stderr)
	r.Exec = func(dir string, env []string, argv []string, out io.Writer) int {
		if pattern := runFlag(argv); pattern != "" && slices.Contains(argv, "test2json") && regexp.MustCompile(pattern).MatchString("TestA") {
			return fault(out)
		}
		return f.exec(dir, env, argv, out)
	}
	if counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg}); counts.Failed != 1 {
		t.Fatalf("counts = %+v, want the package failed; stderr:\n%s", counts, stderr.String())
	}
	return readShardLog(t, r.LogDir)
}

// TestShardCaptureErrorInLog: a malformed event (a JSON object whose Elapsed is a
// string) in a shard's stream puts a FAIL shard line naming the shard and error.
func TestShardCaptureErrorInLog(t *testing.T) {
	t.Parallel()
	log := shardFaultLog(t, func(out io.Writer) int {
		fmt.Fprintln(out, `{"Action":"run","Elapsed":"soon"}`)
		return 0
	})
	if !regexp.MustCompile(`(?m)^FAIL shard [123]/3: .*malformed go test -json event$`).MatchString(log) {
		t.Errorf("log has no FAIL shard line naming the shard and the capture error:\n%s", log)
	}
}

// TestShardSignalExitInLog: a shard that exits -1 with no error puts a FAIL shard
// line naming the shard and the signal death in the package log.
func TestShardSignalExitInLog(t *testing.T) {
	t.Parallel()
	log := shardFaultLog(t, func(io.Writer) int { return -1 })
	if !regexp.MustCompile(`(?m)^FAIL shard [123]/3: exit -1: .*signal$`).MatchString(log) {
		t.Errorf("log has no FAIL shard line naming the shard and the signal death:\n%s", log)
	}
}

// TestShardPassingLogUnchanged: a passing sharded package writes no FAIL shard line.
func TestShardPassingLogUnchanged(t *testing.T) {
	t.Parallel()
	f := &shardFake{listed: fixtureTests}
	var stderr bytes.Buffer
	r := shardRunner(t, f, &stderr)
	if counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg}); counts.Passed != 1 {
		t.Fatalf("counts = %+v, want the package passed; stderr:\n%s", counts, stderr.String())
	}
	if log := readShardLog(t, r.LogDir); strings.Contains(log, "FAIL shard") {
		t.Errorf("a passing package's log has a FAIL shard line:\n%s", log)
	}
}
