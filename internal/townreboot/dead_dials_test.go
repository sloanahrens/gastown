package townreboot

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const deadDialOK = "192.0.2.1 1\n198.51.100.1 1\n203.0.113.1 1\n10.255.255.1 1\n172.31.255.1 1\n"

func deadDialRunner(fail, out string, err error, calls *[]string) Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, strings.Join(append([]string{name}, args...), " "))
		if name != fail {
			return []byte(deadDialOK), nil
		}
		return []byte(out), err
	}
}

func TestDeadDialChecks(t *testing.T) {
	t.Parallel()
	var calls []string
	rows := RunAll(context.Background(), DeadDialChecks(deadDialRunner("", "", nil, &calls)))
	if len(rows) != 2 || rows[0].Name != "10b reject rules gt-sbx" || rows[1].Name != "10c reject rules gt-control" || !rows[0].OK || !rows[1].OK {
		t.Fatalf("rows = %+v, want the two reject-rules rows both OK", rows)
	}
	s := deadDialScript()
	if len(calls) != 4 || calls[0] != "docker --context colima-gt-sbx exec gt-sbx-control-plane bash -c "+s || calls[1] != "colima ssh -p gt-sbx -- bash -c "+s || calls[2] != "colima ssh -p gt-control -- bash -c "+s || calls[3] != "kubectl --context colima-gt-control -n gt exec deploy/daemon -c daemon -- bash -c "+s {
		t.Errorf("calls = %q, want the four place commands", calls)
	}
	if r := RunAll(context.Background(), DeadDialChecks(nil))[0]; r.OK || r.Detail != "no runner configured" || r.Fix != "read the gt-reject-dead-dials unit in gt-sbx's colima.yaml" {
		t.Errorf("nil runner row = %+v, want no runner configured and the gt-sbx fix", r)
	}
	with := func(addr, code string) string { return strings.Replace(deadDialOK, addr+" 1", addr+" "+code, 1) }
	tests := []struct {
		name        string
		row         int
		run         Runner
		place, addr string
	}{
		{"timeout fails", 0, deadDialRunner("docker", with("192.0.2.1", "124"), nil, new([]string)), "gt-sbx control-plane container", "192.0.2.1"},
		{"connected fails", 1, deadDialRunner("kubectl", with("172.31.255.1", "0"), nil, new([]string)), "daemon pod", "172.31.255.1"},
		{"gt-sbx VM fails", 0, deadDialRunner("colima", with("198.51.100.1", "124"), nil, new([]string)), "gt-sbx VM", "198.51.100.1"},
		{"gt-control VM fails", 1, deadDialRunner("colima", with("203.0.113.1", "0"), nil, new([]string)), "gt-control VM", "203.0.113.1"},
		{"other code fails", 0, deadDialRunner("docker", with("10.255.255.1", "2"), nil, new([]string)), "gt-sbx control-plane container", "10.255.255.1"},
		{"command error fails", 0, deadDialRunner("docker", "", errors.New("exit status 255"), new([]string)), "gt-sbx control-plane container", "exit status 255"},
		{"missing address fails", 0, deadDialRunner("docker", strings.Replace(deadDialOK, "10.255.255.1 1\n", "", 1), nil, new([]string)), "gt-sbx control-plane container", "10.255.255.1"},
		{"malformed line fails", 0, deadDialRunner("docker", "garbage\n", nil, new([]string)), "gt-sbx control-plane container", ""},
		{"unknown address fails", 0, deadDialRunner("docker", deadDialOK+"192.0.2.2 1\n", nil, new([]string)), "gt-sbx control-plane container", ""},
		{"repeated address fails", 0, deadDialRunner("docker", deadDialOK+"192.0.2.1 1\n", nil, new([]string)), "gt-sbx control-plane container", ""},
		{"non-numeric code fails", 0, deadDialRunner("docker", strings.Replace(deadDialOK, "192.0.2.1 1", "192.0.2.1 refused", 1), nil, new([]string)), "gt-sbx control-plane container", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := RunAll(context.Background(), DeadDialChecks(tc.run))[tc.row]
			if row.OK || !strings.Contains(row.Detail, tc.place) || (tc.addr != "" && !strings.Contains(row.Detail, tc.addr)) {
				t.Errorf("row %+v, want FAIL naming %q and %q", row, tc.place, tc.addr)
			}
			if want := "read the gt-reject-dead-dials unit in " + []string{"gt-sbx", "gt-control"}[tc.row] + "'s colima.yaml"; row.Fix != want {
				t.Errorf("Fix = %q, want %q", row.Fix, want)
			}
		})
	}
}
