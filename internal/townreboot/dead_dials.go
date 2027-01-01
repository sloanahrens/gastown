package townreboot

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// deadDialAddresses holds one address in each range a container must never reach.
var deadDialAddresses = []string{"192.0.2.1", "198.51.100.1", "203.0.113.1", "10.255.255.1", "172.31.255.1"}

// deadDialScript returns one command dialing all five ranges; exit 1 is refused, 124 timed out, 0 connected.
func deadDialScript() string {
	return "for a in " + strings.Join(deadDialAddresses, " ") +
		`; do ( timeout 5 bash -c "</dev/tcp/$a/81" 2>/dev/null; echo "$a $?" ) & done; wait`
}

type deadDialPlace struct {
	name string
	dial func(context.Context, Runner, string) ([]byte, error)
}

func deadDialDocker(ctx context.Context, run Runner, script string) ([]byte, error) {
	return run(ctx, "docker", "--context", "colima-gt-sbx", "exec", "gt-sbx-control-plane", "bash", "-c", script)
}

func deadDialExec(program string, args ...string) func(context.Context, Runner, string) ([]byte, error) {
	return func(ctx context.Context, run Runner, script string) ([]byte, error) {
		return run(ctx, program, append(slices.Clone(args), script)...)
	}
}

// DeadDialChecks returns the rows that dial the five dead ranges from each
// gt-sbx and gt-control VM and container.
func DeadDialChecks(run Runner) []Check {
	return []Check{
		deadDialCheck(run, "10b reject rules gt-sbx", "gt-sbx", []deadDialPlace{
			{"gt-sbx control-plane container", deadDialDocker},
			{"gt-sbx VM", deadDialExec("colima", "ssh", "-p", "gt-sbx", "--", "bash", "-c")},
		}),
		deadDialCheck(run, "10c reject rules gt-control", "gt-control", []deadDialPlace{
			{"gt-control VM", deadDialExec("colima", "ssh", "-p", "gt-control", "--", "bash", "-c")},
			{"daemon pod", deadDialExec("kubectl", "--context", "colima-gt-control", "-n", k8sdaemon.DefaultNamespace, "exec", "deploy/daemon", "-c", "daemon", "--", "bash", "-c")},
		}),
	}
}

func deadDialCheck(run Runner, name, vm string, places []deadDialPlace) Check {
	return Check{Name: name, Run: func(ctx context.Context) Result {
		fix := "read the gt-reject-dead-dials unit in " + vm + "'s colima.yaml"
		if run == nil {
			// A check built without a runner is a wiring bug.
			return Result{Detail: "no runner configured", Fix: fix}
		}
		script := deadDialScript()
		var problems, names []string
		for _, place := range places {
			names = append(names, place.name)
			out, err := place.dial(ctx, run, script)
			if err != nil {
				// An unread place is never a pass.
				problems = append(problems, place.name+": dial: "+err.Error())
				continue
			}
			codes, err := parseDeadDials(out)
			if err != nil {
				problems = append(problems, place.name+": "+err.Error())
				continue
			}
			for _, addr := range deadDialAddresses {
				code, ok := codes[addr]
				switch {
				case !ok:
					problems = append(problems, place.name+": no result for "+addr)
				case code != 1:
					problems = append(problems, fmt.Sprintf("%s: %s exit code %d (want 1 refused)", place.name, addr, code))
				}
			}
		}
		if len(problems) > 0 {
			return Result{Detail: strings.Join(problems, "; "), Fix: fix}
		}
		return Result{OK: true, Detail: "all five dead ranges refused in " + strings.Join(names, " and ")}
	}}
}

func parseDeadDials(out []byte) (map[string]int, error) {
	codes := make(map[string]int, len(deadDialAddresses))
	for i, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !slices.Contains(deadDialAddresses, fields[0]) {
			return nil, fmt.Errorf("line %d is not <address> <code>", i+1)
		}
		if _, dup := codes[fields[0]]; dup {
			return nil, fmt.Errorf("line %d repeats %s", i+1, fields[0])
		}
		code, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d has a non-numeric code for %s", i+1, fields[0])
		}
		codes[fields[0]] = code
	}
	return codes, nil
}
