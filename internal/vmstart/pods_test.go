package vmstart

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// scalePodsWant is the scale command written out, so a change to its argv fails.
var scalePodsWant = []string{"kubectl", "--kubeconfig", "/home/test/gt/.runtime/overseer/deployer-ops-current/gt-deployer-ops.kubeconfig",
	"--context", "gt-deployer-ops", "-n", "gt", "scale", "deploy/daemon", "deploy/dashboard", "--replicas=1"}

// TestScalePodsOK: one scale, no pause, and one ok gt-control row (gt-kpj87h).
func TestScalePodsOK(t *testing.T) {
	t.Parallel()
	r := &replyRunner{table: map[string]reply{cmdKey(scalePodsWant): {}}}
	var slept []time.Duration
	report, err := ScalePods(context.Background(), r.run, recordingSleep(&slept), "/home/test")
	want := Report{{Profile: "gt-control", Command: cmdKey(scalePodsWant)}}
	if err != nil || !reflect.DeepEqual(report, want) || !reflect.DeepEqual(r.calls, [][]string{scalePodsWant}) || len(slept) != 0 {
		t.Fatalf("ScalePods() = %+v, %v; calls %q, pauses %v", report, err, r.calls, slept)
	}
}

// TestScalePodsError: a failed scale returns its failed row and an error naming
// the command, after one try and no pause.
func TestScalePodsError(t *testing.T) {
	t.Parallel()
	boom := errors.New("exit status 1")
	r := &replyRunner{table: map[string]reply{cmdKey(scalePodsWant): {err: boom}}}
	var slept []time.Duration
	report, err := ScalePods(context.Background(), r.run, recordingSleep(&slept), "/home/test")
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), cmdKey(scalePodsWant)) || len(report) != 1 || !errors.Is(report[0].Err, boom) || len(r.calls) != 1 || len(slept) != 0 {
		t.Fatalf("error = %v, report = %+v, calls %d, pauses %v; want the command's error, one failed row, one try", err, report, len(r.calls), slept)
	}
}

// TestScalePodsNil: a nil runner or a nil sleep is refused before any run.
func TestScalePodsNil(t *testing.T) {
	t.Parallel()
	r := &replyRunner{table: map[string]reply{}}
	_, errRunner := ScalePods(context.Background(), nil, func(time.Duration) {}, "/home/test")
	_, errSleep := ScalePods(context.Background(), r.run, nil, "/home/test")
	if errRunner == nil || errSleep == nil || len(r.calls) != 0 {
		t.Fatalf("nil runner error = %v, nil sleep error = %v, calls %d; want both refused and no run", errRunner, errSleep, len(r.calls))
	}
}
