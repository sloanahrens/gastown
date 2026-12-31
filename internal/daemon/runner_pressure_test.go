package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const pressureOut = `/sys/fs/cgroup/cpu.pressure:some avg10=0.00 total=11
/sys/fs/cgroup/cpu.pressure:full avg10=0.00 total=22
/sys/fs/cgroup/memory.pressure:some avg10=0.00 total=33
/sys/fs/cgroup/memory.pressure:full avg10=0.00 total=44
`

func TestRunnerPressureReadsThroughThePod(t *testing.T) {
	t.Parallel()
	var calls [][]string
	exec := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		if len(calls) == 1 {
			return "pod/" + runnerPod + "\n", nil
		}
		return pressureOut, nil
	}
	got, err := ReadRunnerPressure(context.Background(), exec)
	want := RunnerPressure{CPUSome: 11, CPUFull: 22, MemorySome: 33, MemoryFull: 44}
	if err != nil || got != want {
		t.Fatalf("ReadRunnerPressure = %+v, %v, want %+v", got, err, want)
	}
	if len(calls) != 2 || strings.Join(calls[0], " ") != "get pods -n forgejo -l app.kubernetes.io/name=forgejo-runner -o name" ||
		strings.Join(calls[1], " ") != "-n forgejo exec "+runnerPod+" -c dind -- grep . /sys/fs/cgroup/cpu.pressure /sys/fs/cgroup/memory.pressure" {
		t.Fatalf("calls = %q, want the pod lookup then the two-file grep", calls)
	}
}

func TestRunnerPressureErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		exec func(context.Context, ...string) (string, error)
		want string
	}{
		"a missing full line":          {runnerExec("pod/"+runnerPod+"\n", strings.Replace(pressureOut, "/sys/fs/cgroup/cpu.pressure:full avg10=0.00 total=22\n", "", 1)), "carries no /sys/fs/cgroup/cpu.pressure:full"},
		"a total that is not a number": {runnerExec("pod/"+runnerPod+"\n", strings.Replace(pressureOut, "total=33", "total=soon", 1)), "memory.pressure:some is not a count"},
		"a repeated line":              {runnerExec("pod/"+runnerPod+"\n", pressureOut+"/sys/fs/cgroup/cpu.pressure:some total=9\n"), "names /sys/fs/cgroup/cpu.pressure:some twice"},
		"a failed lookup":              {lookupError(errors.New("kubectl is unreachable")), "kubectl is unreachable"},
		"a failed read":                {readError(errors.New("exec refused")), "exec refused"},
	}
	for name, c := range cases {
		got, err := ReadRunnerPressure(context.Background(), c.exec)
		if err == nil || !strings.Contains(err.Error(), c.want) || got != (RunnerPressure{}) {
			t.Errorf("%s: got %+v, %v, want no totals and an error naming %q", name, got, err, c.want)
		}
	}
}
