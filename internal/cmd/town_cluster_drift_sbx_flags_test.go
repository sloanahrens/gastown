package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/deploy/k8s"
	"github.com/steveyegge/gastown/deploy/k8s/sbx"
)

// sbxCompareSeam is the host a gt-sbx compare reads through: the set render it
// answers, the kubectl reads it records, and the answer it gives them.
type sbxCompareSeam struct {
	renders []sbx.Inputs
	reads   []string
	answer  string
	exit    int
}

// kubectl records each read as its program and arguments, and answers it with
// the seam's output and exit.
func (s *sbxCompareSeam) kubectl(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
	s.reads = append(s.reads, name+" "+strings.Join(args, " "))
	return s.answer, s.exit, nil
}

// sbxCompareRecord is the recorded render flags of a gt-sbx render, with its
// three paths set.
func sbxCompareRecord() *clusterRenderFlags {
	return &clusterRenderFlags{
		cluster:      clusterSbx,
		sbxManifests: "/sbx/agent-sandbox.yaml",
		sbxChart:     "/sbx/chart",
		sbxValues:    "/sbx/values.yaml",
	}
}

// sbxCompareDeps is a gt-sbx compare over a town that holds the record, when one
// is given. The render answers sbxDriftSet and the reads go to the seam, so no
// test reads a cluster or runs helm.
func sbxCompareDeps(t *testing.T, record *clusterRenderFlags) (clusterDriftDeps, *sbxCompareSeam, *bytes.Buffer) {
	t.Helper()
	town := clusterRenderTestTown(t)
	if record != nil {
		if err := saveRenderFlags(sbxRecordPath(t, town), *record); err != nil {
			t.Fatalf("recording the render flags: %v", err)
		}
	}
	seam := &sbxCompareSeam{}
	out := &bytes.Buffer{}
	render := clusterRenderDepsAt(t, town, out)
	render.renderSbx = func(_ context.Context, in sbx.Inputs) (sbx.Set, error) {
		seam.renders = append(seam.renders, in)
		return sbxDriftSet(), nil
	}
	return clusterDriftDeps{render: render, cluster: clusterSbx, out: out, kubectl: seam.kubectl}, seam, out
}

// sbxRecordPath is the gt-sbx record's path under town, failing the test if it
// cannot be resolved.
func sbxRecordPath(t *testing.T, town string) string {
	t.Helper()
	path, err := renderFlagsPathFor(town, clusterSbx)
	if err != nil {
		t.Fatalf("resolving the gt-sbx record path: %v", err)
	}
	return path
}

// TestClusterDriftSbxReadsItsOwnRecord holds the compare to the gt-sbx record
// path: a control record at the control path never stands in for it, so only
// the gt-sbx record's presence decides whether the compare runs and what it
// renders from.
func TestClusterDriftSbxReadsItsOwnRecord(t *testing.T) {
	t.Parallel()
	inStep := `{"kind":"List","items":[` + sbxDriftService("dashboard", 8080) + "," + sbxDriftService("dashboard-runtime", 8080) + `]}`
	for _, tc := range []struct {
		name          string
		sbxRecord     bool
		controlRecord bool
	}{
		{name: "a gt-sbx record beside a control record", sbxRecord: true, controlRecord: true},
		{name: "only a control record", controlRecord: true},
		{name: "no record at all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var record *clusterRenderFlags
			if tc.sbxRecord {
				record = sbxCompareRecord()
			}
			d, seam, out := sbxCompareDeps(t, record)
			town, err := d.render.findTown()
			if err != nil {
				t.Fatalf("finding the town: %v", err)
			}
			sbxPath := sbxRecordPath(t, town)
			if tc.controlRecord {
				if err := saveRenderFlags(renderFlagsPathIn(town), clusterRenderFlags{cluster: clusterControl, dir: "/control/out"}); err != nil {
					t.Fatalf("planting the control record: %v", err)
				}
			}
			seam.answer = inStep
			err = compareSbxClusterDrift(context.Background(), d)
			if !tc.sbxRecord {
				if err == nil || !strings.Contains(err.Error(), sbxPath) || !strings.Contains(err.Error(), "render --cluster gt-sbx --record-flags") {
					t.Fatalf("compare = %v, want a refusal naming %s and the gt-sbx render's --record-flags; printed:\n%s", err, sbxPath, out)
				}
				if len(seam.renders) != 0 || len(seam.reads) != 0 {
					t.Errorf("rendered %d times and read %q, want nothing", len(seam.renders), seam.reads)
				}
				return
			}
			if err != nil {
				t.Fatalf("compare = %v, want a cluster in step; printed:\n%s", err, out)
			}
			if len(seam.renders) != 1 || seam.renders[0].ChartDir != record.sbxChart {
				t.Errorf("rendered %+v, want once from the gt-sbx record", seam.renders)
			}
			if want := "kubectl -n openshell get service -o json"; len(seam.reads) != 1 || seam.reads[0] != want {
				t.Errorf("reads %q, want one plain read %q", seam.reads, want)
			}
		})
	}
}

// TestClusterDriftSbxRecordIsCheckedBeforeTheRender holds the record to the
// compare's cluster and its three sandbox paths before the render: a control
// record is refused naming the record path and the cluster it holds, and a
// record missing any one sandbox path is refused naming the missing flag, with
// nothing rendered and nothing read.
func TestClusterDriftSbxRecordIsCheckedBeforeTheRender(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
		clear   func(*clusterRenderFlags)
		want    []string
	}{
		{name: "a control record names its cluster", control: true, want: []string{clusterControl}},
		{name: "a record with no --sbx-manifests names the flag", clear: func(r *clusterRenderFlags) { r.sbxManifests = "" }, want: []string{"--sbx-manifests"}},
		{name: "a record with no --sbx-chart names the flag", clear: func(r *clusterRenderFlags) { r.sbxChart = "" }, want: []string{"--sbx-chart"}},
		{name: "a record with no --sbx-values names the flag", clear: func(r *clusterRenderFlags) { r.sbxValues = "" }, want: []string{"--sbx-values"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := sbxCompareRecord()
			if tc.control {
				record.cluster = clusterControl
			}
			if tc.clear != nil {
				tc.clear(record)
			}
			d, seam, out := sbxCompareDeps(t, record)
			err := compareSbxClusterDrift(context.Background(), d)
			if err == nil {
				t.Fatalf("compare = nil, want a refusal; printed:\n%s", out)
			}
			root, findErr := d.render.findTown()
			if findErr != nil {
				t.Fatalf("finding the town: %v", findErr)
			}
			if recordPath := sbxRecordPath(t, root); !strings.Contains(err.Error(), recordPath) {
				t.Errorf("error %v, want one naming the record %s", err, recordPath)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %v, want one naming %q", err, want)
				}
			}
			if len(seam.renders) != 0 || len(seam.reads) != 0 {
				t.Errorf("rendered %d times and read %q, want nothing", len(seam.renders), seam.reads)
			}
		})
	}
}

// TestClusterDriftSbxCompareRendersTheRecordedSetAndFollowsTheCompare holds the
// compare to the recorded render's paths and its status to the cluster's answer:
// nil for a cluster in step, drift for a port held differently, unreadable for a
// read that failed, each through one read.
func TestClusterDriftSbxCompareRendersTheRecordedSetAndFollowsTheCompare(t *testing.T) {
	t.Parallel()
	inStep := `{"kind":"List","items":[` + sbxDriftService("dashboard", 8080) + "," + sbxDriftService("dashboard-runtime", 8080) + `]}`
	drifted := `{"kind":"List","items":[` + sbxDriftService("dashboard", 8081) + "," + sbxDriftService("dashboard-runtime", 8080) + `]}`
	for _, tc := range []struct {
		name   string
		answer string
		exit   int
		want   int
	}{
		{name: "a cluster in step is clean", answer: inStep, want: 0},
		{name: "a difference is drift", answer: drifted, want: 1},
		{name: "a read that exits nonzero is unreadable", exit: 1, want: driftExitUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := sbxCompareRecord()
			d, seam, out := sbxCompareDeps(t, record)
			seam.answer, seam.exit = tc.answer, tc.exit
			if got := driftExit(compareSbxClusterDrift(context.Background(), d)); got != tc.want {
				t.Fatalf("exit = %d, want %d; printed:\n%s", got, tc.want, out)
			}
			if len(seam.renders) != 1 {
				t.Fatalf("rendered the set %d times, want once", len(seam.renders))
			}
			in := seam.renders[0]
			if in.AgentSandboxPath != record.sbxManifests || in.ChartDir != record.sbxChart || in.ValuesPath != record.sbxValues {
				t.Errorf("rendered from %q, %q, %q; want the recorded %q, %q, %q",
					in.AgentSandboxPath, in.ChartDir, in.ValuesPath, record.sbxManifests, record.sbxChart, record.sbxValues)
			}
			if want := "kubectl -n openshell get service -o json"; len(seam.reads) != 1 || seam.reads[0] != want {
				t.Errorf("reads %q, want one plain read %q", seam.reads, want)
			}
		})
	}
}

// TestClusterDriftSbxCompareReadsThroughExecVia holds a docker-exec form to the
// one read it builds, through docker exec.
func TestClusterDriftSbxCompareReadsThroughExecVia(t *testing.T) {
	t.Parallel()
	d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
	d.execVia = "docker-exec:gt-sbx-ctx:sandbox-node"
	seam.answer = `{"kind":"List","items":[` + sbxDriftService("dashboard", 8080) + "," + sbxDriftService("dashboard-runtime", 8080) + `]}`
	if err := compareSbxClusterDrift(context.Background(), d); err != nil {
		t.Fatalf("compare = %v, want a cluster in step; printed:\n%s", err, out)
	}
	want := "docker --context gt-sbx-ctx exec sandbox-node kubectl --kubeconfig /etc/kubernetes/admin.conf -n openshell get service -o json"
	if len(seam.reads) != 1 || seam.reads[0] != want {
		t.Errorf("reads %q, want one read %q", seam.reads, want)
	}
}

// TestClusterDriftSbxCompareInterimHeaderFollowsTheExecViaForm holds the interim
// header to the docker-exec form: printed for a context and a container, and not
// printed for the empty form, which reads with a plain kubectl.
func TestClusterDriftSbxCompareInterimHeaderFollowsTheExecViaForm(t *testing.T) {
	t.Parallel()
	inStep := `{"kind":"List","items":[` + sbxDriftService("dashboard", 8080) + "," + sbxDriftService("dashboard-runtime", 8080) + `]}`
	for _, tc := range []struct {
		name    string
		execVia string
		want    bool
	}{
		{name: "the docker-exec form prints the header", execVia: "docker-exec:gt-sbx-ctx:sandbox-node", want: true},
		{name: "the empty form prints no header", execVia: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
			d.execVia = tc.execVia
			seam.answer = inStep
			if err := compareSbxClusterDrift(context.Background(), d); err != nil {
				t.Fatalf("compare = %v, want a cluster in step; printed:\n%s", err, out)
			}
			if got := strings.Contains(out.String(), ClusterExecViaInterimHeader); got != tc.want {
				t.Errorf("header printed = %t, want %t; printed:\n%s", got, tc.want, out)
			}
		})
	}
}

// TestClusterDriftSbxCompareRefusesBeforeAnyRead holds each input the compare
// cannot use to a refusal with nothing read: no town, a record that does
// not decode, no record, an exec-via form the guard does not accept, and a render
// that refuses.
func TestClusterDriftSbxCompareRefusesBeforeAnyRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		record  *clusterRenderFlags
		adjust  func(*clusterDriftDeps)
		corrupt bool
		wantErr string
	}{
		{name: "there is no town", record: sbxCompareRecord(), adjust: func(d *clusterDriftDeps) {
			d.render.findTown = func() (string, error) { return "", errors.New("no town here") }
		}, wantErr: "not in a Gas Town workspace"},
		{name: "the recorded flags do not decode", record: sbxCompareRecord(), corrupt: true, wantErr: "are refused"},
		{name: "no render has recorded its flags", record: nil, wantErr: "no live render has recorded its flags"},
		{name: "the exec-via form is not accepted", record: sbxCompareRecord(), adjust: func(d *clusterDriftDeps) { d.execVia = "ssh:gt-sbx-ctx:sandbox-node" }, wantErr: "is not accepted"},
		{name: "the render refuses", record: sbxCompareRecord(), adjust: func(d *clusterDriftDeps) {
			d.render.renderSbx = func(context.Context, sbx.Inputs) (sbx.Set, error) { return sbx.Set{}, errors.New("helm failed") }
		}, wantErr: "cannot render the gt-sbx desired set to compare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, seam, out := sbxCompareDeps(t, tc.record)
			if tc.adjust != nil {
				tc.adjust(&d)
			}
			if tc.corrupt {
				root, err := d.render.findTown()
				if err != nil {
					t.Fatalf("finding the town: %v", err)
				}
				if err := os.WriteFile(sbxRecordPath(t, root), []byte("not json"), 0o600); err != nil {
					t.Fatalf("corrupting the recorded flags: %v", err)
				}
			}
			err := compareSbxClusterDrift(context.Background(), d)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v, want one naming %q; printed:\n%s", err, tc.wantErr, out)
			}
			if len(seam.reads) != 0 {
				t.Errorf("read %q, want nothing", seam.reads)
			}
		})
	}
}

// TestClusterDriftSbxWiring holds the compare's seams and its two other error
// sources: a nil render seam and a nil read runner are each refused before
// anything is rendered or read, an --exec-via form the guard does not accept is
// returned as the guard's own error, and a refusing render's error is returned
// as its own. Every row reads nothing from the cluster.
func TestClusterDriftSbxWiring(t *testing.T) {
	t.Parallel()
	renderErr := errors.New("helm failed")
	for _, tc := range []struct {
		name    string
		adjust  func(*clusterDriftDeps, *sbxCompareSeam)
		wantErr string
		// wantNothingReadText holds the two unwired seams to the message saying
		// no input was read; the guard and render errors keep their own words.
		wantNothingReadText bool
		wantErrIs           error
		wantRenders         int
	}{
		{name: "no render seam is wired", adjust: func(d *clusterDriftDeps, _ *sbxCompareSeam) {
			d.render.renderSbx = nil
		}, wantErr: "no gt-sbx set render is wired", wantNothingReadText: true},
		{name: "no read runner is wired", adjust: func(d *clusterDriftDeps, _ *sbxCompareSeam) {
			d.kubectl = nil
		}, wantErr: "no kubectl read runner is wired", wantNothingReadText: true},
		{name: "the exec-via form is refused", adjust: func(d *clusterDriftDeps, _ *sbxCompareSeam) {
			d.execVia = "ssh:gt-sbx-ctx:sandbox-node"
		}, wantErr: "is not accepted"},
		{name: "the render refuses", adjust: func(d *clusterDriftDeps, seam *sbxCompareSeam) {
			d.render.renderSbx = func(_ context.Context, in sbx.Inputs) (sbx.Set, error) {
				seam.renders = append(seam.renders, in)
				return sbx.Set{}, renderErr
			}
		}, wantErr: "cannot render the gt-sbx desired set to compare", wantErrIs: renderErr, wantRenders: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
			tc.adjust(&d, seam)
			err := compareSbxClusterDrift(context.Background(), d)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v, want one naming %q; printed:\n%s", err, tc.wantErr, out)
			}
			if tc.wantNothingReadText && !strings.Contains(err.Error(), "nothing was read") {
				t.Errorf("error %q, want it to say nothing was read", err)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Errorf("error %v, want it to keep %v", err, tc.wantErrIs)
			}
			if len(seam.reads) != 0 {
				t.Errorf("read %q, want nothing", seam.reads)
			}
			if len(seam.renders) != tc.wantRenders {
				t.Errorf("rendered %d times, want %d", len(seam.renders), tc.wantRenders)
			}
		})
	}
}

// TestClusterDriftSbxFlagsRegisterAndRoute holds the two flags to their defaults on
// the real command, and each --cluster value the parsed flags carry to the compare
// it selects: the default and control run the control compare, which reads the
// Deployments before it renders anything, and gt-sbx renders the recorded gt-sbx
// set and reads the sandbox cluster's Service. Each row parses its arguments into
// its own flag set, so no package variable is written and the rows run in parallel.
func TestClusterDriftSbxFlagsRegisterAndRoute(t *testing.T) {
	t.Parallel()
	for _, f := range []struct{ name, def string }{{"cluster", clusterControl}, {"exec-via", ""}} {
		flag := townClusterDriftCmd.Flags().Lookup(f.name)
		if flag == nil {
			t.Fatalf("--%s is not registered on the drift command", f.name)
		}
		if flag.DefValue != f.def {
			t.Errorf("--%s defaults to %q, want %q", f.name, flag.DefValue, f.def)
		}
	}
	for _, tc := range []struct {
		name    string
		args    []string
		cluster string
		execVia string
		sbx     bool
	}{
		{name: "the default routes to the control compare", cluster: clusterControl},
		{name: "--cluster control routes to the control compare", args: []string{"--cluster", clusterControl}, cluster: clusterControl},
		{name: "--cluster gt-sbx routes to the sbx compare", args: []string{"--cluster", clusterSbx, "--exec-via", "docker-exec:gt-sbx-ctx:sandbox-node"}, cluster: clusterSbx, execVia: "docker-exec:gt-sbx-ctx:sandbox-node", sbx: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var parsed clusterDriftFlags
			cmd := &cobra.Command{Use: "drift"}
			registerClusterDriftFlags(cmd, &parsed)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatalf("parsing %q: %v", tc.args, err)
			}
			flags := driftDepsFor(io.Discard, parsed)
			if flags.cluster != tc.cluster || flags.execVia != tc.execVia {
				t.Fatalf("the flags reached the run as cluster %q and exec-via %q, want %q and %q", flags.cluster, flags.execVia, tc.cluster, tc.execVia)
			}
			if tc.sbx {
				d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
				d.cluster, d.execVia = flags.cluster, flags.execVia
				// The route is judged by the render and the read it makes, not by
				// the compare's status, which the sandbox tests above already hold.
				_ = compareDriftForCluster(context.Background(), d)
				if len(seam.renders) != 1 {
					t.Fatalf("rendered the gt-sbx set %d times, want once; printed:\n%s", len(seam.renders), out)
				}
				if want := "docker --context gt-sbx-ctx exec sandbox-node kubectl --kubeconfig /etc/kubernetes/admin.conf -n openshell get service -o json"; len(seam.reads) != 1 || seam.reads[0] != want {
					t.Errorf("reads %q, want one sandbox read through --exec-via %q", seam.reads, want)
				}
				return
			}
			d, out, _ := driftTestSeams(t, nil)
			d.cluster, d.execVia = flags.cluster, flags.execVia
			var reads []string
			d.kubectl = driftRecordReads(func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 1, nil
			}, &reads)
			// The read fails on purpose: the route is the first read the control
			// compare makes, and its unreadable status is not what this row holds.
			_ = compareDriftForCluster(context.Background(), d)
			if len(reads) == 0 || !strings.HasPrefix(reads[0], "deployment/") {
				t.Fatalf("reads %q, want the control compare's Deployment reads first; printed:\n%s", reads, out)
			}
		})
	}
}

// TestClusterDriftSbxFlagsUnknownCluster holds a --cluster name the compare does
// not know to a refusal, exit 2, that names both clusters it knows. The refusal
// comes before the exceptions file, the town, any render and any read, so a typo
// never touches the control cluster.
func TestClusterDriftSbxFlagsUnknownCluster(t *testing.T) {
	t.Parallel()
	for _, cluster := range []string{"gt-prod", "GT-SBX", "sbx"} {
		t.Run(cluster, func(t *testing.T) {
			t.Parallel()
			d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
			d.cluster = cluster
			d.execVia = "docker-exec:gt-sbx-ctx:sandbox-node"
			var touched []string
			d.render.findTown = func() (string, error) {
				touched = append(touched, "findTown")
				return "", errors.New("the town was read")
			}
			d.exceptions = func() []byte {
				touched = append(touched, "exceptions")
				return nil
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d; error %v", got, driftExitUnreadable, err)
			}
			for _, want := range []string{clusterControl, clusterSbx} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v, want one naming %q", err, want)
				}
			}
			if len(touched) != 0 {
				t.Errorf("read %q before refusing, want nothing", touched)
			}
			if len(seam.reads) != 0 || len(seam.renders) != 0 {
				t.Errorf("read %q and rendered %d times, want nothing", seam.reads, len(seam.renders))
			}
			if out.Len() != 0 {
				t.Errorf("printed %q, want nothing", out)
			}
		})
	}
}

// sbxChartFixturePath is the sbx package's trimmed copy of the pinned OpenShell
// chart's helm output, which that package's own render tests parse.
const sbxChartFixturePath = "../../deploy/k8s/sbx/testdata/openshell-trimmed.yaml"

// TestClusterDriftSbxRenderedKindsAreOnTheKindTable holds every kind the two
// rendered-set fixtures hold to clusterTargetKinds: the static set SbxStatic
// returns and the chart objects the production OpenShell parses from the chart
// fixture, whose hook documents and Secret it drops, so they are not checked. A
// kind a fixture gains fails here rather than at run time, where the guarded
// read runner refuses any kind the table does not name (gt-e79lff).
func TestClusterDriftSbxRenderedKindsAreOnTheKindTable(t *testing.T) {
	t.Parallel()
	static, err := k8s.SbxStatic()
	if err != nil {
		t.Fatalf("reading the gt-sbx static set: %v", err)
	}
	chartRaw, err := os.ReadFile(filepath.FromSlash(sbxChartFixturePath))
	if err != nil {
		t.Fatalf("reading the chart fixture %s: %v", sbxChartFixturePath, err)
	}
	// The chart fixture stands in for helm's output: OpenShell parses it with the
	// production parser and never runs helm itself.
	chart, err := sbx.OpenShell(context.Background(), func(context.Context, string, ...string) ([]byte, error) {
		return chartRaw, nil
	}, "/sbx/chart", "/sbx/values.yaml")
	if err != nil {
		t.Fatalf("parsing the chart fixture %s: %v", sbxChartFixturePath, err)
	}
	objects := make([]k8s.StaticObject, 0, len(static)+len(chart.Objects))
	objects = append(objects, static...)
	objects = append(objects, chart.Objects...)
	for _, object := range objects {
		// readSbxLive lowercases the kind before the read runner checks it, so the
		// table is checked here the way the read checks it.
		if kind := strings.ToLower(object.Kind); !isClusterTargetKind(kind) {
			t.Errorf("the rendered %s %s is a kind clusterTargetKinds does not hold, so the drift read would refuse it; add the kind's row", object.Kind, object.Name)
		}
	}
}

// TestClusterDriftSbxControlExecViaIsRefused holds --exec-via with the control
// cluster, and with the default one, to a refusal that names the flag and the
// cluster before anything is read: the exceptions file, the town, the render and
// kubectl stay untouched, so a flag the control compare does not use never reads
// the control cluster.
func TestClusterDriftSbxControlExecViaIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, cluster string }{
		{name: "the default cluster", cluster: ""},
		{name: "--cluster control", cluster: clusterControl},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, seam, out := sbxCompareDeps(t, sbxCompareRecord())
			d.cluster = tc.cluster
			d.execVia = "docker-exec:gt-sbx-ctx:sandbox-node"
			var touched []string
			d.exceptions = func() []byte {
				touched = append(touched, "exceptions")
				return k8s.DriftExceptionsYAML
			}
			d.now = driftExceptionsNow
			d.render.findTown = func() (string, error) {
				touched = append(touched, "findTown")
				return "", errors.New("the town was read")
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d; error %v", got, driftExitUnreadable, err)
			}
			for _, want := range []string{"--exec-via", clusterControl, d.execVia} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v, want one naming %q", err, want)
				}
			}
			if len(touched) != 0 {
				t.Errorf("read %q before refusing, want nothing", touched)
			}
			if len(seam.reads) != 0 || len(seam.renders) != 0 {
				t.Errorf("read %q and rendered %d times, want nothing", seam.reads, len(seam.renders))
			}
			if out.Len() != 0 {
				t.Errorf("printed %q, want nothing", out)
			}
		})
	}
}
