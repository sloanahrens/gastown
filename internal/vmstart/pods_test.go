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

// failingTries fails the first fails calls to r with boom and answers the rest
// as r does, so a retry shows as the later call that succeeds.
func failingTries(r *replyRunner, fails int, boom error) Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := r.run(ctx, name, args...)
		if fails > 0 {
			fails--
			return out, boom
		}
		return out, err
	}
}

// TestScalePodsRetries: a scale that fails twice and then succeeds gives three
// rows, two pauses and no error; a scale that fails every try gives startTries
// rows, the pauses between them and an error naming the command (gt-2gvpwn).
func TestScalePodsRetries(t *testing.T) {
	t.Parallel()
	boom := errors.New("exit status 1")
	cases := []struct {
		name    string
		fails   int
		rows    int
		wantErr bool
	}{
		{name: "fails twice then succeeds", fails: 2, rows: 3},
		{name: "fails every try", fails: startTries, rows: startTries, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &replyRunner{table: map[string]reply{cmdKey(scalePodsWant): {}}}
			var slept []time.Duration
			report, err := ScalePods(context.Background(), failingTries(r, tc.fails, boom), recordingSleep(&slept), "/home/test")
			if (err != nil) != tc.wantErr || (tc.wantErr && (!errors.Is(err, boom) || !strings.Contains(err.Error(), cmdKey(scalePodsWant)))) {
				t.Fatalf("error = %v; want error %t, naming the command and wrapping %v when it fails", err, tc.wantErr, boom)
			}
			if len(report) != tc.rows || len(r.calls) != tc.rows {
				t.Fatalf("rows %d, calls %d; want %d, one row per try", len(report), len(r.calls), tc.rows)
			}
			for i, row := range report {
				if row.Profile != "gt-control" || row.Command != cmdKey(scalePodsWant) || (row.Err != nil) != (i < tc.fails) {
					t.Fatalf("row %d = %+v; want gt-control, the scale command, and an error only for the first %d tries", i, row, tc.fails)
				}
			}
			var wantSlept []time.Duration
			for i := 1; i < tc.rows; i++ {
				wantSlept = append(wantSlept, startPause)
			}
			if !reflect.DeepEqual(slept, wantSlept) {
				t.Fatalf("pauses %v; want %v between the tries", slept, wantSlept)
			}
		})
	}
}

// TestScalePodsCanceled: a context canceled after the first failed try runs no
// second try, pauses for none, and returns an error naming the cancel and the
// failure (gt-2gvpwn).
func TestScalePodsCanceled(t *testing.T) {
	t.Parallel()
	boom := errors.New("exit status 1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &replyRunner{table: map[string]reply{cmdKey(scalePodsWant): {err: boom}}}
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := r.run(ctx, name, args...)
		cancel()
		return out, err
	}
	var slept []time.Duration
	report, err := ScalePods(ctx, run, recordingSleep(&slept), "/home/test")
	if !errors.Is(err, context.Canceled) || !errors.Is(err, boom) || !strings.Contains(err.Error(), "canceled") || len(report) != 1 || len(r.calls) != 1 || len(slept) != 0 {
		t.Fatalf("error = %v, rows %d, calls %d, pauses %v; want one try, no pause, and an error that names the cancel and %v", err, len(report), len(r.calls), slept, boom)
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
