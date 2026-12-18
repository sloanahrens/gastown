package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

// planServerSideRole is a rendered Role the cluster lacks, with rules for the drift builder.
const planServerSideRole = "\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: planted-role\n  namespace: gt\nrules: [{verbs: [get], resources: [configmaps]}]\n"

// TestPlanServerSideCreate: a Role or ClusterRole the cluster lacks is created
// server-side, one it holds is not, the rest make no call, and a failed read is an error.
func TestPlanServerSideCreate(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the apiserver refused the get")
	roleGet := []string{"get", "role/gt-new-role", "-n", "gt", "--ignore-not-found", "-o", "json"}
	clusterRoleGet := []string{"get", "clusterrole/gt-new-binder", "--ignore-not-found", "-o", "json"}
	role := planLiveDeployment{Kind: roleKind, Name: "gt-new-role", Namespace: "gt"}
	tests := []struct {
		name    string
		read    planLiveDeployment
		live    string
		fail    error
		wantGet []string
		want    bool
	}{
		{"an absent Role is created server-side", role, "", nil, roleGet, true},
		{"a Role the cluster holds is not", role, `{"kind":"Role"}`, nil, roleGet, false},
		{"an absent ClusterRole is created server-side", planLiveDeployment{Kind: clusterRoleKind, Name: "gt-new-binder"}, "", nil, clusterRoleGet, true},
		{"deployer-policy makes no call", planLiveDeployment{Kind: clusterRoleKind, Name: planPolicyName}, "", nil, nil, false},
		{"a RoleBinding makes no call", planLiveDeployment{Kind: roleBindingKind, Name: "gt-bind", Namespace: "gt"}, "", nil, nil, false},
		{"a failed read is an error", role, "", errRead, roleGet, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			kube := planAnswerKube(t, tt.wantGet, tt.live, tt.fail, &calls, "want only the row's kubectl call")
			got, err := planServerSideCreate(context.Background(), kube, tt.read)
			if (calls > 0) != (tt.wantGet != nil) || got != tt.want || (err != nil) != (tt.fail != nil) ||
				(err != nil && (!errors.Is(err, tt.fail) || !strings.HasPrefix(err.Error(), "gt town cluster plan:"))) {
				t.Errorf("planServerSideCreate = %t, %v after %d calls; want %t, the read's error %v, a call %t", got, err, calls, tt.want, tt.fail, tt.wantGet != nil)
			}
		})
	}
}

// TestClusterShapePlanServerSideRunnerRead: the server-side create fake answers a forgejo runner read as unchanged and fails a runner name in another namespace.
func TestClusterShapePlanServerSideRunnerRead(t *testing.T) {
	t.Parallel()
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc {
		return planAnswerKube(rec, nil, "", nil, new(int), "want only the row's kubectl call")
	})
}

// TestClusterShapePlanServerSideForNewRole: the fake refuses the Role's unnamed create
// as the sitting met and passes the server-side one; only the Role is server_side, and
// a failed server-side read ends the plan.
func TestClusterShapePlanServerSideForNewRole(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the apiserver refused the get")
	d := clusterRenderDepsAt(t, planTown(t), io.Discard)
	d.render = func(w io.Writer, m k8sdaemon.Manifests) error {
		if err := k8sdaemon.Render(w, m); err != nil {
			return err
		}
		_, err := io.WriteString(w, planServerSideRole)
		return err
	}
	for _, readErr := range []error{nil, errRead} {
		dir := planOut(t)
		base := planKubectlRendered(t, dir, planStaticLive(t), nil)
		gets := 0
		kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
			// The Role's first get is its compare; the second is the server-side read.
			if resource, _, ok := planGetOf(name, args); ok && resource == "role/planted-role" {
				gets++
				if gets == 2 && readErr != nil {
					return "", 1, readErr
				}
			}
			// The render names each file NN-kind-name.yaml (town_cluster_render.go).
			file, _, ok := planDryRunOf(name, args)
			if !ok || !strings.HasSuffix(file, "-role-planted-role.yaml") {
				return base(ctx, cwd, env, name, args...)
			}
			if !slices.Contains(args, "--server-side") {
				return `Error from server (Forbidden): roles.rbac.authorization.k8s.io "planted-role" is forbidden`, 1, nil
			}
			return "role.rbac.authorization.k8s.io/planted-role serverside-applied (server dry run)", 0, nil
		}
		err := runTownClusterPlan(context.Background(), d, kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON)
		if readErr != nil {
			if !errors.Is(err, readErr) {
				t.Fatalf("runTownClusterPlan = %v, want the Role read's error", err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("after the failed read, stat %s = %v, want it absent", planFileName, statErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("running the plan: %v", err)
		}
		rec, _ := readPlanRecord(t, dir)
		if gets != 2 {
			t.Errorf("the Role was read %d times, want 2: the compare, then the server-side read", gets)
		}
		listed := map[string]planFile{}
		for _, file := range planListedFiles(t, dir) {
			listed[file.Name] = file
		}
		for _, rf := range rec.Files {
			kind, _, name := planFileHead(t, listed[rf.Name])
			isRole := kind == roleKind && name == "planted-role"
			if rf.ServerSide != isRole || isRole && rf.Change != string(planChangeSpec) {
				t.Errorf("plan.json records %s %s server_side %t change %q, want server_side %t and the Role's change %q", kind, name, rf.ServerSide, rf.Change, isRole, planChangeSpec)
			}
		}
	}
}

// TestClusterShapePlanServerSideSbxRecordsNone: the gt-sbx plan returns before the
// server-side read, so no record of it is server_side, a Role it lacks included.
func TestClusterShapePlanServerSideSbxRecordsNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	role := k8s.StaticObject{APIVersion: "rbac.authorization.k8s.io/v1", Kind: roleKind, Name: "planted-role", Namespace: "gt", Doc: []byte(planServerSideRole)}
	objects := append(sbxPlanObjects(t), role)
	if err := runTownClusterPlan(context.Background(), sbxPlanDeps(t, objects), sbxPlanKube(t, map[string]string{}), io.Discard, dir, sbxPlanFlags(), atomicfile.WriteJSON); err != nil {
		t.Fatalf("runTownClusterPlan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	roles := 0
	for _, rf := range rec.Files {
		if rf.ServerSide {
			t.Errorf("the gt-sbx plan records %s server_side", rf.Name)
		}
		if strings.HasSuffix(rf.Name, "-role-planted-role.yaml") {
			roles++
		}
	}
	if roles != 1 {
		t.Errorf("the gt-sbx plan lists %d Role records, want the planted Role", roles)
	}
}
