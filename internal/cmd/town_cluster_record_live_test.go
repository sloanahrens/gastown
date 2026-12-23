package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// liveFakeCluster answers kubectl's reads from answers, fails the resources
// named in errs, and records every argument list.
type liveFakeCluster struct {
	answers map[string]string
	errs    map[string]error
	calls   [][]string
}

func (f *liveFakeCluster) run(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
	f.calls = append(f.calls, args)
	return f.answers[args[1]], 0, f.errs[args[1]]
}

func liveDeps(f *liveFakeCluster) clusterDriftDeps { return clusterDriftDeps{kubectl: f.run} }

// TestTownClusterRecordLiveObjectsReads holds readLiveObjects to the six objects
// it reads and the only call it makes: a get of each.
func TestTownClusterRecordLiveObjectsReads(t *testing.T) {
	t.Parallel()
	objects := map[string]string{
		"deployment/daemon":       `{"metadata":{"name":"daemon"}}`,
		"deployment/dashboard":    `{"metadata":{"name":"dashboard"}}`,
		"deployment/trackerd":     `{"metadata":{"name":"trackerd"}}`,
		"deployment/bd-gateway":   `{"metadata":{"name":"bd-gateway"}}`,
		"cronjob/tracker-backup":  `{"metadata":{"name":"tracker-backup"}}`,
		"deployment/people-eater": `{"metadata":{"name":"people-eater"}}`,
	}
	fake := &liveFakeCluster{answers: objects}
	live, err := readLiveObjects(context.Background(), liveDeps(fake), "gt")
	if err != nil {
		t.Fatalf("readLiveObjects() error = %v", err)
	}
	for name, object := range map[string]map[string]any{
		"daemon": live.daemon, "dashboard": live.dashboard, "trackerd": live.tracker,
		"bd-gateway": live.gateway, "tracker-backup": live.backup,
		"people-eater": live.peopleEater,
	} {
		metadata, _ := object["metadata"].(map[string]any)
		if object == nil || metadata["name"] != name {
			t.Errorf("readLiveObjects() returned %v for the %s, want its live object", object, name)
		}
	}
	if len(fake.calls) != len(objects) {
		t.Fatalf("kubectl called %d times, want %d", len(fake.calls), len(objects))
	}
	for _, args := range fake.calls {
		if len(args) == 0 || args[0] != "get" {
			t.Errorf("kubectl called with %v, want a get", args)
		}
	}
}

// TestTownClusterRecordLiveObjectsAbsent holds the objects a cluster may not hold
// to nil with no error, while the required ones are still read.
func TestTownClusterRecordLiveObjectsAbsent(t *testing.T) {
	t.Parallel()
	fake := &liveFakeCluster{answers: map[string]string{
		"deployment/daemon":     `{"metadata":{"name":"daemon"}}`,
		"deployment/bd-gateway": `{"metadata":{"name":"bd-gateway"}}`,
	}}
	live, err := readLiveObjects(context.Background(), liveDeps(fake), "gt")
	if err != nil {
		t.Fatalf("readLiveObjects() error = %v", err)
	}
	if live.daemon == nil || live.gateway == nil {
		t.Errorf("readLiveObjects() read daemon %v and gateway %v, want both", live.daemon, live.gateway)
	}
	if live.dashboard != nil || live.tracker != nil || live.backup != nil || live.peopleEater != nil {
		t.Errorf("absent objects came back as dashboard %v, tracker %v, backup %v, people-eater %v, want nil", live.dashboard, live.tracker, live.backup, live.peopleEater)
	}
}

// TestTownClusterRecordLiveObjectsRefuses drives every refusal: a read error on
// each object, and the absence of either required object.
func TestTownClusterRecordLiveObjectsRefuses(t *testing.T) {
	t.Parallel()
	const daemon = `{"metadata":{"name":"daemon"}}`
	const gateway = `{"metadata":{"name":"bd-gateway"}}`
	for _, tc := range []struct {
		name, errOn, absent, wantErr string
	}{
		{name: "a read error on the daemon", errOn: "deployment/daemon", wantErr: "reading the live deployment/daemon"},
		{name: "a read error on the dashboard", errOn: "deployment/dashboard", wantErr: "reading the live deployment/dashboard"},
		{name: "a read error on trackerd", errOn: "deployment/trackerd", wantErr: "reading the live deployment/trackerd"},
		{name: "a read error on the bd gateway", errOn: "deployment/bd-gateway", wantErr: "reading the live deployment/bd-gateway"},
		{name: "a read error on the backup CronJob", errOn: "cronjob/tracker-backup", wantErr: "reading the live cronjob/tracker-backup"},
		{name: "a read error on the people-eater Deployment", errOn: "deployment/people-eater", wantErr: "reading the live deployment/people-eater"},
		{name: "an absent daemon", absent: "deployment/daemon", wantErr: "does not hold the deployment/daemon"},
		{name: "an absent gateway", absent: "deployment/bd-gateway", wantErr: "does not hold the deployment/bd-gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &liveFakeCluster{
				answers: map[string]string{"deployment/daemon": daemon, "deployment/bd-gateway": gateway},
				errs:    map[string]error{},
			}
			if tc.errOn != "" {
				fake.errs[tc.errOn] = errors.New("kubectl is unreachable")
			}
			delete(fake.answers, tc.absent)
			live, err := readLiveObjects(context.Background(), liveDeps(fake), "gt")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("readLiveObjects() error = %v, want %q", err, tc.wantErr)
			}
			if live.daemon != nil || live.dashboard != nil || live.tracker != nil || live.gateway != nil || live.backup != nil || live.peopleEater != nil {
				t.Errorf("readLiveObjects() returned objects with the error: %+v", live)
			}
		})
	}
}
