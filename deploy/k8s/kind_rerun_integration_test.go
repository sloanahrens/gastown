//go:build integration

package k8s

import (
	"slices"
	"strings"
	"testing"
)

// rerunAbsence returns the names of the absence checks a run broke: each
// named file that exists, each named text present in the call log, and each
// named text present in the rendered config.
func rerunAbsence(calls, cfg string, files []absentFile, forbidCalls, forbidCfg []absentText) []string {
	var v []string
	for _, f := range files {
		if exists(f.path) {
			v = append(v, f.name)
		}
	}
	for _, c := range forbidCalls {
		if strings.Contains(calls, c.text) {
			v = append(v, c.name)
		}
	}
	for _, c := range forbidCfg {
		if strings.Contains(cfg, c.text) {
			v = append(v, c.name)
		}
	}
	return v
}

// TestIntegrationKindRerunAbsence drives each absence check to its violation
// and a clean run to none, comparing the exact names returned.
func TestIntegrationKindRerunAbsence(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	present, missing := d+"/kind-config.yaml", d+"/other.yaml"
	writeStateFile(present, "name: gt-sbx\n")
	const fileName = "the kind config is not written"
	file := absentFile{fileName, present}
	call := absentText{"rerun does not start colima", "colima start"}
	cfg := absentText{"no cluster placeholder survives the render", "__CLUSTER__"}
	cases := []struct {
		name  string
		calls string
		cfg   string
		path  string
		want  []string
	}{
		{name: "a clean run", calls: "colima status [", cfg: "name: gt-sbx\n", path: missing},
		{name: "the kind config written", calls: "colima status [", cfg: "name: gt-sbx\n", path: present, want: []string{file.name}},
		{name: "a forbidden call logged", calls: "colima start gt-sbx [", cfg: "name: gt-sbx\n", path: missing, want: []string{call.name}},
		{name: "a placeholder left in the config", calls: "colima status [", cfg: "name: __CLUSTER__\n", path: missing, want: []string{cfg.name}},
		{name: "every broken check reported in order", calls: "colima start gt-sbx [", cfg: "name: __CLUSTER__\n", path: present,
			want: []string{fileName, call.name, cfg.name}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := rerunAbsence(tc.calls, tc.cfg,
				[]absentFile{{fileName, tc.path}}, []absentText{call}, []absentText{cfg})
			if !slices.Equal(got, tc.want) {
				t.Errorf("rerunAbsence(...) = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestIntegrationKindRerun holds the rerun, lookalike name, repair, kept config
// and literal setting cases kind_test.sh ran.
func TestIntegrationKindRerun(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("rerun is idempotent", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"rerun exits 0", code == 0},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "",
			[]absentFile{{"rerun writes no kind config for the existing cluster", s.state + "/kind-config.yaml"}},
			[]absentText{
				{"rerun does not start colima", "colima start"},
				{"rerun does not create a second cluster", "kind create"},
				{"rerun does not start a second registry", "docker run"},
				{"rerun does not register the gateway twice", "gateway add"},
			}, nil), out, calls)
	})

	t.Run("a similar gateway name does not count as registered", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		for _, name := range []string{"colima-running", "cluster", "has-registry"} {
			writeStateFile(s.state+"/"+name, "")
		}
		writeStateFile(s.state+"/gw-list", "NAME STATUS\nk8s-other healthy\n")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the lookalike run exits 0", code == 0},
			{"the lookalike name does not stop registration of k8s", strings.Contains(calls, "gateway add https://127.0.0.1:28443 --local --name k8s")},
		}, out, calls)
	})

	t.Run("registry and cluster are repaired independently", func(t *testing.T) {
		t.Parallel()

		t.Run("a missing registry is started while the cluster stays", func(t *testing.T) {
			t.Parallel()
			s := newKindScenario(t)
			for _, name := range []string{"colima-running", "cluster", "gw"} {
				writeStateFile(s.state+"/"+name, "")
			}
			out, code, calls := s.run(t, h, nil, h.up)
			reportFailedChecks(t, []kindCheck{
				{"the missing-registry run exits 0", code == 0},
				{"a missing registry is started even though the cluster exists", strings.Count(calls, "docker run") == 1},
			}, out, calls)
			reportViolations(t, rerunAbsence(calls, "", nil,
				[]absentText{{"the existing cluster is still left alone", "kind create"}}, nil), out, calls)
		})

		t.Run("a new cluster reuses the existing registry", func(t *testing.T) {
			t.Parallel()
			s := newKindScenario(t)
			for _, name := range []string{"colima-running", "has-registry"} {
				writeStateFile(s.state+"/"+name, "")
			}
			out, code, calls := s.run(t, h, nil, h.up)
			reportFailedChecks(t, []kindCheck{
				{"the new-cluster run exits 0", code == 0},
				{"the cluster is still created", strings.Contains(calls, "kind create cluster")},
			}, out, calls)
			reportViolations(t, rerunAbsence(calls, "", nil,
				[]absentText{{"an existing registry is not started again for a new cluster", "docker run"}}, nil), out, calls)
		})
	})

	t.Run("an existing cluster keeps its API server config", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/busy-port", "28444\n")
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a busy API port does not stop a run against an existing cluster", code == 0},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, "",
			[]absentFile{{"an existing cluster renders no kind config", s.state + "/kind-config.yaml"}},
			[]absentText{{"an existing cluster is not recreated", "kind create"}}, nil), out, calls)
	})

	t.Run("a setting with sed metacharacters is written literally", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		writeStateFile(s.state+"/colima-running", "")
		out, code, calls := s.run(t, h,
			[]string{"GT_K8S_CLUSTER=gt&sbx|x\\y", "GT_K8S_API_PORT=29002"}, h.up)
		cfg := readFileOr(s.state+"/kind-config.yaml", "")
		reportFailedChecks(t, []kindCheck{
			{"up exits 0 with metacharacters in the cluster name", code == 0},
			{"the cluster name reaches the kind config literally", strings.Contains(cfg, `name: gt&sbx|x\y`)},
			{"the API port reaches the kind config", strings.Contains(cfg, "apiServerPort: 29002")},
		}, out, calls)
		reportViolations(t, rerunAbsence(calls, cfg, nil, nil,
			[]absentText{
				{"no cluster placeholder survives the render", "__CLUSTER__"},
				{"no gateway placeholder survives the render", "__GATEWAY_PORT__"},
				{"no API placeholder survives the render", "__API_PORT__"},
			}), out, calls)
	})
}
