package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/polecatimage"
)

// The engine prune's fixtures are hand-built listings: each container, image and
// volume is the map docker inspect would print, with only the fields the planner
// reads. Ids are full-length and hex, as docker prints them.

// engHex64 is a container id, the digest part of an image id, or an anonymous
// volume's name.
func engHex64(c byte) string { return strings.Repeat(string(c), 64) }

// engImageID is an image id, as docker prints it.
func engImageID(c byte) string { return "sha256:" + engHex64(c) }

// engAgo is the RFC 3339 time d before the fixture's first instant.
func engAgo(d time.Duration) string {
	return ciCacheTestStart.Add(-d).Format(time.RFC3339Nano)
}

// engCtr is a container inspect with its status, image and volume mounts, stopped
// for as long as it has existed: a job that ran and stopped at once.
func engCtr(id byte, image byte, status string, created time.Duration, volumes ...string) map[string]any {
	return engCtrStopped(id, image, status, created, created, volumes...)
}

// engCtrStopped is engCtr with the instant it stopped named, so created-stopped is
// how long it ran. docker prints the zero finish time for a container that never
// ran, which is status "created"; every other status here is one that ran and
// stopped.
func engCtrStopped(id byte, image byte, status string, created, stopped time.Duration, volumes ...string) map[string]any {
	mounts := make([]map[string]any, 0, len(volumes))
	for _, v := range volumes {
		mounts = append(mounts, map[string]any{"Type": "volume", "Name": v})
	}
	finished := "0001-01-01T00:00:00Z"
	if status == "exited" || status == "dead" {
		finished = engAgo(stopped)
	}
	return map[string]any{
		"Id":      engHex64(id),
		"Image":   engImageID(image),
		"Created": engAgo(created),
		"State":   map[string]any{"Status": status, "FinishedAt": finished},
		"Mounts":  mounts,
	}
}

// engImg is an image inspect with its tags and rootfs layers.
func engImg(id byte, created time.Duration, layers []string, tags ...string) map[string]any {
	return map[string]any{
		"Id":       engImageID(id),
		"RepoTags": tags,
		"Created":  engAgo(created),
		"RootFS":   map[string]any{"Type": "layers", "Layers": layers},
	}
}

// engDigestImg is engImg with a RepoDigests entry naming repo.
func engDigestImg(id byte, created time.Duration, repo string) map[string]any {
	img := engImg(id, created, nil)
	img["RepoDigests"] = []string{repo + "@sha256:" + engHex64(id)}
	return img
}

// engVol is a volume inspect.
func engVol(name string, created time.Duration) map[string]any {
	return map[string]any{"Name": name, "CreatedAt": engAgo(created)}
}

// engListing is the JSON the list program prints for the given objects, with a
// data root of 40 GiB.
func engListing(t *testing.T, containers, images, volumes []map[string]any) []byte {
	t.Helper()
	out, err := json.Marshal(map[string]any{
		"data_root_kib": int64(40 << 20),
		"containers":    containers,
		"images":        images,
		"volumes":       volumes,
	})
	if err != nil {
		t.Fatalf("encoding the listing: %v", err)
	}
	return out
}

// engDecode decodes a listing the way the daemon reads the list program's output.
func engDecode(t *testing.T, raw []byte) ciEngineListing {
	t.Helper()
	l, err := parseCIEngineListing(raw)
	if err != nil {
		t.Fatalf("the listing does not decode: %v", err)
	}
	return l
}

// engineBaseListing is the engine the keep-rule test plans over. Each comment
// names the rule the object exercises.
func engineBaseListing(t *testing.T) ciEngineListing {
	t.Helper()
	const (
		layerA = "sha256:layer-a"
		layerB = "sha256:layer-b"
		layerC = "sha256:layer-c"
	)
	containers := []map[string]any{
		// A running container uses the daemon image and the volume 0s: both stay.
		engCtr('1', '2', "running", 1*time.Hour, engHex64('0')),
		// A running container from 300 hours ago uses a ci-base image: it stays.
		engCtr('3', 'd', "running", 300*time.Hour),
		// A stopped container older than the unused age goes, and the image it used
		// stops being used with it.
		engCtr('4', 'e', "exited", 100*time.Hour),
		// A stopped container from an hour ago stays: it is too new to prune.
		engCtr('5', '8', "exited", 1*time.Hour),
	}
	images := []map[string]any{
		// ci-base:latest and ci-base:gate-tools share one id: both tags are the latest.
		engImg('a', 2*time.Hour, []string{layerA, layerB, layerC}, "ci-base:latest", "ci-base:gate-tools"),
		// The id before the latest: the rollback, kept.
		engImg('b', 30*time.Hour, []string{layerA, layerB, "sha256:layer-d"}, "ci-base:jq17"),
		// An older ci-base id no container uses: removed, with no age gate.
		engImg('c', 200*time.Hour, []string{layerA, "sha256:layer-e", "sha256:layer-f"}, "ci-base:pre-jq17"),
		// An older ci-base id a running container uses: kept.
		engImg('d', 300*time.Hour, []string{layerA, layerB, "sha256:layer-g"}, "ci-base:pre-gate-tools"),
		// A daemon CI build from 100 hours ago that nothing uses: removed.
		engImg('e', 100*time.Hour, []string{layerA, "sha256:layer-h"}, "gastown-daemon:ci-1"),
		// A daemon CI build a running container uses: kept.
		engImg('2', 100*time.Hour, []string{layerA, "sha256:layer-i"}, "gastown-daemon:ci-2"),
		// A postgres image from 100 hours ago that nothing uses: removed.
		engImg('9', 100*time.Hour, []string{"sha256:layer-j"}, "pgvector/pgvector:pg16"),
		// An image from an hour ago, used by a stopped container that stays: kept.
		engImg('8', 1*time.Hour, []string{"sha256:layer-k"}, "alpine:3.19"),
		// An untagged image from 400 hours ago whose layers are the first two of the
		// latest base: its parent. docker refuses to remove a parent with children, so
		// it stays.
		engImg('7', 400*time.Hour, []string{layerA, layerB}),
		// An untagged image from 400 hours ago that nothing else builds on: removed.
		engImg('6', 400*time.Hour, []string{"sha256:layer-l"}),
		// A kept repository that is not ci-base, old and unused: kept by name.
		engImg('5', 400*time.Hour, []string{"sha256:layer-m"}, "org/tools:1"),
		// A daemon CI build from an hour ago that nothing uses: kept, as too new.
		engImg('4', 1*time.Hour, []string{layerA, "sha256:layer-n"}, "gastown-daemon:ci-3"),
	}
	volumes := []map[string]any{
		// Anonymous and used by the running container: kept.
		engVol(engHex64('0'), 30*time.Hour),
		// Anonymous, unused and older than the age: removed.
		engVol(engHex64('1'), 30*time.Hour),
		// A 32-hex name is not the shape docker gives an anonymous volume: kept.
		engVol(strings.Repeat("2", 32), 30*time.Hour),
		// Anonymous and too new: kept.
		engVol(engHex64('3'), 1*time.Hour),
		// A named volume the gate uses: never a candidate.
		engVol("ci-gocache", 400*time.Hour),
	}
	return engDecode(t, engListing(t, containers, images, volumes))
}

// TestCIEnginePruneKeepsCIBaseAndUsedImages: the planner keeps the ci-base latest
// tag's id, every tag on it, and the one id before it; keeps images a container
// that stays uses, images in a kept repository, and a parent of a kept image; and
// removes the rest, with the stopped container's image freed by its removal.
func TestCIEnginePruneKeepsCIBaseAndUsedImages(t *testing.T) {
	t.Parallel()
	plan, err := planCIEnginePrune(engineBaseListing(t), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base", "org/tools"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}

	gotImages := map[string]bool{}
	for _, img := range plan.images {
		gotImages[img.ID] = true
	}
	wantImages := []string{engImageID('c'), engImageID('e'), engImageID('9'), engImageID('6')}
	if len(gotImages) != len(wantImages) {
		t.Errorf("planned images = %v, want exactly %v", gotImages, wantImages)
	}
	for _, id := range wantImages {
		if !gotImages[id] {
			t.Errorf("image %s is not planned for removal", id)
		}
	}

	if len(plan.containers) != 1 || plan.containers[0].ID != engHex64('4') {
		t.Errorf("planned containers = %+v, want only the old stopped container", plan.containers)
	}
	if len(plan.volumes) != 1 || plan.volumes[0].Name != engHex64('1') {
		t.Errorf("planned volumes = %+v, want only the unused anonymous volume", plan.volumes)
	}

	// A child goes before its parent: the removal order is most layers first.
	for i := 1; i < len(plan.images); i++ {
		if len(plan.images[i].RootFS.Layers) > len(plan.images[i-1].RootFS.Layers) {
			t.Errorf("images planned %d before %d: a parent would go before its child", i-1, i)
		}
	}
}

// TestCIEnginePruneKeepsTheBaseTheRollbackAndInUseImagesAtOneHour: the shortest
// unused age the patrol accepts frees more stopped containers and volumes but keeps
// every image the base rule or a container that stays protects: ci-base:latest, the
// rollback id before it, and the image each running container uses.
func TestCIEnginePruneKeepsTheBaseTheRollbackAndInUseImagesAtOneHour(t *testing.T) {
	t.Parallel()
	plan, err := planCIEnginePrune(engineBaseListing(t), ciCacheTestStart, 48*time.Hour, time.Hour, []string{"ci-base", "org/tools"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	planned := map[string]bool{}
	for _, img := range plan.images {
		planned[img.ID] = true
	}
	for _, keep := range []struct {
		id   string
		what string
	}{
		{engImageID('a'), "the ci-base:latest image"},
		{engImageID('b'), "the rollback image before latest"},
		{engImageID('2'), "the image the running container uses"},
		{engImageID('d'), "the ci-base image the running container uses"},
	} {
		if planned[keep.id] {
			t.Errorf("%s (%s) is planned for removal at a one-hour unused age", keep.what, keep.id)
		}
	}
}

// TestCIEnginePruneKeepsCurrentLatestAndItsImmediatePredecessor: the ci-base rollback
// is the id built just before the latest tag's id, not the newest other id. A base
// built after the latest, under another tag, waits out the age like any image;
// one past the age goes, as does an older one.
func TestCIEnginePruneKeepsCurrentLatestAndItsImmediatePredecessor(t *testing.T) {
	t.Parallel()
	images := []map[string]any{
		// The latest tag's id, built 50 hours ago: kept.
		engImg('a', 50*time.Hour, []string{"sha256:layer-a"}, "ci-base:latest"),
		// The id built just before the latest: the rollback, kept.
		engImg('b', 100*time.Hour, []string{"sha256:layer-b"}, "ci-base:jq17"),
		// The newest other id, built two hours ago under another tag: not kept by
		// the rollback rule, but younger than the age, so it waits like any image.
		engImg('c', 2*time.Hour, []string{"sha256:layer-c"}, "ci-base:pre-gate-tools"),
		// An older id: removed.
		engImg('d', 200*time.Hour, []string{"sha256:layer-d"}, "ci-base:pre-jq17"),
		// Another id not kept by the rule and past the age: removed.
		engImg('e', 150*time.Hour, []string{"sha256:layer-e"}, "ci-base:stale-build"),
	}
	plan, err := planCIEnginePrune(engDecode(t, engListing(t, nil, images, nil)), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	got := map[string]bool{}
	for _, img := range plan.images {
		got[img.ID] = true
	}
	for _, id := range []string{engImageID('a'), engImageID('b')} {
		if got[id] {
			t.Errorf("image %s is planned for removal, want the latest and its predecessor kept", id)
		}
	}
	if got[engImageID('c')] {
		t.Errorf("image %s is planned for removal, want a base younger than the age to wait it out", engImageID('c'))
	}
	for _, id := range []string{engImageID('d'), engImageID('e')} {
		if !got[id] {
			t.Errorf("image %s is not planned for removal", id)
		}
	}
	if len(plan.images) != 2 {
		t.Errorf("planned %d images, want exactly 2", len(plan.images))
	}
}

// TestCIEnginePruneKeepReposProtectASharedCIBaseImage: an image tagged with a kept
// repository other than ci-base stays, even when it is also tagged ci-base and is
// neither the latest nor its predecessor. ci-base in the list does not shield an
// image: an old base with no other kept tag goes.
func TestCIEnginePruneKeepReposProtectASharedCIBaseImage(t *testing.T) {
	t.Parallel()
	images := []map[string]any{
		engImg('a', 2*time.Hour, []string{"sha256:layer-a"}, "ci-base:latest"),
		// The rollback: kept whatever the keep list names.
		engImg('6', 50*time.Hour, []string{"sha256:layer-p"}, "ci-base:jq17"),
		// Old, ci-base-tagged, and tagged with org/tools: kept only by that name.
		engImg('b', 300*time.Hour, []string{"sha256:layer-b"}, "ci-base:pre-tools", "org/tools:1"),
		// Old, ci-base-tagged, with no other kept tag: removed.
		engImg('c', 400*time.Hour, []string{"sha256:layer-c"}, "ci-base:pre-jq17"),
	}
	listing := engDecode(t, engListing(t, nil, images, nil))

	for name, tc := range map[string]struct {
		keepRepos []string
		wantB     bool
	}{
		"org/tools is kept, so its shared image stays":    {keepRepos: []string{"ci-base", "org/tools"}, wantB: true},
		"ci-base alone does not shield a shared base tag": {keepRepos: []string{"ci-base"}, wantB: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 24*time.Hour, tc.keepRepos)
			if err != nil {
				t.Fatalf("planning: %v", err)
			}
			got := map[string]bool{}
			for _, img := range plan.images {
				got[img.ID] = true
			}
			if got[engImageID('b')] == tc.wantB {
				t.Errorf("shared image planned for removal = %v, want %v", got[engImageID('b')], !tc.wantB)
			}
			if !got[engImageID('c')] {
				t.Errorf("the old ci-base image with no kept tag is not planned for removal")
			}
			if got[engImageID('a')] || got[engImageID('6')] {
				t.Errorf("the latest or its predecessor is planned for removal")
			}
		})
	}
}

// TestPlanCIEnginePruneRegistryBase: the two newest registry ci-base images stay
// by tag or digest; the oldest of three old ones goes, another registry
// repository follows the age rule, and a local ci-base:latest and rollback stay.
func TestPlanCIEnginePruneRegistryBase(t *testing.T) {
	t.Parallel()
	const registryBase = "forgejo:3000/bot-registry/ci-base"
	for name, tc := range map[string]struct {
		images []map[string]any
		want   byte
	}{
		"digest-only registry bases": {
			images: []map[string]any{
				engDigestImg('a', 300*time.Hour, registryBase),
				engDigestImg('b', 200*time.Hour, registryBase),
				engDigestImg('c', 100*time.Hour, registryBase),
			},
			want: 'a',
		},
		"tag-only registry bases beside the local base and rollback": {
			images: []map[string]any{
				engImg('d', 350*time.Hour, nil, registryBase+":old"),
				engImg('e', 250*time.Hour, nil, registryBase+":mid"),
				engImg('f', 150*time.Hour, nil, registryBase+":new"),
				engImg('1', 2*time.Hour, nil, "ci-base:latest"),
				engImg('2', 30*time.Hour, nil, "ci-base:jq17"),
			},
			want: 'd',
		},
		"another registry repository older than the age": {
			images: []map[string]any{
				engDigestImg('9', 300*time.Hour, "forgejo:3000/bot-registry/other"),
			},
			want: '9',
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan, err := planCIEnginePrune(engDecode(t, engListing(t, nil, tc.images, nil)), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
			if err != nil {
				t.Fatalf("planning: %v", err)
			}
			if len(plan.images) != 1 || plan.images[0].ID != engImageID(tc.want) {
				t.Errorf("planned images = %v, want only %s", plan.images, engImageID(tc.want))
			}
		})
	}
}

// TestCIEnginePruneKeepsTestDependencyImagesByDefault: an unused, old Dolt and Ryuk
// test image is kept by the default keep list, so a run never pulls it from Docker
// Hub, and an unrelated old image with the same shape is still planned for removal.
func TestCIEnginePruneKeepsTestDependencyImagesByDefault(t *testing.T) {
	t.Parallel()
	images := []map[string]any{
		engImg('d', 400*time.Hour, []string{"sha256:layer-d"}, "dolthub/dolt-sql-server:2.0.7"),
		engImg('e', 400*time.Hour, []string{"sha256:layer-e"}, "testcontainers/ryuk:0.13.0"),
		// The control row: old, unused, and under no kept repository, so it is planned.
		engImg('f', 400*time.Hour, []string{"sha256:layer-f"}, "org/other:1"),
	}
	listing := engDecode(t, engListing(t, nil, images, nil))

	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 24*time.Hour, agentconfig.DiskMaintenanceDefaultCIEngineKeepRepos)
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	got := map[string]bool{}
	for _, img := range plan.images {
		got[img.ID] = true
	}
	if got[engImageID('d')] {
		t.Errorf("dolthub/dolt-sql-server image planned for removal, want kept by the default keep list")
	}
	if got[engImageID('e')] {
		t.Errorf("testcontainers/ryuk image planned for removal, want kept by the default keep list")
	}
	if !got[engImageID('f')] {
		t.Errorf("unrelated old org/other image not planned for removal")
	}
}

// TestCIEnginePruneRefusesAListingItCannotRead: a listing with a missing figure, an
// id or name in an unexpected shape, or a time it cannot read is refused, never
// planned as empty or with the item read as absent.
func TestCIEnginePruneRefusesAListingItCannotRead(t *testing.T) {
	t.Parallel()
	now := ciCacheTestStart
	ok := func(t *testing.T) ciEngineListing {
		t.Helper()
		return engDecode(t, engListing(t, nil, []map[string]any{engImg('a', 2*time.Hour, nil, "alpine:3")}, nil))
	}
	cases := map[string]func(l *ciEngineListing){
		"no data root figure": func(l *ciEngineListing) { l.DataRootKiB = nil },
		"container id not hex": func(l *ciEngineListing) {
			l.Containers = []ciEngineContainer{{ID: "not-a-container", Image: engImageID('a'), Created: engAgo(time.Hour)}}
		},
		"container image id not docker's": func(l *ciEngineListing) {
			l.Containers = []ciEngineContainer{{ID: engHex64('1'), Image: "alpine", Created: engAgo(time.Hour)}}
		},
		"container time unreadable": func(l *ciEngineListing) {
			l.Containers = []ciEngineContainer{{ID: engHex64('1'), Image: engImageID('a'), Created: "yesterday"}}
		},
		"stopped container finish time unreadable": func(l *ciEngineListing) {
			l.Containers = []ciEngineContainer{{ID: engHex64('1'), Image: engImageID('a'), Created: engAgo(time.Hour)}}
			l.Containers[0].State.Status = "exited"
			l.Containers[0].State.FinishedAt = "yesterday"
		},
		"stopped container finish time before its creation": func(l *ciEngineListing) {
			l.Containers = []ciEngineContainer{{ID: engHex64('1'), Image: engImageID('a'), Created: engAgo(time.Hour)}}
			l.Containers[0].State.Status = "exited"
			l.Containers[0].State.FinishedAt = engAgo(2 * time.Hour)
		},
		"image id not docker's": func(l *ciEngineListing) {
			l.Images = append(l.Images, ciEngineImage{ID: "sha256:short", Created: engAgo(time.Hour)})
		},
		"image time zero": func(l *ciEngineListing) {
			l.Images = append(l.Images, ciEngineImage{ID: engImageID('b'), Created: "0001-01-01T00:00:00Z"})
		},
		"volume name with a space": func(l *ciEngineListing) {
			l.Volumes = append(l.Volumes, ciEngineVolume{Name: "bad name", CreatedAt: engAgo(30 * time.Hour)})
		},
		"volume time missing": func(l *ciEngineListing) {
			l.Volumes = append(l.Volumes, ciEngineVolume{Name: engHex64('4')})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := ok(t)
			mutate(&l)
			if _, err := planCIEnginePrune(l, now, 48*time.Hour, 24*time.Hour, []string{"ci-base"}); err == nil {
				t.Errorf("a listing with %s was planned without an error", name)
			}
		})
	}
}

// newCIEngineFixture is the daemon a CI engine prune test runs: the CI cache
// trim's fixture, with the list program answered from listing and the remove
// program answered from remove.
// engineRemoveAnswers says how the fake engine answers the remove step's docker
// commands: fail makes every docker removal exit 1 with stderr and remove nothing,
// gone makes that failing removal exit 1 with nothing left (the id was freed by an
// earlier argument), short makes docker print one id fewer than it was given and
// leave that id in the engine, garbage makes it print lines naming none, and
// noInspect makes the presence inspect fail to run. inUse is the image ids the
// re-read right before an image removal prints, and rereadReply, when set, is that
// read's answer in full. The zero value is an engine that removes everything it is
// asked to, says so, and has no container whose image is in use.
type engineRemoveAnswers struct {
	fail        bool
	stderr      string
	gone        bool
	short       bool
	garbage     bool
	noInspect   bool
	inUse       []string
	rereadReply *cliReply
	// duOut replaces du's reply when duSet; duFail makes du exit 1; duReply, when
	// set, is du's answer in full, a total on stdout with a non-zero status and the
	// stderr that explains it.
	duOut   string
	duSet   bool
	duFail  bool
	duReply *cliReply
}

// engineDockerIDs returns the ids a docker removal exec was given: the argv after
// the verb words and flags.
func engineDockerIDs(args []string) []string {
	i := slices.Index(args, "docker")
	if i < 0 {
		return nil
	}
	var ids []string
	for _, a := range args[i+1:] {
		switch a {
		case "rm", "rmi", "-f", "volume":
			continue
		}
		ids = append(ids, a)
	}
	return ids
}

func newCIEngineFixture(t *testing.T, mode string, listing []byte, remove engineRemoveAnswers) *ciCacheFixture {
	t.Helper()
	f := newCICacheFixture(t, mode)
	// A failed run raises its attention item through the notifier, so the fixture
	// records the sends rather than running gt.
	f.d.notifier = notifyfake.New()
	// No Actions task runs in the fixture's repositories unless a test says so.
	f.d.diskMaint.runningTasks = func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }
	// held is the set of ids the fake engine still has after a removal that did not
	// take them; the presence inspect echoes the requested ids it holds.
	var heldMu sync.Mutex
	held := map[string]bool{}
	// This fixture's engine prune is due at its first tick: the default interval,
	// and no recorded run.
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneInterval = ""
	delete(f.d.diskMaintSchedule.lastRun, ciEnginePruneName)
	f.cli.answer = func(c cliCall) cliReply {
		verb := cacheTrimVerb(c.args)
		switch {
		case strings.HasPrefix(verb, "get pods "):
			return f.pods
		case strings.Contains(verb, "ci-engine-list"):
			return cliReply{stdout: string(listing)}
		case strings.Contains(verb, "-- du -sk"):
			if remove.duReply != nil {
				return *remove.duReply
			}
			if remove.duFail {
				return cliReply{code: 1, stderr: "du: cannot read"}
			}
			if remove.duSet {
				return cliReply{stdout: remove.duOut}
			}
			return cliReply{stdout: "10485760\t" + ciEngineRoot + "\n"}
		case strings.Contains(verb, "-- docker builder prune"):
			return cliReply{stdout: "Total:\t0B\n"}
		case strings.Contains(verb, "-- docker system df"):
			return cliReply{stdout: "Build Cache 0B 0B\n"}
		case strings.Contains(verb, "ci-engine-in-use"):
			if remove.rereadReply != nil {
				return *remove.rereadReply
			}
			var out strings.Builder
			for _, id := range remove.inUse {
				out.WriteString(id + "\n")
			}
			return cliReply{stdout: out.String()}
		case strings.Contains(verb, " inspect "):
			if remove.noInspect {
				return cliReply{startErr: errors.New("kubectl: could not run")}
			}
			i := slices.Index(c.args, "--format")
			var out strings.Builder
			gone := false
			heldMu.Lock()
			for _, id := range c.args[i+2:] {
				if held[id] {
					out.WriteString(id + "\n")
				} else {
					gone = true
				}
			}
			heldMu.Unlock()
			if gone {
				return cliReply{stdout: out.String(), code: 1, stderr: "Error: No such object"}
			}
			return cliReply{stdout: out.String()}
		case strings.Contains(verb, "-- docker "):
			ids := engineDockerIDs(c.args)
			if remove.fail {
				if !remove.gone {
					heldMu.Lock()
					for _, id := range ids {
						held[id] = true
					}
					heldMu.Unlock()
				}
				return cliReply{code: 1, stderr: remove.stderr}
			}
			if remove.garbage {
				return cliReply{stdout: "garbage\n"}
			}
			if remove.short && len(ids) > 0 {
				heldMu.Lock()
				held[ids[0]] = true
				heldMu.Unlock()
				ids = ids[1:]
			}
			var out strings.Builder
			for _, id := range ids {
				if strings.Contains(verb, "-- docker rmi") {
					out.WriteString("Untagged: some/repo:tag\nDeleted: " + id + "\n")
				} else {
					out.WriteString(id + "\n")
				}
			}
			return cliReply{stdout: out.String()}
		}
		return cliReply{}
	}
	return f
}

// engineDockerExecs returns the exec calls that ran docker with the given verb words.
func engineDockerExecs(f *ciCacheFixture, verb string) []cliCall {
	if verb == "" {
		panic("engineDockerExecs: an empty verb matches no call; name the verb")
	}
	var out []cliCall
	for _, c := range f.execs() {
		if strings.Contains(cacheTrimVerb(c.args)+" ", "-- docker "+verb+" ") {
			out = append(out, c)
		}
	}
	return out
}

// TestEngineDockerExecsRefusesAnEmptyVerb: the helper matches "-- docker <verb> ",
// so an empty verb searches for "-- docker  " (two spaces), which no call contains
// and an assertion built on it cannot fail. The helper panics on an empty verb,
// naming itself, and a named verb is not refused.
func TestEngineDockerExecsRefusesAnEmptyVerb(t *testing.T) {
	t.Parallel()
	f := newCICacheFixture(t, agentconfig.DiskMaintenanceModeApply)

	t.Run("an empty verb panics", func(t *testing.T) {
		defer func() {
			got := recover()
			want := "engineDockerExecs: an empty verb matches no call; name the verb"
			if got != want {
				t.Fatalf("engineDockerExecs(\"\") panic = %v, want %q", got, want)
			}
		}()
		engineDockerExecs(f, "")
	})

	t.Run("a named verb is not refused", func(t *testing.T) {
		if got := engineDockerExecs(f, "rm"); len(got) != 0 {
			t.Fatalf("engineDockerExecs(f, \"rm\") = %d call(s) on a fixture that ran no docker", len(got))
		}
	})
}

// engineExecIndex returns where in the pass's exec calls the first call whose verb
// contains match ran, and false when it never ran.
func engineExecIndex(f *ciCacheFixture, match string) (int, bool) {
	for i, c := range f.execs() {
		if strings.Contains(cacheTrimVerb(c.args), match) {
			return i, true
		}
	}
	return 0, false
}

// engineExecs returns the exec calls whose program is named name.
func engineExecs(f *ciCacheFixture, name string) []cliCall {
	var out []cliCall
	for _, c := range f.execs() {
		if strings.Contains(cacheTrimVerb(c.args), name) {
			out = append(out, c)
		}
	}
	return out
}

// engineAlerts is the recorder the fixture's notifier is.
func engineAlerts(f *ciCacheFixture) *notifyfake.Recorder {
	return f.d.notifier.(*notifyfake.Recorder)
}

// enginePruneItems is the escalations in f that name the CI engine prune: the
// fixture's cache trim volumes fail too and raise their own items (gt-76cz9d).
func enginePruneItems(f *ciCacheFixture) []notifyfake.Call {
	var items []notifyfake.Call
	for _, e := range engineAlerts(f).Escalations() {
		if strings.Contains(e.Escalation.Description, "CI engine prune") {
			items = append(items, e)
		}
	}
	return items
}

// engineConcludedAt asserts the engine prune's last run concluded at at and
// left its failure item open.
func engineConcludedAt(t *testing.T, f *ciCacheFixture, at time.Time) {
	t.Helper()
	if last := f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName); !last.Equal(at) {
		t.Errorf("last run = %v, want the conclusion %v", last, at)
	}
	if open := engineAlerts(f).OpenEscalations(diskMaintFailedKey(ciEnginePruneName)); len(open) != 1 {
		t.Errorf("open items = %+v, want the one a failure raises", open)
	}
}

// TestCIEnginePruneDryRunRemovesNothing: a dry run lists the engine once and runs
// no removal, and names what it would remove in its log.
func TestCIEnginePruneDryRunRemovesNothing(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeDryRun, engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)},
		[]map[string]any{engImg('e', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('1'), 30*time.Hour)},
	), engineRemoveAnswers{})
	f.tick()
	f.drain()

	// engineDockerExecs refuses an empty verb, so each removing verb is named,
	// and the run's own reads are not.
	for _, verb := range []string{"rm", "rmi", "volume rm", "builder prune"} {
		if n := len(engineDockerExecs(f, verb)); n != 0 {
			t.Fatalf("a dry run ran %d docker %q command(s)", n, verb)
		}
	}
	if n := len(engineExecs(f, "ci-engine-list")); n != 1 {
		t.Fatalf("a dry run ran the list program %d time(s), want once", n)
	}
	logs := f.logs.String()
	for _, want := range []string{"dry_run: would remove container", "dry_run: would remove image", "dry_run: would remove volume", "nothing removed"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the dry run's log lacks %q:\n%s", want, logs)
		}
	}
	if last := f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName); last.IsZero() {
		t.Errorf("a dry run that reached a verdict left the engine prune unscheduled")
	}
}

// TestCIEnginePruneDryRunReportsTheCappedPlan: a dry run names only what an apply
// would remove now. Three anonymous volumes against a cap of one list the volume
// created longest ago alone, count one in the summary, and name the other two as
// remaining for a later run.
func TestCIEnginePruneDryRunReportsTheCappedPlan(t *testing.T) {
	t.Parallel()
	listing := engListing(t, nil, nil, []map[string]any{
		engVol(engHex64('1'), 30*time.Hour),
		engVol(engHex64('2'), 70*time.Hour),
		engVol(engHex64('3'), 40*time.Hour),
	})
	limit := 1
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeDryRun, listing, engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
	f.tick()
	f.drain()

	logs := f.logs.String()
	if n := strings.Count(logs, "dry_run: would remove volume"); n != 1 {
		t.Fatalf("the dry run named %d volume(s) to remove, want the one an apply would remove:\n%s", n, logs)
	}
	if want := "dry_run: would remove volume " + engHex64('2'); !strings.Contains(logs, want) {
		t.Errorf("the dry run does not name the volume created longest ago (%q):\n%s", want, logs)
	}
	if want := "would remove 0 containers, 0 images, 1 volumes"; !strings.Contains(logs, want) {
		t.Errorf("the dry run's summary does not count the capped plan (%q):\n%s", want, logs)
	}
	if want := "0 container(s), 0 image(s), 2 volume(s) remain for a later run, over ci_engine_prune_max_per_kind 1"; !strings.Contains(logs, want) {
		t.Errorf("the dry run does not name the volumes over the cap (%q):\n%s", want, logs)
	}
	// engineDockerExecs refuses an empty verb, so each removing verb is named,
	// and the run's own reads are not.
	for _, verb := range []string{"rm", "rmi", "volume rm", "builder prune"} {
		if n := len(engineDockerExecs(f, verb)); n != 0 {
			t.Fatalf("a dry run ran %d docker %q command(s)", n, verb)
		}
	}
}

// TestCIEnginePruneApplyRemovesThePlannedIds: an apply runs one docker command per
// kind over exactly the planned ids, prunes the build cache at the cutoff, and takes
// its verdict from what docker reported removed; a removal docker did not report,
// or did not perform, is a failed run that is tried again soon.
func TestCIEnginePruneApplyRemovesThePlannedIds(t *testing.T) {
	t.Parallel()
	listing := engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)},
		[]map[string]any{engImg('e', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('1'), 30*time.Hour)},
	)

	t.Run("one docker command per kind over the planned ids, and docker's report is the verdict", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
		f.tick()
		f.drain()
		for verb, want := range map[string][]string{
			"rm":        {"docker", "rm", engHex64('4')},
			"rmi":       {"docker", "rmi", "-f", engImageID('e')},
			"volume rm": {"docker", "volume", "rm", engHex64('1')},
		} {
			execs := engineDockerExecs(f, verb)
			if len(execs) != 1 {
				t.Fatalf("docker %s ran %d time(s), want once", verb, len(execs))
			}
			i := slices.Index(execs[0].args, "docker")
			if got := execs[0].args[i:]; !slices.Equal(got, want) {
				t.Errorf("docker %s argv = %q, want %q", verb, got, want)
			}
		}
		prunes := engineDockerExecs(f, "builder prune")
		if len(prunes) != 1 || !slices.Contains(prunes[0].args, "until=6h") {
			t.Errorf("build cache prune = %q, want one run with until=6h", prunes)
		}
		// The list program is shell by design; no removal is. engineDockerExecs
		// refuses an empty verb, so each removing verb is named, and each of its
		// calls is checked. Only the docker argv is a removal; the kubectl exec
		// before it carries its own "-c", naming the container.
		for _, verb := range []string{"rm", "rmi", "volume rm", "builder prune"} {
			for _, c := range engineDockerExecs(f, verb) {
				argv := c.args[slices.Index(c.args, "docker"):]
				if slices.Contains(argv, "sh") || slices.Contains(argv, "-c") {
					t.Errorf("docker %s ran a shell: %q", verb, argv)
				}
			}
		}
		if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
			t.Errorf("a verdict left the engine prune unscheduled")
		}
		if !strings.Contains(f.logs.String(), "removed 1 containers, 1 images, 1 volumes") {
			t.Errorf("the verdict line is missing:\n%s", f.logs.String())
		}
	})

	// A removal docker leaves in place is a failed run: no verdict, its conclusion at
	// the full interval, and a line that says which kind and how the removal ended.
	// Every kind still ran.
	for name, tc := range map[string]struct {
		remove  engineRemoveAnswers
		wantLog string
	}{
		"docker prints one id fewer than planned and keeps it": {
			remove:  engineRemoveAnswers{short: true},
			wantLog: "docker left 1 of 1 planned image(s)",
		},
		"a removal exec fails and the object stays": {
			remove:  engineRemoveAnswers{fail: true, stderr: "volume is in use"},
			wantLog: "(the removal ended: exit status 1, stderr: volume is in use)",
		},
		"the presence check cannot run": {
			remove:  engineRemoveAnswers{garbage: true, noInspect: true},
			wantLog: "presence check could not run",
		},
	} {
		t.Run(name+" is a failed run, concluded at the full interval", func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, tc.remove)
			f.tick()
			f.drain()
			engineConcludedAt(t, f, ciCacheTestStart)
			if !strings.Contains(f.logs.String(), tc.wantLog) {
				t.Errorf("the failed run does not name %q:\n%s", tc.wantLog, f.logs.String())
			}
			// Whatever failed, every kind and the build cache prune still ran, and the
			// size after was read.
			for _, verb := range []string{"rm", "rmi", "volume rm", "builder prune"} {
				if len(engineDockerExecs(f, verb)) != 1 {
					t.Errorf("docker %s ran %d time(s) after a failure, want once", verb, len(engineDockerExecs(f, verb)))
				}
			}
			if len(engineExecs(f, "du -sk")) == 0 {
				t.Errorf("the size after was not read after a failed removal")
			}
		})
	}

	// docker rmi -f exits 1 over an id an earlier argument already freed. The id is
	// gone, so the kind counts as removed and the run reaches a verdict.
	t.Run("a removal that exits 1 over objects already gone is a verdict", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{fail: true, gone: true})
		f.tick()
		f.drain()
		if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
			t.Errorf("ids absent from the engine after the removal did not reach a verdict:\n%s", f.logs.String())
		}
		if !strings.Contains(f.logs.String(), "removed 1 containers, 1 images, 1 volumes") {
			t.Errorf("the verdict line is missing:\n%s", f.logs.String())
		}
	})

	t.Run("docker prints no id but the objects are gone is a verdict", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{garbage: true})
		f.tick()
		f.drain()
		if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
			t.Errorf("objects absent from the engine did not reach a verdict:\n%s", f.logs.String())
		}
	})
}

// TestCIEnginePruneRereadsInUseBeforeRemoval: the plan comes from a listing taken
// earlier, and docker rmi -f refuses an image a running container uses but not one
// a created, not-yet-started container uses. Right before the image removal the run
// re-reads the containers' image ids: a planned image a container now references is
// dropped and its id logged, a re-read that fails or answers with text that is not
// image ids removes no image and fails the run once, and a re-read that finds
// nothing new removes every planned image as before.
func TestCIEnginePruneRereadsInUseBeforeRemoval(t *testing.T) {
	t.Parallel()
	listing := engineFailureListing(t)
	// engImageID('e') is the listing's only planned image.
	inUseID := engImageID('e')

	t.Run("an image a container now references is skipped and logged", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing,
			engineRemoveAnswers{inUse: []string{inUseID}})
		f.tick()
		f.drain()

		if n := len(engineDockerExecs(f, "rmi")); n != 0 {
			t.Errorf("the re-read found the planned image in use and docker rmi still ran %d time(s)", n)
		}
		// The kinds around the image removal still ran, and the run reached a verdict.
		for _, verb := range []string{"rm", "volume rm", "builder prune"} {
			if n := len(engineDockerExecs(f, verb)); n != 1 {
				t.Errorf("docker %s ran %d time(s) beside a skipped image, want once", verb, n)
			}
		}
		if last := f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName); last.IsZero() {
			t.Errorf("a skipped image did not leave a verdict:\n%s", f.logs.String())
		}
		want := strings.TrimPrefix(inUseID, "sha256:")[:12]
		line := engineLogLine(f.logs.String(), "skipped 1 planned image")
		if !strings.Contains(line, want) {
			t.Errorf("the skip line does not name %s:\n%s", want, f.logs.String())
		}
		if !strings.Contains(line, "a container now references") {
			t.Errorf("the skip line does not say why:\n%s", f.logs.String())
		}
	})

	// The failed-read cases share their assertions: no image removed, the run failed
	// and raised its item once, every other step still ran, and the failure is
	// logged once.
	for name, tc := range map[string]struct {
		answers engineRemoveAnswers
		marker  string
	}{
		"a re-read that cannot run removes no image": {
			answers: engineRemoveAnswers{rereadReply: &cliReply{code: 1, stderr: "Error response from daemon: engine unavailable"}},
			marker:  "the in-use read failed (exit status 1",
		},
		"a re-read whose output is not image ids removes no image": {
			answers: engineRemoveAnswers{rereadReply: &cliReply{stdout: "not-an-image-id\n"}},
			marker:  "the in-use read printed a line that is not an image id",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, tc.answers)
			f.tick()
			f.drain()

			if n := len(engineDockerExecs(f, "rmi")); n != 0 {
				t.Errorf("docker rmi ran %d time(s) after a failed re-read, want no image removed", n)
			}
			for _, verb := range []string{"rm", "volume rm", "builder prune"} {
				if n := len(engineDockerExecs(f, verb)); n != 1 {
					t.Errorf("docker %s ran %d time(s) after a failed re-read, want once", verb, n)
				}
			}
			// A failed run: no verdict, its conclusion at the full interval, and one
			// attention item.
			engineConcludedAt(t, f, ciCacheTestStart)
			logs := f.logs.String()
			if n := strings.Count(logs, "no image is removed this run"); n != 1 {
				t.Errorf("the failed re-read is logged %d time(s), want once:\n%s", n, logs)
			}
			if line := engineLogLine(logs, tc.marker); line == "" {
				t.Errorf("no failure line names %q:\n%s", tc.marker, logs)
			}
		})
	}

	t.Run("a re-read that finds nothing new removes every planned image", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
		f.tick()
		f.drain()

		execs := engineDockerExecs(f, "rmi")
		if len(execs) != 1 {
			t.Fatalf("docker rmi ran %d time(s), want once", len(execs))
		}
		i := slices.Index(execs[0].args, "docker")
		if got, want := execs[0].args[i:], []string{"docker", "rmi", "-f", inUseID}; !slices.Equal(got, want) {
			t.Errorf("docker rmi argv = %q, want %q", got, want)
		}
		// The re-read is the step right before the removal: after the container
		// removal and before docker rmi.
		rmAt, rmOK := engineExecIndex(f, " -- docker rm ")
		readAt, readOK := engineExecIndex(f, "ci-engine-in-use")
		rmiAt, rmiOK := engineExecIndex(f, " -- docker rmi ")
		if !rmOK || !readOK || !rmiOK {
			t.Fatalf("an exec is missing: container removal %v, re-read %v, docker rmi %v", rmOK, readOK, rmiOK)
		}
		if !(rmAt < readAt && readAt < rmiAt) {
			t.Errorf("exec order is container removal %d, re-read %d, docker rmi %d; want the re-read right before the removal", rmAt, readAt, rmiAt)
		}
		if last := f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName); last.IsZero() {
			t.Errorf("a re-read that found nothing new did not leave a verdict:\n%s", f.logs.String())
		}
	})
}

// TestCIEnginePruneUsesTheConfiguredUnusedAge: the patrol's ci_engine_unused_age
// reaches the planner and the build cache prune. At 2h a 3h-old stopped container,
// its image and an unused volume go, and docker is told until=2h; at 8h a 7h-old
// container and volume stay, and docker is still told until=8h. An absent setting
// is 6h: a 7h-old one goes and docker is told until=6h.
func TestCIEnginePruneUsesTheConfiguredUnusedAge(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setting    string
		age        time.Duration
		wantRemove bool
		wantUntil  string
	}{
		"absent setting is six hours":       {age: 7 * time.Hour, wantRemove: true, wantUntil: "until=6h"},
		"two hours removes what is older":   {setting: "2h", age: 3 * time.Hour, wantRemove: true, wantUntil: "until=2h"},
		"eight hours keeps what is younger": {setting: "8h", age: 7 * time.Hour, wantRemove: false, wantUntil: "until=8h"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listing := engListing(t,
				[]map[string]any{engCtr('4', 'e', "exited", tc.age)},
				[]map[string]any{engImg('e', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
				[]map[string]any{engVol(engHex64('1'), tc.age)},
			)
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
			f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineUnusedAge = tc.setting
			f.tick()
			f.drain()

			for _, verb := range []string{"rm", "rmi", "volume rm"} {
				want := 0
				if tc.wantRemove {
					want = 1
				}
				if got := len(engineDockerExecs(f, verb)); got != want {
					t.Errorf("docker %s ran %d time(s), want %d:\n%s", verb, got, want, f.logs.String())
				}
			}
			prunes := engineDockerExecs(f, "builder prune")
			if len(prunes) != 1 || !slices.Contains(prunes[0].args, tc.wantUntil) {
				t.Errorf("build cache prune = %q, want one run with %s", prunes, tc.wantUntil)
			}
		})
	}
}

// TestCIEngineRemovedReadsDockersOutput: docker rm and docker volume rm print each
// removed id or name on a line; docker rmi prints Deleted: before each image id and
// Untagged: before each dropped tag, which is not a removal. Anything else names no
// removal, so a plan id docker did not print is missing.
func TestCIEngineRemovedReadsDockersOutput(t *testing.T) {
	t.Parallel()
	r := ciEngineRemoval{kind: "image", ids: []string{"sha256:aaa", "sha256:bbb"}}
	for name, tc := range map[string]struct {
		out     string
		missing []string
	}{
		"both deleted":          {"Untagged: ci-base:old\nDeleted: sha256:aaa\nDeleted: sha256:bbb\n", nil},
		"one deleted":           {"Deleted: sha256:aaa\n", []string{"sha256:bbb"}},
		"only untagged":         {"Untagged: ci-base:old\n", []string{"sha256:aaa", "sha256:bbb"}},
		"garbage":               {"garbage\n", []string{"sha256:aaa", "sha256:bbb"}},
		"empty":                 {"", []string{"sha256:aaa", "sha256:bbb"}},
		"plain lines (rm form)": {"sha256:aaa\nsha256:bbb\n", nil},
		// Captured from the runner's dind (docker 28, containerd image store): a tagged
		// image removed by its full id prints these two lines and no parent layers.
		"captured rmi -f of a tagged id": {"Untagged: forgejo:3000/bot-registry/gastown-daemon:8707a343dbf7\nDeleted: sha256:aaa\n", []string{"sha256:bbb"}},
	} {
		if got := ciEngineMissing(r, []byte(tc.out)); !slices.Equal(got, tc.missing) {
			t.Errorf("%s: missing = %q, want %q", name, got, tc.missing)
		}
	}
}

// TestCIEnginePruneFailsWhenTheEngineIsNotRunning: a runner pod whose dind
// container is not running is a failed run: nothing is listed or removed, the
// conclusion is the full interval, and its item is raised rather than the run read
// as an engine with nothing to prune.
func TestCIEnginePruneFailsWhenTheEngineIsNotRunning(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
	f.pods = cliReply{stdout: ciCachePodsDindWaitingJSON}
	f.tick()
	f.drain()

	if n := len(engineExecs(f, "ci-engine-list")) + len(engineExecs(f, "ci-engine-remove")); n != 0 {
		t.Fatalf("a stopped engine ran %d exec(s), want none", n)
	}
	engineConcludedAt(t, f, ciCacheTestStart)
	if !strings.Contains(f.logs.String(), "not running") {
		t.Errorf("the failed run did not say the engine is not running:\n%s", f.logs.String())
	}
}

// TestCIEnginePruneFailedListingRemovesNothing: a listing that does not decode,
// and a list exec that fails, are failed runs. Neither removes anything, each
// concludes at the full interval, and each raises its item.
func TestCIEnginePruneFailedListingRemovesNothing(t *testing.T) {
	t.Parallel()
	for name, list := range map[string]cliReply{
		"listing does not decode": {stdout: "not json"},
		"list exec fails":         {code: 1, stderr: "Cannot connect to the Docker daemon"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			f.cli.answer = func(c cliCall) cliReply {
				verb := cacheTrimVerb(c.args)
				switch {
				case strings.HasPrefix(verb, "get pods "):
					return f.pods
				case strings.Contains(verb, "ci-engine-list"):
					return list
				}
				return cliReply{}
			}
			f.tick()
			f.drain()
			if n := len(engineExecs(f, "ci-engine-remove")); n != 0 {
				t.Fatalf("a failed listing ran the remove program %d time(s)", n)
			}
			engineConcludedAt(t, f, ciCacheTestStart)
		})
	}
}

// TestCIEngineListToleratesAGoneObject: a container, image or volume CI deletes
// between the list and the inspect makes docker exit 1 after printing the JSON of
// the objects it did inspect. The list program prints that array and hands its
// stderr back; the run uses the listing when every stderr line is docker's
// missing-object report or du's vanished-file report, so an object that went no
// longer makes the pass prune nothing. The docker 29.9.3 lines were captured by the
// overseer on 2026-11-24 18:24 CST on the CI engine; the older forms are kept.
func TestCIEngineListToleratesAGoneObject(t *testing.T) {
	t.Parallel()
	for name, stderr := range map[string]string{
		"older container form": "Error: No such container: gone",
		"older image form":     "Error: No such image: gone",
		"older volume form":    "Error: No such volume: gone",
		// docker 29.9.3, container inspect.
		"docker 29.9.3 container": "Error response from daemon: No such container: gone",
		// docker 29.9.3, image inspect.
		"docker 29.9.3 image": "Error response from daemon: No such image: gone",
		// docker 29.9.3, volume inspect.
		"docker 29.9.3 volume": "Error response from daemon: get gone: no such volume",
		// du's line from the 18:04 failure on the CI engine (hq-wisp-i1jsk).
		"du vanished file": "du: /var/lib/docker/x/fs/tmp/go-build1: No such file or directory",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listing := engineFailureListing(t)
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
			replaceEngineReply(f, "ci-engine-list", cliReply{
				stdout: string(listing),
				stderr: stderr,
				code:   1,
			})
			f.tick()
			f.drain()
			// The listed objects reached the plan: every kind was removed.
			for _, verb := range []string{"rm", "rmi", "volume rm"} {
				if n := len(engineDockerExecs(f, verb)); n != 1 {
					t.Errorf("the listing with %q ran docker %s %d time(s), want once", stderr, verb, n)
				}
			}
			if items := enginePruneItems(f); len(items) != 0 {
				t.Errorf("a listing with %q raised %d failure item(s):\n%s", stderr, len(items), f.logs.String())
			}
		})
	}
}

// TestCIEngineListFailsOnOtherInspectStderr: a list exec that exits non-zero is a
// failed run unless its stderr is only docker's missing-object report and its
// stdout is a complete listing. A line of any other kind, no array, an empty
// stderr, or only kubectl's own lines fails the run, which prunes nothing and
// names its stderr.
func TestCIEngineListFailsOnOtherInspectStderr(t *testing.T) {
	t.Parallel()
	const unrelated = "Cannot connect to the Docker daemon"
	for name, tc := range map[string]struct {
		stderr      string
		withListing bool
		wantInLog   string
	}{
		"an unrelated stderr line": {
			stderr:    unrelated,
			wantInLog: unrelated,
		},
		"a gone line with another stderr line": {
			stderr:      "Error: No such container: gone\nError response from daemon: conflict",
			withListing: true,
			wantInLog:   "the listing exec into the " + ciCacheContainer + " container failed",
		},
		// docker 29.9.3's gone line beside its conflict line: the gone line alone would
		// be tolerated, the conflict line makes the whole listing a failure.
		"a docker 29.9.3 gone line with a conflict line": {
			stderr:      "Error response from daemon: No such container: gone\nError response from daemon: conflict",
			withListing: true,
			wantInLog:   "the listing exec into the " + ciCacheContainer + " container failed",
		},
		"no JSON array on stdout": {
			stderr:    "Error: No such container: gone",
			wantInLog: "the listing exec into the " + ciCacheContainer + " container failed",
		},
		"an empty stderr": {
			withListing: true,
			wantInLog:   "the listing exec into the " + ciCacheContainer + " container failed",
		},
		"kubectl's own line only": {
			stderr:      "command terminated with exit code 1",
			withListing: true,
			wantInLog:   "the listing exec into the " + ciCacheContainer + " container failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), engineRemoveAnswers{})
			reply := cliReply{stderr: tc.stderr, code: 1}
			// A row that carries the listing can only be refused over its stderr,
			// which pins the classifier rather than the parser.
			if tc.withListing {
				reply.stdout = string(engineFailureListing(t))
			}
			replaceEngineReply(f, "ci-engine-list", reply)
			f.tick()
			f.drain()
			if n := len(engineExecs(f, "ci-engine-remove")); n != 0 {
				t.Fatalf("a refused listing ran the remove program %d time(s)", n)
			}
			engineConcludedAt(t, f, ciCacheTestStart)
			if logs := f.logs.String(); !strings.Contains(logs, tc.wantInLog) {
				t.Errorf("the refused listing's log lacks %q:\n%s", tc.wantInLog, logs)
			}
		})
	}
}

// TestCIEnginePruneFailureRaisesOnce pins gt-3e23rz: a failed engine prune records
// the full interval and raises one attention item, so the next attempt is the
// patrol's normal cadence; a second consecutive failure keeps the one item, and a
// success clears it.
func TestCIEnginePruneFailureRaisesOnce(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
	f.pods = cliReply{stdout: ciCachePodsDindWaitingJSON}
	every, _, _, _, _, _, err := ciEnginePruneSettings(f.d.patrol())
	if err != nil {
		t.Fatalf("reading the engine prune's interval: %v", err)
	}

	f.tick()
	f.drain()
	engineConcludedAt(t, f, ciCacheTestStart)

	// A quarter into the interval is not an attempt: the failure waits its full
	// interval.
	f.at(every / 4)
	f.tick()
	f.drain()
	engineConcludedAt(t, f, ciCacheTestStart)
	if got := len(enginePruneItems(f)); got != 1 {
		t.Errorf("escalations = %d before the full interval, want the one already open", got)
	}

	// A second consecutive failure keeps the one item.
	f.at(every)
	f.tick()
	f.drain()
	engineConcludedAt(t, f, ciCacheTestStart.Add(every))
	if got := len(enginePruneItems(f)); got != 1 {
		t.Errorf("escalations = %d after a second failure, want the one already open", got)
	}

	// A run that reaches a verdict clears the item.
	f.pods = cliReply{stdout: ciCachePodsRunningJSON}
	f.at(2 * every)
	f.tick()
	f.drain()
	if last := f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName); !last.Equal(f.now) {
		t.Errorf("last run = %v, want the successful conclusion %v", last, f.now)
	}
	if open := engineAlerts(f).OpenEscalations(diskMaintFailedKey(ciEnginePruneName)); len(open) != 0 {
		t.Errorf("open items after a success = %+v, want none", open)
	}
}

// TestCIEnginePruneFailureItemCarriesTheReason pins gt-mfc72u: the failure item
// carries what failed, not the fixed sentence that sends the operator to the log.
// A run that fails with an error carries its first line; a run whose removal left
// an object behind carries the sentence naming what was left.
func TestCIEnginePruneFailureItemCarriesTheReason(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		remove engineRemoveAnswers
		list   string // replaces the list program's reply when set
		want   string
	}{
		"the failure's own error": {
			list: "not the list program's JSON\n",
			want: "the engine listing does not decode as the list program's JSON",
		},
		"a failure with no error names what refused": {
			remove: engineRemoveAnswers{short: true},
			want:   "docker left 1 of 1 planned container(s) in the " + ciCacheContainer + " container",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), tc.remove)
			if tc.list != "" {
				replaceEngineReply(f, "ci-engine-list", cliReply{stdout: tc.list})
			}
			f.tick()
			f.drain()

			items := enginePruneItems(f)
			if len(items) != 1 {
				t.Fatalf("the failure raised %d item(s), want one:\n%s", len(items), f.logs.String())
			}
			text := items[0].Escalation.Description
			if !strings.Contains(text, tc.want) {
				t.Errorf("the item does not carry %q: %s", tc.want, text)
			}
			if strings.Contains(text, diskMaintNoReason) {
				t.Errorf("the item carries the fixed sentence, not the failure's reason: %s", text)
			}
		})
	}
}

// TestCIEnginePruneScriptsHoldNoKeepLogic: the two shell programs hold no keep, age
// or repository rule. The keep set is decided in Go; the programs only list the
// engine, or remove the ids and names the planner named, and the build cache
// cutoff arrives as argv data.
func TestCIEnginePruneScriptsHoldNoKeepLogic(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{"list": ciEngineListScript, "in-use": ciEngineInUseImagesScript} {
		for _, rule := range []string{ciEngineBaseRepo, "keep", "24h", "48h", "mtime", "find "} {
			if strings.Contains(script, rule) {
				t.Errorf("the %s program holds %q: keep, age and repository logic is decided in Go", name, rule)
			}
		}
	}
}

// replaceEngineReply answers the calls whose verb contains match with reply, and every
// other call as the fixture does.
func replaceEngineReply(f *ciCacheFixture, match string, reply cliReply) {
	answer := f.cli.answer
	f.cli.answer = func(c cliCall) cliReply {
		if strings.Contains(cacheTrimVerb(c.args), match) {
			return reply
		}
		return answer(c)
	}
}

// engineLogLine returns the first logged line that contains marker, or "".
func engineLogLine(logs, marker string) string {
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

// engineStderrField returns the text a failure line logs after "stderr: ", up to the
// line's last ")", which closes the parenthesis the stderr sits in. It is "" when the
// line logs no stderr.
func engineStderrField(line string) string {
	const open = "stderr: "
	i := strings.Index(line, open)
	j := strings.LastIndex(line, ")")
	if i < 0 || j < i+len(open) {
		return ""
	}
	return line[i+len(open) : j]
}

// engineFailureListing is the listing the failure tests prune: one container, one
// image and one anonymous volume, all old enough to go, so every removal runs.
func engineFailureListing(t *testing.T) []byte {
	t.Helper()
	return engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)},
		[]map[string]any{engImg('e', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('1'), 30*time.Hour)},
	)
}

// TestCIEnginePruneFailureLineCarriesTheFirstStderrLine: a failed step's log line names
// its exit status and the first line of the program's stderr, from every exec that
// logs a failure. The lines after the first are not logged.
func TestCIEnginePruneFailureLineCarriesTheFirstStderrLine(t *testing.T) {
	t.Parallel()
	const first = "Error response from daemon: conflict: unable to delete"
	const later = "a later stderr line"
	stderr := first + "\n" + later + "\n"
	const exited = "exit status 1"
	for name, setup := range map[string]struct {
		match  string
		reply  cliReply
		remove engineRemoveAnswers
		marker string
		status string
	}{
		"list exec":         {match: "ci-engine-list", reply: cliReply{code: 1, stderr: stderr}, marker: "the listing exec", status: exited},
		"build cache prune": {match: "-- docker builder prune", reply: cliReply{code: 1, stderr: stderr}, marker: "the build cache prune", status: exited},
		"size read":         {match: "-- du -sk", reply: cliReply{code: 1, stderr: stderr}, marker: "data root's size after", status: exited},
		"removal":           {remove: engineRemoveAnswers{fail: true, stderr: stderr}, marker: "planned image(s)", status: exited},
		"presence check":    {match: "-- docker image inspect", reply: cliReply{startErr: errors.New("exec stream broke"), stderr: stderr}, remove: engineRemoveAnswers{fail: true}, marker: "presence check could not run", status: "no exit status"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), setup.remove)
			if setup.match != "" {
				replaceEngineReply(f, setup.match, setup.reply)
			}
			f.tick()
			f.drain()
			logs := f.logs.String()
			line := engineLogLine(logs, setup.marker)
			if line == "" {
				t.Fatalf("no failure line for %q in:\n%s", setup.marker, logs)
			}
			if got := engineStderrField(line); got != first {
				t.Errorf("the failure line's stderr = %q, want the first line %q:\n%s", got, first, line)
			}
			if strings.Contains(logs, later) {
				t.Errorf("a stderr line after the first reached the log:\n%s", logs)
			}
			if !strings.Contains(line, setup.status+", stderr: ") {
				t.Errorf("the failure line does not name %q before its stderr:\n%s", setup.status, line)
			}
		})
	}
}

// TestCIEnginePruneFailureLineStderrIsBounded: the stderr a failure line carries is
// at most 200 characters, control characters and newlines are spaces, and a cut never
// splits a character.
func TestCIEnginePruneFailureLineStderrIsBounded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stderr string
		want   string
	}{
		"a long line is cut at 200 characters": {
			stderr: strings.Repeat("x", 300) + "\nnext",
			want:   strings.Repeat("x", 200),
		},
		"control characters and tabs become spaces": {
			stderr: "one\x1b[2J\ttwo\rthree\nnext",
			want:   "one [2J two three",
		},
		"format and bidi characters become spaces": {
			stderr: "a\u202eb\u2066c\u200bd\ufeffe\nnext",
			want:   "a b c d e",
		},
		"blank lines before the first line are skipped": {
			stderr: "\n \nfirst real line\nlater",
			want:   "first real line",
		},
		"a cut counts characters, not bytes": {
			stderr: strings.Repeat("é", 250),
			want:   strings.Repeat("é", 200),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, "-- docker builder prune", cliReply{code: 1, stderr: tc.stderr})
			f.tick()
			f.drain()
			logs := f.logs.String()
			line := engineLogLine(logs, "the build cache prune")
			if line == "" {
				t.Fatalf("no build cache prune failure line in:\n%s", logs)
			}
			if got := engineStderrField(line); got != tc.want {
				t.Errorf("the failure line's stderr = %q (%d characters), want %q (%d)", got, len([]rune(got)), tc.want, len([]rune(tc.want)))
			}
			if strings.ContainsRune(line, '\x1b') || strings.Contains(line, "next") {
				t.Errorf("the failure line holds a control character or a later line:\n%s", line)
			}
		})
	}
}

// TestCIEnginePruneClusterExecErrorsAreNotLoggedAsEngineStderr: kubectl's own errors
// about the pod, the context or the connection, and its report of the remote
// command's status, are not the engine's stderr. The exit report names the status the
// exec ended with, so a line naming another number, or reached with no status, is a
// program's own line. A failed exec whose stderr is only kubectl's is logged with its
// exit status alone, and when kubectl's line comes before the program's, the program's
// line is the one logged.
func TestCIEnginePruneClusterExecErrorsAreNotLoggedAsEngineStderr(t *testing.T) {
	t.Parallel()
	const kubectlNotFound = `Error from server (NotFound): pods "runner-1" not found`
	const kubectlUpgrade = "error: unable to upgrade connection: container not found"
	const kubectlKlog = "E1103 10:00:00.000000    1234 memcache.go:265] couldn't get current server API group list"
	const kubectlKlogWarning = "W1103 10:00:00.000000    1234 warnings.go:70] deprecated API"
	const kubectlWarning = "Warning: deprecated API version"
	const kubectlExitReport = "command terminated with exit code 1"
	for name, tc := range map[string]struct {
		match   string
		reply   cliReply
		marker  string
		kubectl string
		want    string
	}{
		"list exec, kubectl's error only": {
			match: "ci-engine-list", reply: cliReply{code: 1, stderr: kubectlNotFound + "\n"},
			marker: "the listing exec", kubectl: kubectlNotFound, want: "",
		},
		"build cache prune, kubectl's error only": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlUpgrade + "\n"},
			marker: "the build cache prune", kubectl: kubectlUpgrade, want: "",
		},
		"kubectl's line before the program's": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlUpgrade + "\nprogram line\n"},
			marker: "the build cache prune", kubectl: kubectlUpgrade, want: "program line",
		},
		"klog error line before the program's": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlKlog + "\nprogram line\n"},
			marker: "the build cache prune", kubectl: kubectlKlog, want: "program line",
		},
		"klog warning line before the program's": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlKlogWarning + "\nprogram line\n"},
			marker: "the build cache prune", kubectl: kubectlKlogWarning, want: "program line",
		},
		"kubectl warning line before the program's": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlWarning + "\nprogram line\n"},
			marker: "the build cache prune", kubectl: kubectlWarning, want: "program line",
		},
		"the engine's own Error line is kept": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: "Error: No such object: x\n"},
			marker: "the build cache prune", want: "Error: No such object: x",
		},
		"the exit report kubectl adds, before the program's": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlExitReport + "\nprogram line\n"},
			marker: "the build cache prune", kubectl: kubectlExitReport, want: "program line",
		},
		"build cache prune, kubectl's exit report only": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: kubectlExitReport + "\n"},
			marker: "the build cache prune", kubectl: kubectlExitReport, want: "",
		},
		"another program's line in the exit report's shape": {
			match: "-- docker builder prune", reply: cliReply{code: 1, stderr: "command terminated with exit code 2\nprogram line\n"},
			marker: "the build cache prune", want: "command terminated with exit code 2",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, tc.match, tc.reply)
			f.tick()
			f.drain()
			logs := f.logs.String()
			if tc.kubectl != "" && strings.Contains(logs, tc.kubectl) {
				t.Errorf("kubectl's own line reached the log:\n%s", logs)
			}
			line := engineLogLine(logs, tc.marker)
			if line == "" {
				t.Fatalf("no failure line for %q in:\n%s", tc.marker, logs)
			}
			if got := engineStderrField(line); got != tc.want {
				t.Errorf("the failure line's stderr = %q, want %q:\n%s", got, tc.want, line)
			}
			if !strings.Contains(line, "exit status 1") {
				t.Errorf("the failure line does not name the exit status:\n%s", line)
			}
		})
	}
}

// TestCIEnginePrunePrunesAnonymousVolumesNamedWith64HexDigits: an anonymous volume is
// one docker names with 64 hex digits, and there is no companion rule: an unmounted
// one older than the age goes even beside a "-env" volume. A 32-hex name, a named
// volume, a mounted volume and a young one stay.
func TestCIEnginePrunePrunesAnonymousVolumesNamedWith64HexDigits(t *testing.T) {
	t.Parallel()
	const (
		anon    = "cec4c545e1d3f5d23ce7cbecb0e47bb61644a8eab4178730068a4712f4099b81"
		mounted = "e98ecf6d8a8b17d753845a8268105dc3dc7d56a0a6643e10cd2b3198f3a97969"
	)
	listing := engListing(t,
		[]map[string]any{engCtr('1', 'e', "running", 1*time.Hour, mounted)},
		nil,
		[]map[string]any{
			engVol(anon, 30*time.Hour),
			engVol(anon+"-env", 30*time.Hour),
			engVol(anon[:32], 30*time.Hour),
			engVol(mounted, 30*time.Hour),
			engVol("ci-npm", 400*time.Hour),
		},
	)
	plan, err := planCIEnginePrune(engDecode(t, listing), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if len(plan.volumes) != 1 || plan.volumes[0].Name != anon {
		t.Errorf("planned volumes = %+v, want only the unmounted 64-hex volume", plan.volumes)
	}
}

// TestCIEngineRemovalsAreOneDockerCommandPerKind: the remove step is docker commands
// over argv ids, one per kind the plan names, with no shell, loop, counter or
// conditional anywhere between the plan and docker; a kind with no ids is not sent.
func TestCIEngineRemovalsAreOneDockerCommandPerKind(t *testing.T) {
	t.Parallel()
	plan := ciEnginePlan{
		containers: []ciEngineContainer{{ID: engHex64('1')}, {ID: engHex64('2')}},
		images:     []ciEngineImage{{ID: engImageID('a')}},
	}
	got := ciEngineRemovals(plan)
	want := []ciEngineRemoval{
		{kind: "container", argv: []string{"docker", "rm", engHex64('1'), engHex64('2')}, ids: []string{engHex64('1'), engHex64('2')}},
		{kind: "image", argv: []string{"docker", "rmi", "-f", engImageID('a')}, ids: []string{engImageID('a')}},
	}
	if len(got) != len(want) {
		t.Fatalf("removals = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].kind != want[i].kind || !slices.Equal(got[i].argv, want[i].argv) || !slices.Equal(got[i].ids, want[i].ids) {
			t.Errorf("removal %d = %+v, want %+v", i, got[i], want[i])
		}
		for _, a := range got[i].argv {
			if strings.ContainsAny(a, "|&;$`<>()\\\"' ") {
				t.Errorf("removal %d argv word %q would mean something to a shell", i, a)
			}
		}
	}
	if len(ciEngineRemovals(ciEnginePlan{})) != 0 {
		t.Errorf("an empty plan still has removals")
	}
}

// TestCIEngineBuildCachePruneArgvUsesADuration: docker's until filter takes a duration,
// so the build cache prune spells its unused age as one: 6h for the default age,
// never a timestamp.
func TestCIEngineBuildCachePruneArgvUsesADuration(t *testing.T) {
	t.Parallel()
	for age, want := range map[time.Duration]string{
		6 * time.Hour:    "6h",
		24 * time.Hour:   "24h",
		48 * time.Hour:   "48h",
		90 * time.Minute: "90m",
	} {
		got := ciEngineBuildCachePruneArgv(age, 10<<30)
		if wantArgv := []string{"docker", "builder", "prune", "-af", "--filter", "until=" + want, ciEngineKeepStorageFlag, "10240MB"}; !slices.Equal(got, wantArgv) {
			t.Errorf("build cache prune argv for %v = %q, want %q", age, got, wantArgv)
		}
	}
}

// TestCIEngineBuildCachePruneKeepsStorage: the build cache prune keeps at most the
// configured size: its argv holds the age filter, then the keep flag the engine's
// gt-85weve record names (--reserved-space), then the size; a keep setting the
// patrol cannot read prunes nothing. The size spelling is pinned for the default
// 10GB, which is not a whole MiB, so it goes through the byte branch rather than
// being rounded up to a megabyte count docker would read as MiB.
func TestCIEngineBuildCachePruneKeepsStorage(t *testing.T) {
	t.Parallel()
	t.Run("argv holds the keep flag and size after the age filter", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			keepBytes int64
			wantSize  string
		}{
			{
				name:      "whole megabytes spell in MB",
				keepBytes: 10 << 30,
				wantSize:  "10240MB",
			},
			{
				name:      "3 GiB is a whole number of MiB",
				keepBytes: 3 << 30,
				wantSize:  "3072MB",
			},
			{
				name:      "the default 10GB is not a whole MiB and spells in bytes",
				keepBytes: 10000000000,
				wantSize:  "10000000000B",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := ciEngineBuildCachePruneArgv(6*time.Hour, tc.keepBytes)
				want := []string{"docker", "builder", "prune", "-af", "--filter", "until=6h", "--reserved-space", tc.wantSize}
				if !slices.Equal(got, want) {
					t.Fatalf("build cache prune argv = %q, want %q", got, want)
				}
			})
		}
	})
	t.Run("a refused keep setting prunes nothing", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
		f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineCacheKeepBytes = "lots"
		f.tick()
		f.drain()

		for _, c := range f.execs() {
			if verb := cacheTrimVerb(c.args); strings.Contains(verb, "ci-engine-list") || strings.Contains(verb, "-- docker") {
				t.Errorf("a refused keep setting ran the engine command %q", verb)
			}
		}
		if !strings.Contains(f.logs.String(), "ci_engine_cache_keep_bytes") {
			t.Errorf("the refusal does not name ci_engine_cache_keep_bytes:\n%s", f.logs.String())
		}
	})
}

// TestCIEngineBuildCacheCapArgv: the cap prune bounds the build cache by its used
// space: its argv carries no until filter and no reserved-space floor, only the
// max-used-space flag and the size spelled as ciEngineKeepStorageSize spells it.
func TestCIEngineBuildCacheCapArgv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		keepBytes int64
		want      []string
	}{
		{
			name:      "whole megabytes spell in MB",
			keepBytes: 10240 * 1024 * 1024,
			want:      []string{"docker", "builder", "prune", "-af", "--max-used-space", "10240MB"},
		},
		{
			name:      "a size that is not whole megabytes spells in bytes",
			keepBytes: 1<<20 + 1,
			want:      []string{"docker", "builder", "prune", "-af", "--max-used-space", "1048577B"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ciEngineBuildCacheCapArgv(tc.keepBytes)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("build cache cap argv = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCIEngineCacheOverKeep: the build cache is over the keep size by the reclaimable
// bytes the age prune left behind, never below zero; an unread or negative figure is
// not usable.
func TestCIEngineCacheOverKeep(t *testing.T) {
	t.Parallel()
	const gb = int64(1) << 30
	for _, tc := range []struct {
		name             string
		reclaimable      int64
		reclaimableKnown bool
		reclaimed        int64
		reclaimedKnown   bool
		keepBytes        int64
		wantOver         int64
		wantUsable       bool
	}{
		{
			name:             "nothing reclaimed leaves the whole excess over the keep size",
			reclaimable:      12 * gb,
			reclaimableKnown: true,
			reclaimed:        0,
			reclaimedKnown:   true,
			keepBytes:        10 * gb,
			wantOver:         2 * gb,
			wantUsable:       true,
		},
		{
			name:             "a reclaim that covers the excess leaves nothing over",
			reclaimable:      12 * gb,
			reclaimableKnown: true,
			reclaimed:        3 * gb,
			reclaimedKnown:   true,
			keepBytes:        10 * gb,
			wantOver:         0,
			wantUsable:       true,
		},
		{
			name:             "an unread reclaimable figure is not usable",
			reclaimable:      12 * gb,
			reclaimableKnown: false,
			reclaimed:        0,
			reclaimedKnown:   true,
			keepBytes:        10 * gb,
			wantOver:         0,
			wantUsable:       false,
		},
		{
			name:             "an unread reclaimed figure is not usable",
			reclaimable:      12 * gb,
			reclaimableKnown: true,
			reclaimed:        0,
			reclaimedKnown:   false,
			keepBytes:        10 * gb,
			wantOver:         0,
			wantUsable:       false,
		},
		{
			name:             "a negative reclaimable figure is not usable",
			reclaimable:      -1,
			reclaimableKnown: true,
			reclaimed:        0,
			reclaimedKnown:   true,
			keepBytes:        10 * gb,
			wantOver:         0,
			wantUsable:       false,
		},
		{
			name:             "a negative reclaimed figure is not usable",
			reclaimable:      12 * gb,
			reclaimableKnown: true,
			reclaimed:        -1,
			reclaimedKnown:   true,
			keepBytes:        10 * gb,
			wantOver:         0,
			wantUsable:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			over, usable := ciEngineCacheOverKeep(tc.reclaimable, tc.reclaimableKnown, tc.reclaimed, tc.reclaimedKnown, tc.keepBytes)
			if over != tc.wantOver || usable != tc.wantUsable {
				t.Fatalf("cache over keep = (%d, %t), want (%d, %t)", over, usable, tc.wantOver, tc.wantUsable)
			}
		})
	}
}

// TestCIEngineBuildCacheZeroReclaimWarn: a build cache prune that reclaims nothing
// while docker reported reclaimable cache logs one WARN naming the keep size as well
// as the age filter.
func TestCIEngineBuildCacheZeroReclaimWarn(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
	f.tick()
	f.drain()

	line := engineLogLine(f.logs.String(), "WARN: the build cache prune reclaimed")
	if line == "" {
		t.Fatalf("a zero reclaim logged no WARN:\n%s", f.logs.String())
	}
	for _, want := range []string{"until=6h", "10240MB"} {
		if !strings.Contains(line, want) {
			t.Errorf("the zero-reclaim WARN lacks %q:\n%s", want, line)
		}
	}
}

// TestCIEnginePrunePlansByTheUnusedAgeItIsGiven: a stopped container and an unused
// anonymous volume past the unused age are planned, and both below it are kept; the
// image age does not decide either.
func TestCIEnginePrunePlansByTheUnusedAgeItIsGiven(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 7*time.Hour)},
		[]map[string]any{engImg('e', 7*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('1'), 7*time.Hour)},
	))
	for unusedAge, want := range map[time.Duration]bool{
		6 * time.Hour: true,
		8 * time.Hour: false,
	} {
		plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, unusedAge, []string{"ci-base"})
		if err != nil {
			t.Fatalf("planning at %v: %v", unusedAge, err)
		}
		if got := len(plan.containers) == 1; got != want {
			t.Errorf("stopped container 7h old at unused age %v: planned = %v, want %v", unusedAge, got, want)
		}
		if got := len(plan.volumes) == 1; got != want {
			t.Errorf("anonymous volume 7h old at unused age %v: planned = %v, want %v", unusedAge, got, want)
		}
	}
}

// TestCIEnginePlanKeepsTheNewestBuiltPerRepository: an unused gastown-* image past the
// newest five of its repository goes at any age; these eight are all younger than 48h.
func TestCIEnginePlanKeepsTheNewestBuiltPerRepository(t *testing.T) {
	t.Parallel()
	var images []map[string]any
	for i := range 8 {
		images = append(images, engImg(byte('1'+i), time.Duration(8-i)*5*time.Minute,
			[]string{"sha256:layer-" + string(rune('a'+i))}, "gastown-polecat:ci-"+string(rune('a'+i))))
	}
	plan, err := planCIEnginePrune(engDecode(t, engListing(t, nil, images, nil)), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	gotImages := map[string]bool{}
	for _, img := range plan.images {
		gotImages[img.ID] = true
	}
	if want := []string{engImageID('1'), engImageID('2'), engImageID('3')}; len(gotImages) != 3 || !gotImages[want[0]] || !gotImages[want[1]] || !gotImages[want[2]] {
		t.Errorf("planned images = %v, want exactly the three oldest %v", gotImages, want)
	}
}

// TestCIEnginePlanKeepsTheNewestBuiltCIBaseRules: a ci-base image past the cut stays with the ci-base rule.
func TestCIEnginePlanKeepsTheNewestBuiltCIBaseRules(t *testing.T) {
	t.Parallel()
	images := []map[string]any{
		engImg('f', time.Hour, []string{"sha256:layer-f"}, "gastown-polecat:ci-f", "ci-base:wip"),
		engImg('9', 100*time.Hour, []string{"sha256:layer-9"}, "gastown-polecat:ci-9", "ci-base:latest"),
	}
	for i, id := range []byte("abcde") {
		images = append(images, engImg(id, time.Duration(i+1)*10*time.Minute, []string{"sha256:layer-" + string(id)}, "gastown-polecat:ci-"+string(id)))
	}
	plan, err := planCIEnginePrune(engDecode(t, engListing(t, nil, images, nil)), ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	for _, img := range plan.images {
		t.Errorf("image %s (%v) is planned for removal, want none", img.ID, img.RepoTags)
	}
}

// TestCIEnginePlanKeepsTheNewestBuiltExceptions: the newest-five cut of each
// gastown-* repository spares what the keep rule protects: an image a running
// container uses, even when it is the oldest of its repository; an image of a
// repository without the gastown- prefix under the age limit; and an image tagged in
// a kept repository other than ci-base.
func TestCIEnginePlanKeepsTheNewestBuiltExceptions(t *testing.T) {
	t.Parallel()
	// builtNewest is five unused gastown-daemon images from id first, each newer than
	// the image age, so only the newest-five cut can name them.
	builtNewest := func(first byte) []map[string]any {
		var images []map[string]any
		for i := range 5 {
			images = append(images, engImg(first+byte(i), time.Duration(i+2)*time.Hour,
				[]string{"sha256:layer-" + string(rune('a'+i))}, "gastown-daemon:ci-"+string(rune('a'+i))))
		}
		return images
	}
	t.Run("used", func(t *testing.T) {
		t.Parallel()
		// The running container's image is the oldest of its repository, past the five
		// the cut keeps and older than the image age: only the used rule spares it.
		images := append([]map[string]any{
			engImg('1', 100*time.Hour, []string{"sha256:layer-used"}, "gastown-daemon:ci-used"),
		}, builtNewest('2')...)
		plan, err := planCIEnginePrune(engDecode(t, engListing(t,
			[]map[string]any{engCtr('1', '1', "running", 30*time.Hour)}, images, nil)),
			ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"})
		if err != nil {
			t.Fatalf("planning: %v", err)
		}
		if len(plan.images) != 0 {
			t.Errorf("planned images = %v, want none: a running container's image is kept", plan.images)
		}
	})
	t.Run("foreign", func(t *testing.T) {
		t.Parallel()
		// The oldest of gastown-daemon, past the cut, carries a kept tag other than ci-base.
		images := append([]map[string]any{
			engImg('7', 100*time.Hour, []string{"sha256:layer-shared"}, "gastown-daemon:ci-shared", "org/tools:1"),
		}, builtNewest('a')...)
		// Six images of a repository CI does not build, all under the age limit.
		for i := range 6 {
			images = append(images, engImg(byte('1'+i), time.Duration(i+1)*time.Hour,
				[]string{"sha256:layer-f" + string(rune('a'+i))}, "pgvector/pgvector:pg"+string(rune('a'+i))))
		}
		plan, err := planCIEnginePrune(engDecode(t, engListing(t, nil, images, nil)),
			ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base", "org/tools"})
		if err != nil {
			t.Fatalf("planning: %v", err)
		}
		if len(plan.images) != 0 {
			t.Errorf("planned images = %v, want none: neither a foreign repository's young image nor a kept-tag image may be cut", plan.images)
		}
	})
}

// TestCIEnginePruneMeasuresAStoppedContainersAgeFromItsStop: a stopped container's
// unused age runs from when it stopped, not from when it was created, so a job that
// ran longer than the age and stopped a moment ago stays. A container in "created"
// state never ran, so its creation is the instant it became idle.
func TestCIEnginePruneMeasuresAStoppedContainersAgeFromItsStop(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status  string
		created time.Duration
		stopped time.Duration
		want    bool
	}{
		"a long job that just stopped stays":          {status: "exited", created: 10 * time.Hour, stopped: time.Minute, want: false},
		"a long job stopped past the age goes":        {status: "exited", created: 10 * time.Hour, stopped: 7 * time.Hour, want: true},
		"a created container past the age goes":       {status: "created", created: 7 * time.Hour, want: true},
		"a created container inside the age stays":    {status: "created", created: 5 * time.Hour, want: false},
		"a dead container long stopped past goes":     {status: "dead", created: 30 * time.Hour, stopped: 9 * time.Hour, want: true},
		"an ancient container stopped just now stays": {status: "exited", created: 200 * time.Hour, stopped: 2 * time.Minute, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listing := engDecode(t, engListing(t,
				[]map[string]any{engCtrStopped('4', 'e', tc.status, tc.created, tc.stopped)},
				[]map[string]any{engImg('e', 2*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
				nil,
			))
			plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
			if err != nil {
				t.Fatalf("planning: %v", err)
			}
			if got := len(plan.containers) == 1; got != tc.want {
				t.Errorf("stopped container %s created %v ago and stopped %v ago is planned = %v, want %v",
					tc.status, tc.created, tc.stopped, got, tc.want)
			}
		})
	}
}

// engineBuildCacheListing is one stopped container, its image and an anonymous volume,
// each old enough to go: a run that removes one of each, so its verdict line and its
// build cache line are both there to read.
func engineBuildCacheListing(t *testing.T) []byte {
	t.Helper()
	return engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)},
		[]map[string]any{engImg('e', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('1'), 30*time.Hour)},
	)
}

// TestCIEnginePruneBuildCacheTotalReadsDockersTotalLine: the reclaimed figure is the
// size on the Total line docker builder prune prints, in either builder's wording;
// output that names no size on a Total line is refused.
func TestCIEnginePruneBuildCacheTotalReadsDockersTotalLine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		out     string
		want    int64
		refused bool
	}{
		"buildx total":        {out: "Deleted build cache objects:\nabc\n\nTotal:\t68.8GB\n", want: 68_800_000_000},
		"classic total":       {out: "Deleted build cache objects:\nabc\nTotal reclaimed space: 1.2GB\n", want: 1_200_000_000},
		"nothing reclaimed":   {out: "Total:\t0B\n", want: 0},
		"no total line":       {out: "Deleted build cache objects:\nabc\n", refused: true},
		"total with no size":  {out: "Total:\tlots\n", refused: true},
		"total with no colon": {out: "Total 5GB\n", refused: true},
		"empty output":        {out: "", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := ciEngineBuildCacheTotal([]byte(tc.out))
			if tc.refused {
				if err == nil {
					t.Fatalf("the total of %q = %d, want a refusal", tc.out, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("the total of %q: %v", tc.out, err)
			}
			if got != tc.want {
				t.Errorf("the total of %q = %d, want %d", tc.out, got, tc.want)
			}
		})
	}
}

// TestCIEnginePruneBuildCacheLogsReclaimedBytes: the verdict line names the bytes the
// build cache prune reclaimed, read from the Total line docker printed.
func TestCIEnginePruneBuildCacheLogsReclaimedBytes(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Deleted build cache objects:\nabc\nTotal:\t2GB\n"})
	f.tick()
	f.drain()

	line := engineLogLine(f.logs.String(), "removed 1 containers, 1 images, 1 volumes")
	if want := "; build cache reclaimed " + polecatimage.Human(2_000_000_000); !strings.Contains(line, want) {
		t.Errorf("the verdict line does not name the reclaimed build cache %q:\n%s", want, f.logs.String())
	}
}

// TestCIEnginePruneBuildCacheWarnsWhenNothingIsReclaimed: a build cache prune that
// reclaims 0 bytes logs one WARN naming the reclaimable figure docker reported before
// the prune, the filter, and that cache younger than the filter is not removed, when
// that figure is above zero. Every other reading of the two logs no WARN, and the run
// still reaches its verdict.
func TestCIEnginePruneBuildCacheWarnsWhenNothingIsReclaimed(t *testing.T) {
	t.Parallel()
	const reclaimable = 68_800_000_000
	for name, tc := range map[string]struct {
		df, prune cliReply
		warn      bool
	}{
		"none of the reclaimable cache is reclaimed": {
			df: cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"}, prune: cliReply{stdout: "Total:\t0B\n"}, warn: true,
		},
		"nothing was reclaimable before the prune": {
			df: cliReply{stdout: "Build Cache 0B 0B (0%)\n"}, prune: cliReply{stdout: "Total:\t0B\n"},
		},
		"the prune reclaims some of the reclaimable cache": {
			df: cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"}, prune: cliReply{stdout: "Total:\t1GB\n"},
		},
		"the size report names no build cache": {
			df: cliReply{stdout: "Images 3 1GB 0B\n"}, prune: cliReply{stdout: "Total:\t0B\n"},
		},
		"the Build Cache line names no reclaimable size": {
			df: cliReply{stdout: "Build Cache 88GB\n"}, prune: cliReply{stdout: "Total:\t0B\n"},
		},
		"the size read before the prune failed": {
			df: cliReply{code: 1, stderr: "Cannot connect to the Docker daemon"}, prune: cliReply{stdout: "Total:\t0B\n"},
		},
		"the prune's total is unreadable": {
			df: cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"}, prune: cliReply{stdout: "Total: lots\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, "-- docker system df", tc.df)
			replaceEngineReply(f, "-- docker builder prune", tc.prune)
			f.tick()
			f.drain()

			logs := f.logs.String()
			var warns []string
			for _, line := range strings.Split(logs, "\n") {
				if strings.Contains(line, "WARN") {
					warns = append(warns, line)
				}
			}
			if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
				t.Errorf("the run did not reach its verdict:\n%s", logs)
			}
			if !tc.warn {
				if len(warns) != 0 {
					t.Errorf("a run that is not a zero reclaim logged a WARN:\n%s", logs)
				}
				return
			}
			if len(warns) != 1 {
				t.Fatalf("logged %d WARN line(s), want one:\n%s", len(warns), logs)
			}
			for _, want := range []string{polecatimage.Human(reclaimable), "reclaimed " + polecatimage.Human(0), "--filter until=6h", ciEngineMaxUsedSpaceFlag + " 10240MB", "so the cache stayed over the keep size"} {
				if !strings.Contains(warns[0], want) {
					t.Errorf("the WARN line lacks %q:\n%s", want, warns[0])
				}
			}
		})
	}
}

// TestCIEnginePruneCapPassWarnOnlyWhenTheCapPassReclaimsNothing: the zero-reclaim WARN
// is raised only when the age prune and the cap prune both reclaimed 0 bytes, the cap
// prune ran over the keep size, and both totals were read. The WARN names the age
// filter and the cap flag. Any reclaim, an unread total, or a cache under the keep size
// logs no WARN.
func TestCIEnginePruneCapPassWarnOnlyWhenTheCapPassReclaimsNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		df, age, cap cliReply
		warn         bool
	}{
		"the cap prune reclaims nothing over the keep size": {
			df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, age: cliReply{stdout: "Total:\t0B\n"}, cap: cliReply{stdout: "Total:\t0B\n"}, warn: true,
		},
		"the cap prune reclaims some": {
			df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, age: cliReply{stdout: "Total:\t0B\n"}, cap: cliReply{stdout: "Total:\t1GB\n"},
		},
		"the age prune reclaims some and the cap prune nothing": {
			df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, age: cliReply{stdout: "Total:\t1GB\n"}, cap: cliReply{stdout: "Total:\t0B\n"},
		},
		"the cap prune's total is unreadable": {
			df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, age: cliReply{stdout: "Total:\t0B\n"}, cap: cliReply{stdout: "Total: lots\n"},
		},
		"the cache is under the keep size so no cap prune runs": {
			df: cliReply{stdout: "Build Cache 8GB 8GB (100%)\n"}, age: cliReply{stdout: "Total:\t0B\n"}, cap: cliReply{stdout: "Total:\t0B\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, "-- docker system df", tc.df)
			replaceEngineReply(f, "-- docker builder prune", tc.age)
			replaceEngineReply(f, ciEngineMaxUsedSpaceFlag, tc.cap)
			f.tick()
			f.drain()

			logs := f.logs.String()
			if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
				t.Errorf("the run did not reach its verdict:\n%s", logs)
			}
			line := engineLogLine(logs, "WARN: the build cache prune reclaimed")
			if !tc.warn {
				if line != "" {
					t.Errorf("a WARN was raised though the cap prune did not reclaim nothing over the keep size:\n%s", line)
				}
				return
			}
			if line == "" {
				t.Fatalf("the cap prune reclaimed nothing over the keep size and no WARN was logged:\n%s", logs)
			}
			for _, want := range []string{"--filter until=6h", ciEngineMaxUsedSpaceFlag + " 10240MB", "the cap prune reclaimed " + polecatimage.Human(0)} {
				if !strings.Contains(line, want) {
					t.Errorf("the zero-reclaim WARN lacks %q:\n%s", want, line)
				}
			}
		})
	}
}

// engineArgvEndsWith reports whether the exec's argv ends with the docker argv want.
func engineArgvEndsWith(args, want []string) bool {
	return len(args) >= len(want) && slices.Equal(args[len(args)-len(want):], want)
}

// TestCIEnginePruneCapPassRunsWhenOverTheKeepSize: the age prune reclaims nothing from
// a build cache docker reports as 12GB reclaimable, and the keep size is 10GB, so the
// cache is 2GB over. The run sends the cap prune after the age prune, through the same
// exec, with the cap argv.
func TestCIEnginePruneCapPassRunsWhenOverTheKeepSize(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
	f.tick()
	f.drain()

	prunes := engineDockerExecs(f, "builder prune")
	if len(prunes) != 2 {
		t.Fatalf("the build cache prunes ran %d time(s), want the age prune then the cap prune", len(prunes))
	}
	if want := []string{"docker", "builder", "prune", "-af", "--max-used-space", "10240MB"}; !engineArgvEndsWith(prunes[1].args, want) {
		t.Errorf("the second build cache prune argv does not end with the cap argv %q: %q", want, prunes[1].args)
	}
	if want := []string{"docker", "builder", "prune", "-af", "--filter", "until=6h", "--reserved-space", "10240MB"}; !engineArgvEndsWith(prunes[0].args, want) {
		t.Errorf("the first build cache prune is not the age prune %q: %q", want, prunes[0].args)
	}
}

// TestCIEnginePruneCapPassSkippedWhenNotOver: a cap prune is sent only when the build
// cache is over the keep size after the age prune. A cache at or under it, a size
// read that failed, and a dry run send no cap prune.
func TestCIEnginePruneCapPassSkippedWhenNotOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode       string
		df, prune  cliReply
		wantPrunes int
	}{
		"the age prune leaves the cache at the keep size": {
			mode: agentconfig.DiskMaintenanceModeApply, df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, prune: cliReply{stdout: "Total:\t2GB\n"}, wantPrunes: 1,
		},
		"the cache is under the keep size": {
			mode: agentconfig.DiskMaintenanceModeApply, df: cliReply{stdout: "Build Cache 8GB 8GB (100%)\n"}, prune: cliReply{stdout: "Total:\t0B\n"}, wantPrunes: 1,
		},
		"the size before the prune is unreadable": {
			mode: agentconfig.DiskMaintenanceModeApply, df: cliReply{code: 1, stderr: "Cannot connect to the Docker daemon"}, prune: cliReply{stdout: "Total:\t0B\n"}, wantPrunes: 1,
		},
		"a dry run sends no prune at all": {
			mode: agentconfig.DiskMaintenanceModeDryRun, df: cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"}, prune: cliReply{stdout: "Total:\t0B\n"}, wantPrunes: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, tc.mode, engineBuildCacheListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, "-- docker system df", tc.df)
			replaceEngineReply(f, "-- docker builder prune", tc.prune)
			f.tick()
			f.drain()

			if n := len(engineDockerExecs(f, "builder prune")); n != tc.wantPrunes {
				t.Errorf("the build cache prunes ran %d time(s), want %d:\n%s", n, tc.wantPrunes, f.logs.String())
			}
			for _, c := range engineDockerExecs(f, "builder prune") {
				if slices.Contains(c.args, "--max-used-space") {
					t.Errorf("a cap prune was sent though the cache is not over the keep size: %q", c.args)
				}
			}
		})
	}
}

// TestCIEnginePruneCapPassFailureFailsTheRun: a cap prune that exits non-zero is a
// failed run, not a verdict that reads as clean. The failure is logged once with the
// cap pass named, and the run raises its failure item.
func TestCIEnginePruneCapPassFailureFailsTheRun(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
	replaceEngineReply(f, "--max-used-space", cliReply{code: 1, stderr: "unknown flag: --max-used-space"})
	f.tick()
	f.drain()

	engineConcludedAt(t, f, ciCacheTestStart)
	if line := engineLogLine(f.logs.String(), "the cap prune in the"); !strings.Contains(line, "exit status 1") {
		t.Errorf("no line names the failed cap prune and its exit status:\n%s", f.logs.String())
	}
}

// TestCIEnginePruneCapPassFailureReasonIsCarried: the failed cap prune's reason, the
// container, the exit status and docker's first stderr line, is the item's text, so
// the operator reads what failed from the attention item and not only from the log.
func TestCIEnginePruneCapPassFailureReasonIsCarried(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
	replaceEngineReply(f, "--max-used-space", cliReply{code: 1, stderr: "unknown flag: --max-used-space"})
	f.tick()
	f.drain()

	items := enginePruneItems(f)
	if len(items) != 1 {
		t.Fatalf("the run raised %d CI engine prune item(s), want the one a failed run raises:\n%s", len(items), f.logs.String())
	}
	want := "the cap prune in the " + ciCacheContainer + " container failed (exit status 1, stderr: unknown flag: --max-used-space)"
	if !strings.Contains(items[0].Escalation.Description, want) {
		t.Errorf("the item does not carry the cap prune's reason %q:\n%s", want, items[0].Escalation.Description)
	}
}

// TestCIEnginePruneCapPassFailureUnreadSizeSkipsWithoutFailing: a build cache size that
// cannot be read before the age prune skips the cap prune and the zero-reclaim check,
// and the run still reaches a verdict that raises no failure item.
func TestCIEnginePruneCapPassFailureUnreadSizeSkipsWithoutFailing(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{code: 1, stderr: "Cannot connect to the Docker daemon"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t2GB\n"})
	f.tick()
	f.drain()

	if n := len(engineDockerExecs(f, "builder prune")); n != 1 {
		t.Errorf("the build cache prunes ran %d time(s), want the age prune alone:\n%s", n, f.logs.String())
	}
	if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
		t.Errorf("the run did not reach its verdict:\n%s", f.logs.String())
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("an unread size raised a failure item, want none: %+v", items)
	}
}

// TestCIEnginePruneVerdictNamesBothFigures: when the cap prune runs, the verdict line
// names the age prune's reclaimed figure and the cap prune's, and the ledger's build
// cache bytes are their sum. It also records the data root's size before and after and
// each pass's reclaimed bytes under the four size keys, with the figures the line
// names. When the cap prune does not run, the line ends at the age prune's figure
// alone.
func TestCIEnginePruneVerdictNamesBothFigures(t *testing.T) {
	t.Parallel()
	t.Run("the cap prune runs", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
		replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"})
		replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t1GB\n"})
		replaceEngineReply(f, "--max-used-space", cliReply{stdout: "Total:\t3GB\n"})
		f.tick()
		f.drain()

		line := engineLogLine(f.logs.String(), "removed 1 containers, 1 images, 1 volumes")
		want := "; build cache reclaimed " + polecatimage.Human(1_000_000_000) + ", cap prune reclaimed " + polecatimage.Human(3_000_000_000)
		if !strings.HasSuffix(line, want) {
			t.Errorf("the verdict line does not end with %q:\n%s", want, f.logs.String())
		}
		ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
		if err != nil {
			t.Fatalf("opening the job ledger: %v", err)
		}
		runs, err := ledger.Tail(ciEnginePruneName, 10)
		if err != nil || len(runs) != 1 {
			t.Fatalf("the job ledger holds %d run(s) (%v), want one", len(runs), err)
		}
		if got := runs[0].Stats["build_cache_bytes"]; got != 4_000_000_000 {
			t.Errorf("recorded build_cache_bytes = %d, want the age prune's and the cap prune's sum 4000000000", got)
		}
		for key, want := range map[string]int64{
			"data_root_bytes_before": int64(40) << 30,
			"data_root_bytes_after":  int64(10) << 30,
			"cache_reclaimed_bytes":  1_000_000_000,
			"cap_reclaimed_bytes":    3_000_000_000,
		} {
			if human := polecatimage.Human(want); !strings.Contains(line, human) {
				t.Errorf("the verdict line does not name %s, the figure %s records:\n%s", human, key, line)
			}
			if got, ok := runs[0].Stats[key]; !ok || got != want {
				t.Errorf("recorded %s = %d (present %t), want %d", key, got, ok, want)
			}
		}
	})
	t.Run("the cap prune's total is unreadable", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
		replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 12GB 12GB (100%)\n"})
		replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t1GB\n"})
		replaceEngineReply(f, "--max-used-space", cliReply{stdout: "Deleted build cache objects:\nabc\n"})
		f.tick()
		f.drain()

		line := engineLogLine(f.logs.String(), "removed 1 containers, 1 images, 1 volumes")
		want := `; build cache reclaimed ` + polecatimage.Human(1_000_000_000) + `, cap prune reclaimed unknown (docker's last line was "abc")`
		if !strings.HasSuffix(line, want) {
			t.Errorf("the verdict line does not end with %q:\n%s", want, f.logs.String())
		}
		ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
		if err != nil {
			t.Fatalf("opening the job ledger: %v", err)
		}
		runs, err := ledger.Tail(ciEnginePruneName, 10)
		if err != nil || len(runs) != 1 {
			t.Fatalf("the job ledger holds %d run(s) (%v), want one", len(runs), err)
		}
		if got := runs[0].Stats["build_cache_bytes"]; got != 1_000_000_000 {
			t.Errorf("recorded build_cache_bytes = %d, want the age prune's figure alone 1000000000", got)
		}
		if got, ok := runs[0].Stats["cap_reclaimed_bytes"]; ok {
			t.Errorf("recorded cap_reclaimed_bytes = %d for a total it could not read, want no key", got)
		}
	})
	t.Run("the cap prune does not run", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
		replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 8GB 8GB (100%)\n"})
		replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t2GB\n"})
		f.tick()
		f.drain()

		line := engineLogLine(f.logs.String(), "removed 1 containers, 1 images, 1 volumes")
		if want := "; build cache reclaimed " + polecatimage.Human(2_000_000_000); !strings.HasSuffix(line, want) {
			t.Errorf("the verdict line does not end with %q:\n%s", want, f.logs.String())
		}
		if strings.Contains(line, "cap prune") {
			t.Errorf("the verdict line names a cap prune that did not run:\n%s", line)
		}
	})
}

// TestCIEnginePruneBuildCacheSizeReadFailureSkipsOnlyTheWarn: a size read before the
// prune that fails is logged once and skips only the zero-reclaim check. The build
// cache prune, the removals and the verdict all still run.
func TestCIEnginePruneBuildCacheSizeReadFailureSkipsOnlyTheWarn(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker system df", cliReply{code: 1, stderr: "Cannot connect to the Docker daemon"})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
	f.tick()
	f.drain()

	logs := f.logs.String()
	if n := len(engineDockerExecs(f, "builder prune")); n != 1 {
		t.Errorf("the build cache prune ran %d time(s), want once", n)
	}
	if n := len(engineDockerExecs(f, "rm")); n != 1 {
		t.Errorf("the container removal ran %d time(s), want once", n)
	}
	if line := engineLogLine(logs, "removed 1 containers, 1 images, 1 volumes"); !strings.HasSuffix(line, "; build cache reclaimed 0.0B") {
		t.Errorf("the verdict line does not name the build cache reclaimed:\n%s", logs)
	}
	if line := engineLogLine(logs, "zero-reclaim check is skipped"); !strings.Contains(line, "exit status 1") {
		t.Errorf("no line names the failed size read and the skipped check:\n%s", logs)
	}
	if strings.Contains(logs, "WARN") {
		t.Errorf("a failed size read logged a WARN:\n%s", logs)
	}
	if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
		t.Errorf("a failed size read left the engine prune without a verdict")
	}
}

// TestCIEnginePruneBuildCacheUnparseableTotalDoesNotFailTheRun: a Total line that does
// not read as a size is logged as docker's last line, and the run still reaches its
// verdict with every removal done and no failure line.
func TestCIEnginePruneBuildCacheUnparseableTotalDoesNotFailTheRun(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total: lots\n"})
	f.tick()
	f.drain()

	logs := f.logs.String()
	if want := `build cache reclaimed unknown (docker's last line was "Total: lots")`; !strings.Contains(logs, want) {
		t.Errorf("the verdict line does not log docker's last line %q:\n%s", want, logs)
	}
	if !strings.Contains(logs, "removed 1 containers, 1 images, 1 volumes") {
		t.Errorf("the verdict line is missing:\n%s", logs)
	}
	if strings.Contains(logs, "failed") || strings.Contains(logs, "retried") {
		t.Errorf("an unreadable total failed the run:\n%s", logs)
	}
	if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
		t.Errorf("an unreadable total left the engine prune without a verdict")
	}
}

// TestCIEnginePrunePodLookupFailureLogsNoStderr: a pod lookup that fails, whether
// kubectl exits non-zero or its reply does not decode, is logged with a fixed reason
// and nothing of its output, and nothing is pruned.
func TestCIEnginePrunePodLookupFailureLogsNoStderr(t *testing.T) {
	t.Parallel()
	const podOutput = "secret-engine-detail-7f3a"
	for name, reply := range map[string]cliReply{
		"pod lookup exec fails":     {code: 1, stderr: podOutput},
		"pod reply does not decode": {stdout: podOutput + " not json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			answer := f.cli.answer
			f.cli.answer = func(c cliCall) cliReply {
				if strings.HasPrefix(cacheTrimVerb(c.args), "get pods ") {
					return reply
				}
				return answer(c)
			}
			f.tick()
			f.drain()
			// The cache trim shares this lookup and logs its own line from it, so only
			// the engine prune's lines are read here.
			var logs []string
			for _, line := range strings.Split(f.logs.String(), "\n") {
				if strings.Contains(line, "ci engine prune") {
					logs = append(logs, line)
				}
			}
			engineLogs := strings.Join(logs, "\n")
			if strings.Contains(engineLogs, "secret-engine-detail") {
				t.Errorf("the pod lookup's output reached the engine prune's log:\n%s", engineLogs)
			}
			if !strings.Contains(engineLogs, "pod lookup failed") {
				t.Errorf("the failed pod lookup is not logged by the engine prune:\n%s", engineLogs)
			}
			if n := len(engineExecs(f, "ci-engine-remove")); n != 0 {
				t.Errorf("a failed pod lookup ran the remove program %d time(s)", n)
			}
		})
	}
}

// TestCIEnginePruneRefusesASettingItCannotActOn: an explicit empty keep list, and a
// kubernetes runner with no context, are refused at the tick: the engine is not
// listed, nothing is pruned, and the refusal names what is wrong.
func TestCIEnginePruneRefusesASettingItCannotActOn(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		breakSetting func(f *ciCacheFixture)
		wantLog      string
	}{
		"explicit empty keep list": {
			breakSetting: func(f *ciCacheFixture) { f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineKeepRepos = []string{} },
			wantLog:      "ci_engine_keep_repos",
		},
		"kubernetes runner with no context": {
			breakSetting: func(f *ciCacheFixture) { f.d.patrolConfig.Patrols.TierSweep.Runner.Context = "" },
			wantLog:      "names no control cluster",
		},
		"an unused age under the floor": {
			breakSetting: func(f *ciCacheFixture) {
				f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineUnusedAge = "30m"
			},
			wantLog: "ci_engine_unused_age",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			tc.breakSetting(f)
			f.tick()
			f.drain()
			if n := len(engineExecs(f, "ci-engine-list")) + len(engineExecs(f, "ci-engine-remove")); n != 0 {
				t.Fatalf("a refused setting ran %d engine exec(s), want none", n)
			}
			if !strings.Contains(f.logs.String(), tc.wantLog) {
				t.Errorf("the refusal does not name %q:\n%s", tc.wantLog, f.logs.String())
			}
		})
	}
}

// TestCIEnginePruneRefusesWhenTheCapSettingFails: a per-kind cap below one is a
// setting the patrol cannot act on. The settings read fails with an error naming
// the setting, so the run refuses at the tick: the engine is not listed, nothing
// is pruned, and the refusal says so.
func TestCIEnginePruneRefusesWhenTheCapSettingFails(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, -3} {
		t.Run("ci_engine_prune_max_per_kind="+strconv.Itoa(limit), func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
			f.tick()
			f.drain()

			if n := len(engineExecs(f, "ci-engine-list")) + len(engineExecs(f, "ci-engine-remove")); n != 0 {
				t.Fatalf("a refused cap ran %d engine exec(s), want none", n)
			}
			logs := f.logs.String()
			if !strings.Contains(logs, "ci_engine_prune_max_per_kind") {
				t.Errorf("the refusal does not name the setting:\n%s", logs)
			}
			if !strings.Contains(logs, "not running") {
				t.Errorf("the refused cap is not logged as a refusal:\n%s", logs)
			}
		})
	}
}

// TestCIEnginePruneSettingsNameTheSettingTheyRefuse: a setting the patrol cannot act
// on makes the settings read fail with an error naming that setting, never a default.
func TestCIEnginePruneSettingsNameTheSettingTheyRefuse(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		set     func(c *DiskMaintenanceConfig)
		wantKey string
	}{
		"an interval that is not a duration": {
			set:     func(c *DiskMaintenanceConfig) { c.CIEnginePruneInterval = "soon" },
			wantKey: "ci_engine_prune_interval",
		},
		"an age of zero": {
			set:     func(c *DiskMaintenanceConfig) { c.CIEnginePruneAge = "0h" },
			wantKey: "ci_engine_prune_age",
		},
		"an unused age under the floor": {
			set:     func(c *DiskMaintenanceConfig) { c.CIEngineUnusedAge = "30m" },
			wantKey: "ci_engine_unused_age",
		},
		"a per-kind cap below one": {
			set: func(c *DiskMaintenanceConfig) {
				zero := 0
				c.CIEnginePruneMaxPerKind = &zero
			},
			wantKey: "ci_engine_prune_max_per_kind",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := diskMaintEnabled("", agentconfig.DiskMaintenanceModeApply)
			tc.set(cfg.Patrols.DiskMaintenance)
			_, _, _, _, _, _, err := ciEnginePruneSettings(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantKey) {
				t.Errorf("ciEnginePruneSettings() error = %v, want one naming %s", err, tc.wantKey)
			}
		})
	}
}

// TestCIEngineSizeAfterIsReadFromDu: the size after a removal is du's first field.
// A du that fails, prints nothing or prints a non-number is a failed run that says
// so, and the removals still ran. A du that exits 1 is a failure whatever its
// stdout, unless every stderr line is du's own vanishing-file report: a report cut
// short, kubectl's exit report with no du line beside it, and a line in that shape
// naming a status other than the exec's (or reached with none), are failures.
func TestCIEngineSizeAfterIsReadFromDu(t *testing.T) {
	t.Parallel()
	listing := engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)}, nil, nil)
	const root = ciEngineRoot
	for name, tc := range map[string]struct {
		remove  engineRemoveAnswers
		wantLog string
	}{
		"du fails":            {engineRemoveAnswers{duFail: true}, "du of the data root failed (exit status 1, stderr: du: cannot read)"},
		"du prints nothing":   {engineRemoveAnswers{duSet: true, duOut: "\n"}, "du printed no figure"},
		"du prints a non-KiB": {engineRemoveAnswers{duSet: true, duOut: "lots\t/var/lib/docker\n"}, `du printed "lots", not a KiB figure`},
		"du prints negative":  {engineRemoveAnswers{duSet: true, duOut: "-4\t/var/lib/docker\n"}, `du printed "-4", not a KiB figure`},
		"du exits 1 with a total and other stderr": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "du: " + root + "/volumes/aaa: Permission denied\n"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: Permission denied)",
		},
		"du exits 1 with a total and no stderr": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n"}},
			"du of the data root failed (exit status 1)",
		},
		"du exits 1 with vanished files and no figure": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stderr: "du: " + root + "/volumes/aaa: No such file or directory\n"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: No such file or directory)",
		},
		"du exits 1 with vanished files and a non-KiB": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "lots\n", stderr: "du: " + root + "/volumes/aaa: No such file or directory\n"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: No such file or directory)",
		},
		"du exits 1 with another program's vanish line": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "sh: 1: ci-entrypoint: No such file or directory\n"}},
			"du of the data root failed (exit status 1, stderr: sh: 1: ci-entrypoint: No such file or directory)",
		},
		"du exits 1 with a vanish line and another program's": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "du: cannot access '" + root + "/volumes/aaa': No such file or directory\ncp: cannot stat '" + root + "/volumes/bbb': No such file or directory\n"}},
			"du of the data root failed (exit status 1, stderr: du: cannot access '" + root + "/volumes/aaa': No such file or directory)",
		},
		"du exits 1 with a first line cut short": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "du: " + root + "/volumes/aaa: No such file or direc"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: No such file or direc)",
		},
		"du exits 1 with only kubectl's exit report": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "command terminated with exit code 1\n"}},
			"du of the data root failed (exit status 1)",
		},
		"du exits 1 with a line near kubectl's exit report": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "du: " + root + "/volumes/aaa: No such file or directory\ncommand terminated with exit code one\n"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: No such file or directory)",
		},
		"du exits 1 with another program's exit report": {
			engineRemoveAnswers{duReply: &cliReply{code: 1, stdout: "10485760\t" + root + "\n", stderr: "du: " + root + "/volumes/aaa: No such file or directory\ncommand terminated with exit code 2\n"}},
			"du of the data root failed (exit status 1, stderr: du: " + root + "/volumes/aaa: No such file or directory)",
		},
		"a start failure with a line in the exit report's shape": {
			engineRemoveAnswers{duReply: &cliReply{startErr: errors.New("exec: executable file not found in $PATH"), stderr: "command terminated with exit code 1\n"}},
			"du of the data root failed (no exit status, stderr: command terminated with exit code 1)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, tc.remove)
			f.tick()
			f.drain()
			logs := f.logs.String()
			if !strings.Contains(logs, "the data root's size after could not be read") || !strings.Contains(logs, tc.wantLog) {
				t.Errorf("the log does not name an unreadable size (%q):\n%s", tc.wantLog, logs)
			}
			engineConcludedAt(t, f, ciCacheTestStart)
			if len(engineDockerExecs(f, "rm")) != 1 {
				t.Errorf("the container removal did not run before du")
			}
		})
	}
}

// TestCIEngineSizeAfterAcceptsAVanishedFile: a CI job's volume can be removed while
// du walks the data root, so du prints its total to stdout and exits 1 over the
// vanished paths, and kubectl adds its own report of that status to the same stderr.
// That figure is the size after, and the run reaches a verdict; kubectl's lines are
// not du's report, so none of them vetoes it.
func TestCIEngineSizeAfterAcceptsAVanishedFile(t *testing.T) {
	t.Parallel()
	const root = ciEngineRoot
	listing := engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)}, nil, nil)
	for name, stderr := range map[string]string{
		"two vanished volumes": "du: " + root + "/volumes/aaa: No such file or directory\n" +
			"du: " + root + "/volumes/bbb: No such file or directory\n",
		"du's own report wording": "du: cannot access '" + root + "/volumes/aaa': No such file or directory\n" +
			"du: cannot read directory '" + root + "/volumes/bbb': No such file or directory\n",
		"a kubectl warning alongside": "Warning: a transient kubectl line\n" +
			"du: " + root + "/volumes/aaa: No such file or directory\n",
		"many vanished volumes": strings.Repeat("du: "+root+"/volumes/aaa: No such file or directory\n", 40),
		"the exit report kubectl adds": "du: " + root + "/volumes/aaa: No such file or directory\n" +
			"du: " + root + "/volumes/bbb: No such file or directory\n" +
			"command terminated with exit code 1\n",
		"many vanished volumes and the exit report": strings.Repeat("du: "+root+"/volumes/aaa: No such file or directory\n", 40) +
			"command terminated with exit code 1\n",
		"kubectl's exit report ahead of du's": "command terminated with exit code 1\n" +
			"du: " + root + "/volumes/aaa: No such file or directory\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{
				duReply: &cliReply{code: 1, stdout: "8388608\t" + root + "\n", stderr: stderr},
			})
			f.tick()
			f.drain()
			logs := f.logs.String()
			if strings.Contains(logs, "the data root's size after could not be read") {
				t.Errorf("a vanished file made the size unreadable:\n%s", logs)
			}
			if !strings.Contains(logs, "40.0GB to 8.0GB") {
				t.Errorf("the verdict does not report du's total as the size after:\n%s", logs)
			}
			if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
				t.Errorf("the vanished-file run reached no verdict:\n%s", logs)
			}
		})
	}
}

// TestCIEnginePresentReadsInspectOutput: the presence inspect prints the id (the
// name, for a volume) of each object found, one per line. A line not in that
// kind's shape names nothing. The image rows are captured from the runner's dind
// (docker 28, containerd image store): the present id alone on stdout, with the
// gone id's error on stderr, which the daemon never reads. No stopped container
// or anonymous volume existed to capture, so those rows use the documented shape,
// one id or name per line.
func TestCIEnginePresentReadsInspectOutput(t *testing.T) {
	t.Parallel()
	const present = "sha256:6f1314f5fe28a6de6f7ab8e1e562b450339e1b1720882b2dd4387f651bb2b35d"
	for name, tc := range map[string]struct {
		kind string
		out  string
		want []string
	}{
		"image, one present of two (captured)": {"image", present + "\n", []string{present}},
		"image, none present":                  {"image", "", nil},
		"image, a short id names nothing":      {"image", "sha256:6f13\n" + present + "\n", []string{present}},
		"image, error text names nothing":      {"image", "Error response from daemon: No such image: " + present + "\n", nil},
		"container, two present (documented)":  {"container", engHex64('1') + "\n" + engHex64('2') + "\n", []string{engHex64('1'), engHex64('2')}},
		"container, a name names nothing":      {"container", "boring_name\n", nil},
		"volume, a name per line (documented)": {"volume", "ci-gocache\n" + engHex64('1') + "\n", []string{"ci-gocache", engHex64('1')}},
		"volume, a line with a space":          {"volume", "bad name\n", nil},
		"unknown kind":                         {"network", present + "\n", nil},
	} {
		got := ciEnginePresent(tc.kind, []byte(tc.out))
		if len(got) != len(tc.want) {
			t.Errorf("%s: present = %v, want %v", name, got, tc.want)
			continue
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("%s: %s is not reported present (%v)", name, id, got)
			}
		}
	}
}

// TestCIEnginePresenceArgv: the presence check is the kind's inspect over the
// missing ids, formatted to the id (the name for a volume), with no shell; an
// orphan is a container to docker.
func TestCIEnginePresenceArgv(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string][]string{
		"container": {"docker", "container", "inspect", "--format", "{{.Id}}", "a", "b"},
		"image":     {"docker", "image", "inspect", "--format", "{{.Id}}", "a", "b"},
		"volume":    {"docker", "volume", "inspect", "--format", "{{.Name}}", "a", "b"},
		"orphan":    {"docker", "container", "inspect", "--format", "{{.Id}}", "a", "b"},
	} {
		got := ciEngineRemoval{kind: kind}.presenceArgv([]string{"a", "b"})
		if !slices.Equal(got, want) {
			t.Errorf("%s presence argv = %q, want %q", kind, got, want)
		}
	}
}

// TestCIEnginePruneRecordsRun: every run of the engine prune appends exactly one
// run to the town's job ledger, stamped with the daemon's clock, the plan's counts,
// the data root's size before and after, the bytes each build cache step reclaimed
// and the next due one interval on, with no key for a size it did not read. A run
// that reached its verdict is "ok"; a step that failed is "failed"; a build cache
// step that reclaimed nothing while docker reported reclaimable cache records the
// empty outcome; a dry run records its plan and no build cache figure; and a
// listing the run could not read records "failed" with no counts.
func TestCIEnginePruneRecordsRun(t *testing.T) {
	t.Parallel()
	// The default ci_engine_prune_interval the fixture's empty setting takes.
	const every = time.Hour
	// The listing's data root is 40 GiB and the fixture's du answers 10 GiB.
	const beforeBytes, afterBytes = int64(40) << 30, int64(10) << 30
	sized := map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes}
	applied := map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes, "data_root_bytes_after": afterBytes}
	for name, tc := range map[string]struct {
		mode        string
		remove      engineRemoveAnswers
		setup       func(f *ciCacheFixture)
		wantOutcome string
		wantStats   map[string]int64
	}{
		"a run that reclaims build cache is ok with its bytes": {
			mode: agentconfig.DiskMaintenanceModeApply,
			setup: func(f *ciCacheFixture) {
				replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"})
				replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t2GB\n"})
				replaceEngineReply(f, "--max-used-space", cliReply{stdout: "Total:\t0B\n"})
			},
			wantOutcome: ciEngineOutcomeOK,
			wantStats:   map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes, "data_root_bytes_after": afterBytes, "build_cache_bytes": 2_000_000_000, "cache_reclaimed_bytes": 2_000_000_000, "cap_reclaimed_bytes": 0},
		},
		"a step that fails is failed": {
			mode: agentconfig.DiskMaintenanceModeApply,
			setup: func(f *ciCacheFixture) {
				replaceEngineReply(f, "-- docker builder prune", cliReply{code: 1, stderr: "Cannot connect to the Docker daemon"})
			},
			wantOutcome: ciEngineOutcomeFailed,
			wantStats:   applied,
		},
		"a removal docker leaves in place is failed": {
			mode:        agentconfig.DiskMaintenanceModeApply,
			remove:      engineRemoveAnswers{short: true},
			setup:       func(*ciCacheFixture) {},
			wantOutcome: ciEngineOutcomeFailed,
			wantStats:   map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes, "data_root_bytes_after": afterBytes, "build_cache_bytes": 0, "cache_reclaimed_bytes": 0},
		},
		"a build cache step that reclaims nothing over reclaimable cache is the empty outcome": {
			mode: agentconfig.DiskMaintenanceModeApply,
			setup: func(f *ciCacheFixture) {
				replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"})
				replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t0B\n"})
			},
			wantOutcome: "",
			wantStats:   map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes, "data_root_bytes_after": afterBytes, "build_cache_bytes": 0, "cache_reclaimed_bytes": 0, "cap_reclaimed_bytes": 0},
		},
		"a size it could not read keeps the figures read before the failure": {
			mode:        agentconfig.DiskMaintenanceModeApply,
			remove:      engineRemoveAnswers{duFail: true},
			setup:       func(*ciCacheFixture) {},
			wantOutcome: ciEngineOutcomeFailed,
			wantStats:   map[string]int64{"containers": 1, "images": 1, "volumes": 1, "data_root_bytes_before": beforeBytes, "build_cache_bytes": 0, "cache_reclaimed_bytes": 0},
		},
		"a total the run could not read records no build cache figure": {
			mode: agentconfig.DiskMaintenanceModeApply,
			setup: func(f *ciCacheFixture) {
				replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"})
				replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total: lots\n"})
			},
			wantOutcome: ciEngineOutcomeOK,
			wantStats:   applied,
		},
		"a dry run records its plan and no build cache figure": {
			mode:        agentconfig.DiskMaintenanceModeDryRun,
			setup:       func(*ciCacheFixture) {},
			wantOutcome: ciEngineOutcomeOK,
			wantStats:   sized,
		},
		"a listing the run could not read is failed with no counts": {
			mode: agentconfig.DiskMaintenanceModeApply,
			setup: func(f *ciCacheFixture) {
				replaceEngineReply(f, "ci-engine-list", cliReply{stdout: "not the list program's JSON\n"})
			},
			wantOutcome: ciEngineOutcomeFailed,
			wantStats:   nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, tc.mode, engineBuildCacheListing(t), tc.remove)
			tc.setup(f)
			f.tick()
			f.drain()

			ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
			if err != nil {
				t.Fatalf("opening the job ledger: %v", err)
			}
			runs, err := ledger.Tail(ciEnginePruneName, 10)
			if err != nil {
				t.Fatalf("reading the job ledger: %v", err)
			}
			if len(runs) != 1 {
				t.Fatalf("the run was recorded %d time(s), want once\n%s", len(runs), f.logs.String())
			}
			run := runs[0]
			if run.Job != ciEnginePruneName {
				t.Errorf("recorded run's job = %q, want %q", run.Job, ciEnginePruneName)
			}
			if !run.StartedAt.Equal(ciCacheTestStart) || !run.EndedAt.Equal(ciCacheTestStart) {
				t.Errorf("recorded run's span = %v to %v, want the daemon's clock %v", run.StartedAt, run.EndedAt, ciCacheTestStart)
			}
			if run.Outcome != tc.wantOutcome {
				t.Errorf("recorded outcome = %q, want %q", run.Outcome, tc.wantOutcome)
			}
			if !maps.Equal(run.Stats, tc.wantStats) {
				t.Errorf("recorded stats = %v, want %v", run.Stats, tc.wantStats)
			}
			if want := ciCacheTestStart.Add(every); run.NextDue == nil || !run.NextDue.Equal(want) {
				t.Errorf("recorded next due = %v, want %v", run.NextDue, want)
			}
		})
	}
}

// TestCIEnginePruneRecordsNoNextDueWhenSettingsRefused: a run whose settings cannot
// be read records "failed" with no counts and no next due. The interval it would take
// is the setting that failed, so the ledger records it as unknown rather than guessing.
// The pass refuses such a setting before it calls the prune, so this calls the prune
// with the bad setting in place, as a reload between the pass's read and the prune's
// does.
func TestCIEnginePruneRecordsNoNextDueWhenSettingsRefused(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineUnusedAge = "30m"
	if verdict, _ := f.d.ciEnginePrune(context.Background(), ciCacheGateRunner, agentconfig.DiskMaintenanceModeApply); verdict {
		t.Fatalf("a run whose settings cannot be read reported a verdict:\n%s", f.logs.String())
	}

	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	run, ok, err := ledger.Last(ciEnginePruneName)
	if err != nil {
		t.Fatalf("reading the job ledger: %v", err)
	}
	if !ok {
		t.Fatalf("a run whose settings could not be read was not recorded:\n%s", f.logs.String())
	}
	if run.Outcome != ciEngineOutcomeFailed || len(run.Stats) != 0 {
		t.Errorf("recorded outcome and stats = %q, %v, want %q and none", run.Outcome, run.Stats, ciEngineOutcomeFailed)
	}
	if run.NextDue != nil {
		t.Errorf("recorded next due = %v, want none when the interval could not be read", run.NextDue)
	}
}

// TestCIEnginePruneRunnerNamesItsRun: a pass over a runner lists that runner's pods,
// execs into its namespace and container, and names its run in the job ledger, the
// schedule and its log line. The other runner's names stay clear.
func TestCIEnginePruneRunnerNamesItsRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runner ciCacheRunner
		line   string
		other  string
	}{
		{ciCacheGateRunner, "disk_maintenance: ci engine prune: removed ", ciCacheAuxRunner.pruneName()},
		{ciCacheAuxRunner, "disk_maintenance: ci engine prune (forgejo-runner-aux): removed ", ciEnginePruneName},
	} {
		t.Run(tc.runner.deployment, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			// The fixture holds the aux runner's key out of these tests' span; record
			// both keys as never run so this runner's pass is due and neither key
			// keeps the fixture's hold.
			f.d.diskMaintSchedule.record(tc.runner.pruneName(), time.Time{})
			f.d.diskMaintSchedule.record(tc.other, time.Time{})
			f.d.runCIEnginePrunePass(tc.runner, agentconfig.DiskMaintenanceModeApply)

			if lists := f.callsWith("get pods "); len(lists) != 1 || !slices.Contains(lists[0].args, tc.runner.podLabel()) {
				t.Errorf("pod listings = %v, want one selecting %q", lists, tc.runner.podLabel())
			}
			want := []string{"-n", tc.runner.namespace, ciCacheTestPod, "-c", tc.runner.container, "--"}
			for _, c := range f.execs() {
				if i := slices.Index(c.args, "exec"); i < 0 || len(c.args) < i+1+len(want) || !slices.Equal(c.args[i+1:i+1+len(want)], want) {
					t.Errorf("exec %v does not go to %v", c.args, want)
				}
			}
			ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
			if err != nil {
				t.Fatalf("opening the job ledger: %v", err)
			}
			if _, ok, err := ledger.Last(tc.runner.pruneName()); err != nil || !ok {
				t.Errorf("no run recorded under %q: ok=%v err=%v", tc.runner.pruneName(), ok, err)
			}
			if _, ok, err := ledger.Last(tc.other); err != nil || ok {
				t.Errorf("a run recorded under %q, the other runner's job: ok=%v err=%v", tc.other, ok, err)
			}
			if last := f.d.diskMaintSchedule.lastRunAt(tc.other); !last.IsZero() {
				t.Errorf("the other runner's schedule was recorded at %v", last)
			}
			if !strings.Contains(f.logs.String(), tc.line) {
				t.Errorf("no %q line:\n%s", tc.line, f.logs.String())
			}
		})
	}
}

// TestCIEnginePruneRunnerNamesItsAttentionItem: a pass over a runner that reaches no
// verdict raises its attention item under that runner's key and label, and the other
// runner's key stays clear.
func TestCIEnginePruneRunnerNamesItsAttentionItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runner ciCacheRunner
		label  string
		other  string
	}{
		{ciCacheGateRunner, "CI engine prune", ciCacheAuxRunner.pruneName()},
		{ciCacheAuxRunner, "CI engine prune (forgejo-runner-aux)", ciEnginePruneName},
	} {
		t.Run(tc.runner.deployment, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
			f.pods = cliReply{stdout: ciCachePodsDindWaitingJSON}
			// The fixture holds the aux runner's key out of these tests' span.
			f.d.diskMaintSchedule.record(tc.runner.pruneName(), time.Time{})
			f.d.runCIEnginePrunePass(tc.runner, agentconfig.DiskMaintenanceModeApply)

			items := enginePruneItems(f)
			if len(items) != 1 || !strings.Contains(items[0].Escalation.Description, "disk maintenance "+tc.label+" did not reach a verdict") {
				t.Errorf("escalations = %+v, want one naming %q", items, tc.label)
			}
			if open := engineAlerts(f).OpenEscalations(diskMaintFailedKey(tc.other)); len(open) != 0 {
				t.Errorf("the other runner's key has %d open item(s), want none", len(open))
			}
		})
	}
}

// holdCICacheTrim records the gate runner's trim volumes as just concluded, so the
// CI cache trim's tick dispatches no pass inside an engine prune test: its pod list
// and execs stay out of the passes the test counts. The fixture holds the aux
// runner's volumes the same way.
func holdCICacheTrim(f *ciCacheFixture) {
	for _, v := range ciCacheVolumes {
		f.d.diskMaintSchedule.record(ciCacheVolumeSchedule(v), f.now)
	}
}

// engineRunnerGroups splits the fixture's calls into one group per engine prune
// pass, in the order the passes ran: a group starts at the pod list that selects a
// runner's pods. The tests using it hold the CI cache trim's volumes, whose pod
// list would otherwise open a group of its own.
func engineRunnerGroups(f *ciCacheFixture) [][]cliCall {
	var groups [][]cliCall
	for _, c := range f.cli.recorded() {
		if strings.HasPrefix(cacheTrimVerb(c.args), "get pods ") {
			groups = append(groups, nil)
		}
		if len(groups) > 0 {
			groups[len(groups)-1] = append(groups[len(groups)-1], c)
		}
	}
	return groups
}

// engineGroupDockerIDs returns the ids the group's docker calls with the given
// verb name were given, in call order.
func engineGroupDockerIDs(group []cliCall, verb string) []string {
	var ids []string
	for _, c := range group {
		if strings.Contains(cacheTrimVerb(c.args)+" ", "-- docker "+verb+" ") {
			ids = append(ids, engineDockerIDs(c.args)...)
		}
	}
	return ids
}

// TestCIEnginePruneTickPrunesBothRunners: a tick with both runners due runs one
// pass over each, in the runners' order. Each lists its own runner's pods, removes
// the old objects and keeps ci-base, and records its run under its own key.
func TestCIEnginePruneTickPrunesBothRunners(t *testing.T) {
	t.Parallel()
	listing := engListing(t,
		[]map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)},
		[]map[string]any{
			// Both are past the age the prune would remove an image at: only the
			// ci-base rule keeps them, on each runner's engine.
			engImg('a', 200*time.Hour, []string{"sha256:layer-a"}, "ci-base:latest"),
			engImg('b', 300*time.Hour, []string{"sha256:layer-b"}, "ci-base:jq17"),
			engImg('e', 100*time.Hour, []string{"sha256:layer-c"}, "gastown-daemon:ci-1"),
		},
		[]map[string]any{engVol(engHex64('1'), 30*time.Hour)},
	)
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
	// The gate runner is due from the fixture; the aux runner has never run.
	f.d.diskMaintSchedule.record(ciCacheAuxRunner.pruneName(), time.Time{})
	holdCICacheTrim(f)
	f.tick()
	f.drain()

	groups := engineRunnerGroups(f)
	if len(groups) != len(ciEnginePruneRunners) {
		t.Fatalf("engine prune passes = %d, want one per runner (%d):\n%s", len(groups), len(ciEnginePruneRunners), f.logs.String())
	}
	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	for i, runner := range ciEnginePruneRunners {
		group := groups[i]
		if len(group) == 0 {
			t.Errorf("pass %d made no call", i)
			continue
		}
		if !slices.Contains(group[0].args, runner.podLabel()) {
			t.Errorf("pass %d starts with %v, want the pod list selecting %q", i, group[0].args, runner.podLabel())
		}
		ids := engineGroupDockerIDs(group, "rmi")
		if !slices.Contains(ids, engImageID('e')) {
			t.Errorf("%s removed no unused image: rmi ids %v", runner.deployment, ids)
		}
		for _, kept := range []string{engImageID('a'), engImageID('b')} {
			if slices.Contains(ids, kept) {
				t.Errorf("%s removed ci-base image %s", runner.deployment, kept)
			}
		}
		if run, ok, err := ledger.Last(runner.pruneName()); err != nil || !ok {
			t.Errorf("%s recorded no run: ok=%v err=%v", runner.deployment, ok, err)
		} else if run.Outcome != ciEngineOutcomeOK {
			t.Errorf("%s outcome = %q, want %q", runner.deployment, run.Outcome, ciEngineOutcomeOK)
		}
		if last := f.d.diskMaintSchedule.lastRunAt(runner.pruneName()); !last.Equal(f.now) {
			t.Errorf("%s last run = %v, want %v", runner.deployment, last, f.now)
		}
	}
}

// TestCIEnginePruneTickRunsOnlyTheDueRunner: each runner is due on its own
// schedule, so a tick where only the aux runner is due prunes it and leaves the
// gate runner's engine alone.
func TestCIEnginePruneTickRunsOnlyTheDueRunner(t *testing.T) {
	t.Parallel()
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), engineRemoveAnswers{})
	// The fixture makes the gate runner due; hold it and free the aux runner.
	f.d.diskMaintSchedule.record(ciCacheGateRunner.pruneName(), f.now)
	f.d.diskMaintSchedule.record(ciCacheAuxRunner.pruneName(), time.Time{})
	holdCICacheTrim(f)
	f.tick()
	f.drain()

	groups := engineRunnerGroups(f)
	if len(groups) != 1 {
		t.Fatalf("engine prune passes = %d, want the one the aux runner's due time calls for:\n%s", len(groups), f.logs.String())
	}
	if !slices.Contains(groups[0][0].args, ciCacheAuxRunner.podLabel()) {
		t.Errorf("the pass lists %v, want the aux runner's pods", groups[0][0].args)
	}
	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	if _, ok, err := ledger.Last(ciCacheAuxRunner.pruneName()); err != nil || !ok {
		t.Errorf("the aux runner recorded no run: ok=%v err=%v", ok, err)
	}
	if _, ok, err := ledger.Last(ciEnginePruneName); err != nil || ok {
		t.Errorf("the gate runner recorded a run it was not due for: ok=%v err=%v", ok, err)
	}
}

// TestCIEnginePruneTickOneRunnerFailure: one runner's pod being down fails that
// runner's pass, reported under its own key and label, while the other runner's
// engine is still pruned and records its own verdict.
func TestCIEnginePruneTickOneRunnerFailure(t *testing.T) {
	t.Parallel()
	for _, failing := range ciEnginePruneRunners {
		t.Run(failing.deployment, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineFailureListing(t), engineRemoveAnswers{})
			// Only the failing runner's pod list reports its dind container down.
			answer := f.cli.answer
			f.cli.answer = func(c cliCall) cliReply {
				if strings.HasPrefix(cacheTrimVerb(c.args), "get pods ") && slices.Contains(c.args, failing.podLabel()) {
					return cliReply{stdout: ciCachePodsDindWaitingJSON}
				}
				return answer(c)
			}
			f.d.diskMaintSchedule.record(ciCacheAuxRunner.pruneName(), time.Time{})
			holdCICacheTrim(f)
			f.tick()
			f.drain()

			groups := engineRunnerGroups(f)
			if len(groups) != len(ciEnginePruneRunners) {
				t.Fatalf("engine prune passes = %d, want one per runner (%d):\n%s", len(groups), len(ciEnginePruneRunners), f.logs.String())
			}
			ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
			if err != nil {
				t.Fatalf("opening the job ledger: %v", err)
			}
			for i, runner := range ciEnginePruneRunners {
				ids := engineGroupDockerIDs(groups[i], "rmi")
				if runner == failing {
					if len(ids) != 0 {
						t.Errorf("%s removed ids %v, want nothing from a pass that reached no engine", runner.deployment, ids)
					}
				} else if !slices.Contains(ids, engImageID('e')) {
					t.Errorf("%s removed no unused image: rmi ids %v", runner.deployment, ids)
				}
				run, ok, err := ledger.Last(runner.pruneName())
				if err != nil || !ok {
					t.Errorf("%s recorded no run: ok=%v err=%v", runner.deployment, ok, err)
					continue
				}
				if runner == failing && run.Outcome != ciEngineOutcomeFailed {
					t.Errorf("%s outcome = %q, want %q", runner.deployment, run.Outcome, ciEngineOutcomeFailed)
				}
				if runner != failing && run.Outcome != ciEngineOutcomeOK {
					t.Errorf("%s outcome = %q, want %q", runner.deployment, run.Outcome, ciEngineOutcomeOK)
				}
			}
			items := enginePruneItems(f)
			if len(items) != 1 || !strings.Contains(items[0].Escalation.Description, "disk maintenance CI engine prune"+failing.logTag()+" did not reach a verdict") {
				t.Errorf("escalations = %+v, want one under the %s runner's label", items, failing.deployment)
			}
			if open := engineAlerts(f).OpenEscalations(diskMaintFailedKey(failing.pruneName())); len(open) != 1 {
				t.Errorf("%s has %d open item(s), want the one its failure raises", failing.deployment, len(open))
			}
			for _, runner := range ciEnginePruneRunners {
				if runner != failing && len(engineAlerts(f).OpenEscalations(diskMaintFailedKey(runner.pruneName()))) != 0 {
					t.Errorf("%s has an open item, want none", runner.deployment)
				}
			}
		})
	}
}

// failingJobLedger is a maintenance job ledger whose Append fails, as a full disk
// or a read-only .runtime makes a town's.
type failingJobLedger struct{}

func (failingJobLedger) Append(jobledger.Run) error {
	return errors.New("write .runtime/jobs/runs.jsonl: no space left on device")
}

// TestCIEnginePruneAppendFailure: a job ledger whose Append fails, or that cannot be
// opened at all, is logged once and changes nothing about the prune: the removals
// run, the verdict is reached and scheduled, and the verdict line is logged.
func TestCIEnginePruneAppendFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ledger  func() (jobRunAppender, error)
		wantLog string
	}{
		"Append fails": {
			ledger:  func() (jobRunAppender, error) { return failingJobLedger{}, nil },
			wantLog: "the run could not be recorded",
		},
		"the ledger cannot be opened": {
			ledger:  func() (jobRunAppender, error) { return nil, errors.New("jobledger: town root is empty") },
			wantLog: "the job ledger could not be opened",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engineBuildCacheListing(t), engineRemoveAnswers{})
			replaceEngineReply(f, "-- docker system df", cliReply{stdout: "Build Cache 88GB 68.8GB (100%)\n"})
			replaceEngineReply(f, "-- docker builder prune", cliReply{stdout: "Total:\t2GB\n"})
			f.d.diskMaint.jobLedger = tc.ledger
			f.tick()
			f.drain()

			logs := f.logs.String()
			if f.d.diskMaintSchedule.lastRunAt(ciEnginePruneName).IsZero() {
				t.Errorf("a failed ledger append left the run without a verdict:\n%s", logs)
			}
			if !strings.Contains(logs, "removed 1 containers, 1 images, 1 volumes") {
				t.Errorf("a failed ledger append changed the verdict line:\n%s", logs)
			}
			if want := engineLogLine(logs, tc.wantLog); want == "" {
				t.Errorf("no line names the failed ledger write (%q):\n%s", tc.wantLog, logs)
			}
			if strings.Contains(logs, "WARN") || strings.Contains(logs, "retried") {
				t.Errorf("a failed ledger append turned into a warning or a retry:\n%s", logs)
			}
		})
	}
}

// TestCapCIEnginePlanCutsOldestFirst: the container cap keeps the containers that
// stopped longest ago. The six fixture containers order differently by id, by
// creation and by stop, so a cut by another key or in the other direction names a
// different set: the plan comes back with the three oldest by stop time, the other
// three counted as remaining, and its images and volumes unchanged.
func TestCapCIEnginePlanCutsOldestFirst(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t,
		[]map[string]any{
			engCtrStopped('a', '1', "exited", 100*time.Hour, 30*time.Hour),
			engCtrStopped('b', '1', "exited", 20*time.Hour, 20*time.Hour),
			engCtrStopped('c', '1', "exited", 50*time.Hour, 7*time.Hour),
			engCtrStopped('d', '1', "exited", 300*time.Hour, 40*time.Hour),
			engCtrStopped('e', '1', "exited", 10*time.Hour, 9*time.Hour),
			engCtrStopped('f', '1', "exited", 80*time.Hour, 8*time.Hour),
		},
		[]map[string]any{engImg('1', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1")},
		[]map[string]any{engVol(engHex64('9'), 30*time.Hour)},
	))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if len(plan.containers) != 6 || len(plan.images) != 1 || len(plan.volumes) != 1 {
		t.Fatalf("the fixture planned %d containers, %d images and %d volumes, want 6, 1 and 1",
			len(plan.containers), len(plan.images), len(plan.volumes))
	}
	before := engContainerIDs(plan.containers)

	capped, remaining := capCIEnginePlan(plan, 3)

	// Stop ages: d 40h, a 30h, b 20h, e 9h, f 8h, c 7h. By id the order is a-f, and
	// by creation it would be d, a, f, c, b, e.
	if got, want := engContainerIDs(capped.containers), []string{engHex64('d'), engHex64('a'), engHex64('b')}; !slices.Equal(got, want) {
		t.Errorf("capped containers = %v, want the three oldest by stop time %v", got, want)
	}
	if want := (ciEngineRemaining{containers: 3}); remaining != want {
		t.Errorf("remaining = %+v, want %+v", remaining, want)
	}
	if got, want := engImageIDs(capped.images), engImageIDs(plan.images); !slices.Equal(got, want) {
		t.Errorf("the cap changed the images: %v, want %v", got, want)
	}
	if got, want := engVolumeNames(capped.volumes), engVolumeNames(plan.volumes); !slices.Equal(got, want) {
		t.Errorf("the cap changed the volumes: %v, want %v", got, want)
	}
	if got := engContainerIDs(plan.containers); !slices.Equal(got, before) {
		t.Errorf("the cap modified the plan it was given: %v, want %v", got, before)
	}
}

// TestCIEnginePruneCapsVolumes: the volume cap keeps the volumes created longest
// ago. Five volumes are planned against a cap of three: the three oldest by
// creation come back, the other two are counted as remaining, and the images are
// removed whole. The fixture's names and creation times order differently, so a
// cut by name names a different set.
func TestCIEnginePruneCapsVolumes(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t,
		nil,
		[]map[string]any{
			engImg('1', 100*time.Hour, []string{"sha256:layer-h"}, "gastown-daemon:ci-1"),
			engImg('2', 90*time.Hour, []string{"sha256:layer-i"}, "gastown-daemon:ci-2"),
		},
		[]map[string]any{
			engVol(engHex64('a'), 40*time.Hour),
			engVol(engHex64('b'), 20*time.Hour),
			engVol(engHex64('c'), 30*time.Hour),
			engVol(engHex64('d'), 10*time.Hour),
			engVol(engHex64('e'), 7*time.Hour),
		},
	))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if len(plan.volumes) != 5 || len(plan.images) != 2 {
		t.Fatalf("the fixture planned %d volumes and %d images, want 5 and 2", len(plan.volumes), len(plan.images))
	}
	volumesBefore := engVolumeNames(plan.volumes)
	imagesBefore := engImageIDs(plan.images)

	capped, remaining := capCIEnginePlan(plan, 3)

	// Creation ages: a 40h, c 30h, b 20h, d 10h, e 7h. By name the order is a-e,
	// so a cut by name would return a, b and c.
	if got, want := engVolumeNames(capped.volumes), []string{engHex64('a'), engHex64('c'), engHex64('b')}; !slices.Equal(got, want) {
		t.Errorf("capped volumes = %v, want the three oldest by creation time %v", got, want)
	}
	if want := (ciEngineRemaining{volumes: 2}); remaining != want {
		t.Errorf("remaining = %+v, want %+v", remaining, want)
	}
	if got, want := engImageIDs(capped.images), imagesBefore; !slices.Equal(got, want) {
		t.Errorf("the cap changed the images: %v, want them whole %v", got, want)
	}
	if len(capped.containers) != 0 {
		t.Errorf("the cap returned containers %v, want none", engContainerIDs(capped.containers))
	}
	if got := engVolumeNames(plan.volumes); !slices.Equal(got, volumesBefore) {
		t.Errorf("the cap modified the plan it was given: %v, want %v", got, volumesBefore)
	}
}

// TestCIEnginePruneCapsImages: the image cap keeps the plan's first N images, in
// the plan's order, and counts the rest as remaining. Five images are planned
// against a cap of two: the two with the most layers come back, the other three
// are counted as remaining, and the parent image waits while its child goes, so
// no run removes a parent ahead of a child. The parent's id sorts first, so a
// cut by id would keep it and drop its child instead.
func TestCIEnginePruneCapsImages(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t, nil,
		[]map[string]any{
			// 'a' is the parent of 'b': b's layers extend a's by one, so b is
			// planned before a. The other three are three-layer images ordered by id.
			engImg('a', 100*time.Hour, []string{"sha256:layer-a0", "sha256:layer-a1"}, "gastown-daemon:ci-1"),
			engImg('b', 100*time.Hour, []string{"sha256:layer-a0", "sha256:layer-a1", "sha256:layer-b2"}, "gastown-daemon:ci-2"),
			engImg('c', 100*time.Hour, []string{"sha256:layer-c0", "sha256:layer-c1", "sha256:layer-c2"}, "gastown-daemon:ci-3"),
			engImg('d', 100*time.Hour, []string{"sha256:layer-d0", "sha256:layer-d1", "sha256:layer-d2"}, "gastown-daemon:ci-4"),
			engImg('e', 100*time.Hour, []string{"sha256:layer-e0", "sha256:layer-e1", "sha256:layer-e2"}, "gastown-daemon:ci-5"),
		}, nil))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if len(plan.images) != 5 {
		t.Fatalf("the fixture planned %d images, want 5", len(plan.images))
	}
	imagesBefore := engImageIDs(plan.images)

	capped, remaining := capCIEnginePlan(plan, 2)

	// Plan order: b, c, d, e, then the two-layer parent a. By id the order is
	// a-e, so a cut by id would keep a and its child b.
	if got, want := engImageIDs(capped.images), []string{engImageID('b'), engImageID('c')}; !slices.Equal(got, want) {
		t.Errorf("capped images = %v, want the plan's first two %v", got, want)
	}
	if want := (ciEngineRemaining{images: 3}); remaining != want {
		t.Errorf("remaining = %+v, want %+v", remaining, want)
	}
	// The parent waits while its child goes: no image comes before its child.
	if slices.Contains(engImageIDs(capped.images), engImageID('a')) {
		t.Errorf("the cap kept the parent %s while removing its child", engImageID('a'))
	}
	if got := engImageIDs(plan.images); !slices.Equal(got, imagesBefore) {
		t.Errorf("the cap modified the plan it was given: %v, want %v", got, imagesBefore)
	}
}

// TestCapCIEnginePlanDefersAVolumeWithNoCreationTime: the plan comes from
// planCIEnginePrune, which refused a listing whose times do not read, so this
// cannot happen for an engine the daemon planned. The cap is total anyway: a
// volume whose creation time does not read is ordered last, so it is kept and
// counted as remaining rather than removed ahead of one whose time is known.
func TestCapCIEnginePlanDefersAVolumeWithNoCreationTime(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t, nil, nil,
		[]map[string]any{
			engVol(engHex64('a'), 40*time.Hour),
			engVol(engHex64('b'), 30*time.Hour),
			engVol(engHex64('c'), 20*time.Hour),
			engVol(engHex64('d'), 10*time.Hour),
		},
	))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	// 'b' was created 30h ago; it loses its time.
	for i := range plan.volumes {
		if plan.volumes[i].Name == engHex64('b') {
			plan.volumes[i].CreatedAt = "not a time"
		}
	}

	capped, remaining := capCIEnginePlan(plan, 3)

	// The readable ones oldest first: a at 40h, c at 20h, d at 10h; then 'b'.
	if got, want := engVolumeNames(capped.volumes), []string{engHex64('a'), engHex64('c'), engHex64('d')}; !slices.Equal(got, want) {
		t.Errorf("capped volumes = %v, want %v", got, want)
	}
	if want := (ciEngineRemaining{volumes: 1}); remaining != want {
		t.Errorf("remaining = %+v, want %+v", remaining, want)
	}
}

// TestCapCIEnginePlanAtOrAboveTheCountKeepsAll: a cap at or above the container
// count is not a cut. The plan comes back in the order it was given, nothing is
// left for a later run, and the plan itself is not modified. The fixture's stop
// order differs from its id order, so a sort on this path shows up here.
func TestCapCIEnginePlanAtOrAboveTheCountKeepsAll(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t,
		[]map[string]any{
			engCtrStopped('1', 'e', "exited", 10*time.Hour, 10*time.Hour),
			engCtrStopped('2', 'e', "exited", 30*time.Hour, 30*time.Hour),
			engCtrStopped('3', 'e', "exited", 20*time.Hour, 20*time.Hour),
		}, nil, nil))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	before := engContainerIDs(plan.containers)
	want := []string{engHex64('1'), engHex64('2'), engHex64('3')}

	for _, max := range []int{3, 4} {
		capped, remaining := capCIEnginePlan(plan, max)
		if got := engContainerIDs(capped.containers); !slices.Equal(got, want) {
			t.Errorf("cap %d returned containers %v, want the plan's order %v", max, got, want)
		}
		if remaining != (ciEngineRemaining{}) {
			t.Errorf("cap %d left %+v remaining, want none", max, remaining)
		}
	}
	if got := engContainerIDs(plan.containers); !slices.Equal(got, before) {
		t.Errorf("the cap modified the plan it was given: %v, want %v", got, before)
	}
}

// TestCapCIEnginePlanDefersAContainerWithNoStopTime: the plan comes from
// planCIEnginePrune, which refused a listing whose times do not read, so this
// cannot happen for an engine the daemon planned. The cap is total anyway: a
// container whose created or finish time does not read is ordered last, so it is
// kept and counted as remaining rather than removed ahead of one whose stop time
// is known, and the unreadable ones order by id.
func TestCapCIEnginePlanDefersAContainerWithNoStopTime(t *testing.T) {
	t.Parallel()
	for name, corrupt := range map[string]func(*ciEngineContainer){
		"a creation time that does not read": func(c *ciEngineContainer) { c.Created = "not a time" },
		"a finish time that does not read":   func(c *ciEngineContainer) { c.State.FinishedAt = "not a time" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listing := engDecode(t, engListing(t,
				[]map[string]any{
					engCtrStopped('2', 'e', "exited", 40*time.Hour, 40*time.Hour),
					engCtrStopped('1', 'e', "exited", 30*time.Hour, 30*time.Hour),
					engCtrStopped('4', 'e', "exited", 20*time.Hour, 20*time.Hour),
					engCtrStopped('3', 'e', "exited", 10*time.Hour, 10*time.Hour),
				}, nil, nil))
			plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
			if err != nil {
				t.Fatalf("planning: %v", err)
			}
			// '1' stopped 30h ago and '3' 10h ago; both lose their time.
			for i := range plan.containers {
				if id := plan.containers[i].ID; id == engHex64('1') || id == engHex64('3') {
					corrupt(&plan.containers[i])
				}
			}

			capped, remaining := capCIEnginePlan(plan, 3)

			got := engContainerIDs(capped.containers)
			// The readable ones oldest first: '2' at 40h, '4' at 20h; then the
			// unreadable ones by id.
			if want := []string{engHex64('2'), engHex64('4'), engHex64('1')}; !slices.Equal(got, want) {
				t.Errorf("capped containers = %v, want %v", got, want)
			}
			if want := (ciEngineRemaining{containers: 1}); remaining != want {
				t.Errorf("remaining = %+v, want %+v", remaining, want)
			}
		})
	}
}

// engContainerIDs is the ids of the given containers, in their order.
func engContainerIDs(cs []ciEngineContainer) []string {
	ids := make([]string, 0, len(cs))
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	return ids
}

// engImageIDs is the ids of the given images, in their order.
func engImageIDs(imgs []ciEngineImage) []string {
	ids := make([]string, 0, len(imgs))
	for _, img := range imgs {
		ids = append(ids, img.ID)
	}
	return ids
}

// engVolumeNames is the names of the given volumes, in their order.
func engVolumeNames(vs []ciEngineVolume) []string {
	names := make([]string, 0, len(vs))
	for _, v := range vs {
		names = append(names, v.Name)
	}
	return names
}

// TestCapCIEnginePlanCapsBelowOneToNothing: a cap of zero or less removes no
// container and leaves every one of them remaining. The setting refuses a cap
// below one, so no daemon caller passes this; the function stays total for one
// that does.
func TestCapCIEnginePlanCapsBelowOneToNothing(t *testing.T) {
	t.Parallel()
	listing := engDecode(t, engListing(t,
		[]map[string]any{
			engCtrStopped('1', 'e', "exited", 10*time.Hour, 10*time.Hour),
			engCtrStopped('2', 'e', "exited", 20*time.Hour, 20*time.Hour),
		}, nil, nil))
	plan, err := planCIEnginePrune(listing, ciCacheTestStart, 48*time.Hour, 6*time.Hour, []string{"ci-base"})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	for _, max := range []int{0, -1} {
		capped, remaining := capCIEnginePlan(plan, max)
		if len(capped.containers) != 0 {
			t.Errorf("cap %d returned %v, want no container removed", max, engContainerIDs(capped.containers))
		}
		if want := (ciEngineRemaining{containers: 2}); remaining != want {
			t.Errorf("cap %d left %+v remaining, want %+v", max, remaining, want)
		}
	}
}

// TestCIEnginePruneCapVolumesRemaining: a run removes at most
// ci_engine_prune_max_per_kind volumes, the ones created longest ago first, and the
// volumes it leaves are not a failure: the run is recorded ok with the usual next
// due, raises no item, and its log names how many wait for a later run.
func TestCIEnginePruneCapVolumesRemaining(t *testing.T) {
	t.Parallel()
	// Five anonymous volumes past the unused age, each created a different number
	// of hours ago, so the cap's oldest-first order is not the plan's name order.
	listing := engListing(t, nil, nil, []map[string]any{
		engVol(engHex64('1'), 30*time.Hour),
		engVol(engHex64('2'), 70*time.Hour),
		engVol(engHex64('3'), 40*time.Hour),
		engVol(engHex64('4'), 60*time.Hour),
		engVol(engHex64('5'), 50*time.Hour),
	})
	const every = time.Hour // the default interval the fixture's empty setting takes
	limit := 2
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
	f.tick()
	f.drain()

	execs := engineDockerExecs(f, "volume rm")
	if len(execs) != 1 {
		t.Fatalf("docker volume rm ran %d time(s), want once:\n%s", len(execs), f.logs.String())
	}
	if got, want := engineDockerIDs(execs[0].args), []string{engHex64('2'), engHex64('4')}; !slices.Equal(got, want) {
		t.Errorf("docker volume rm removed %q, want the two oldest %q", got, want)
	}
	logs := f.logs.String()
	if want := "0 container(s), 0 image(s), 3 volume(s) remain for a later run, over ci_engine_prune_max_per_kind 2"; !strings.Contains(logs, want) {
		t.Errorf("the run's log does not name the volumes left behind (%q):\n%s", want, logs)
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("a run that left volumes raised %d item(s): %+v", len(items), items)
	}

	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	runs, err := ledger.Tail(ciEnginePruneName, 10)
	if err != nil {
		t.Fatalf("reading the job ledger: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("the run was recorded %d time(s), want once", len(runs))
	}
	if runs[0].Outcome != ciEngineOutcomeOK {
		t.Errorf("recorded outcome = %q, want %q", runs[0].Outcome, ciEngineOutcomeOK)
	}
	if want := ciCacheTestStart.Add(every); runs[0].NextDue == nil || !runs[0].NextDue.Equal(want) {
		t.Errorf("recorded next due = %v, want the usual %v", runs[0].NextDue, want)
	}
}

// TestCIEnginePruneCapsContainers: a run removes at most
// ci_engine_prune_max_per_kind containers, the ones stopped longest ago first,
// and leaves the rest for a later run. The images and volumes the plan names are
// removed whole: five containers against a cap of two remove the two oldest and
// report three remaining, while the unused image and unused anonymous volume go
// in full.
//
// A container the cap keeps stays in the engine, so the image it was created
// from and the volumes it mounts cannot go this run, even though the planner
// named them: it decides what is in use from the containers it plans to remove.
// The kept containers here share an image and one of them holds a volume, so a
// plan that removed them would take an image and a volume out from under a
// container that is still there.
func TestCIEnginePruneCapsContainers(t *testing.T) {
	t.Parallel()
	listing := engListing(t,
		[]map[string]any{
			// Stopped 50h and 40h ago: the two the cap removes.
			engCtrStopped('1', 'b', "exited", 100*time.Hour, 50*time.Hour),
			engCtrStopped('2', 'b', "exited", 100*time.Hour, 40*time.Hour),
			// Stopped 30h, 20h and 10h ago: the three the cap keeps. '5' holds an
			// anonymous volume.
			engCtrStopped('3', 'b', "exited", 100*time.Hour, 30*time.Hour),
			engCtrStopped('4', 'b', "exited", 100*time.Hour, 20*time.Hour),
			engCtrStopped('5', 'b', "exited", 100*time.Hour, 10*time.Hour, engHex64('5')),
		},
		[]map[string]any{
			// 'a' is unused and goes whole; 'b' is the image every container uses,
			// so the three the cap keeps still need it.
			engImg('a', 100*time.Hour, []string{"sha256:layer-a"}, "gastown-daemon:ci-1"),
			engImg('b', 100*time.Hour, []string{"sha256:layer-b"}, "gastown-daemon:ci-2"),
		},
		[]map[string]any{
			// '5' is held by the kept container; '6' is unused and goes.
			engVol(engHex64('5'), 30*time.Hour),
			engVol(engHex64('6'), 30*time.Hour),
		},
	)
	limit := 2
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
	f.tick()
	f.drain()

	execs := engineDockerExecs(f, "rm")
	if len(execs) != 1 {
		t.Fatalf("docker rm ran %d time(s), want once:\n%s", len(execs), f.logs.String())
	}
	if got, want := engineDockerIDs(execs[0].args), []string{engHex64('1'), engHex64('2')}; !slices.Equal(got, want) {
		t.Errorf("docker rm removed %q, want the two stopped longest ago %q", got, want)
	}
	if want := "3 container(s), 0 image(s), 0 volume(s) remain for a later run, over ci_engine_prune_max_per_kind 2"; !strings.Contains(f.logs.String(), want) {
		t.Errorf("the run's log does not name the containers left behind (%q):\n%s", want, f.logs.String())
	}

	rmi := engineDockerExecs(f, "rmi")
	if len(rmi) != 1 {
		t.Fatalf("docker rmi ran %d time(s), want once:\n%s", len(rmi), f.logs.String())
	}
	if got, want := engineDockerIDs(rmi[0].args), []string{engImageID('a')}; !slices.Equal(got, want) {
		t.Errorf("docker rmi removed %q, want only the unused image %q: the kept containers still use %s",
			got, want, engImageID('b'))
	}

	volumeRm := engineDockerExecs(f, "volume rm")
	if len(volumeRm) != 1 {
		t.Fatalf("docker volume rm ran %d time(s), want once:\n%s", len(volumeRm), f.logs.String())
	}
	if got, want := engineDockerIDs(volumeRm[0].args), []string{engHex64('6')}; !slices.Equal(got, want) {
		t.Errorf("docker volume rm removed %q, want only the unused volume %q: the kept container still mounts %s",
			got, want, engHex64('5'))
	}
	if !strings.Contains(f.logs.String(), "removed 2 containers, 1 images, 1 volumes") {
		t.Errorf("the verdict line does not name the capped removal:\n%s", f.logs.String())
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("a run that left containers raised %d item(s): %+v", len(items), items)
	}
}

// TestCIEnginePruneCapRemaining: a run that leaves stopped containers for a later
// run is a verdict, not a failure: it is recorded ok with the usual next due,
// raises no item, and its log names how many containers wait.
func TestCIEnginePruneCapRemaining(t *testing.T) {
	t.Parallel()
	listing := engListing(t,
		[]map[string]any{
			engCtrStopped('1', 'a', "exited", 100*time.Hour, 30*time.Hour),
			engCtrStopped('2', 'a', "exited", 100*time.Hour, 20*time.Hour),
			engCtrStopped('3', 'a', "exited", 100*time.Hour, 10*time.Hour),
		}, nil, nil)
	const every = time.Hour // the default interval the fixture's empty setting takes
	limit := 1
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
	f.tick()
	f.drain()

	execs := engineDockerExecs(f, "rm")
	if len(execs) != 1 {
		t.Fatalf("docker rm ran %d time(s), want once:\n%s", len(execs), f.logs.String())
	}
	if got, want := engineDockerIDs(execs[0].args), []string{engHex64('1')}; !slices.Equal(got, want) {
		t.Errorf("docker rm removed %q, want the one stopped longest ago %q", got, want)
	}
	if want := "2 container(s), 0 image(s), 0 volume(s) remain for a later run, over ci_engine_prune_max_per_kind 1"; !strings.Contains(f.logs.String(), want) {
		t.Errorf("the run's log does not name the containers left behind (%q):\n%s", want, f.logs.String())
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("a run that left containers raised %d item(s): %+v", len(items), items)
	}

	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	runs, err := ledger.Tail(ciEnginePruneName, 10)
	if err != nil {
		t.Fatalf("reading the job ledger: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("the run was recorded %d time(s), want once", len(runs))
	}
	if runs[0].Outcome != ciEngineOutcomeOK {
		t.Errorf("recorded outcome = %q, want %q", runs[0].Outcome, ciEngineOutcomeOK)
	}
	if want := ciCacheTestStart.Add(every); runs[0].NextDue == nil || !runs[0].NextDue.Equal(want) {
		t.Errorf("recorded next due = %v, want the usual %v", runs[0].NextDue, want)
	}
}

// engTaskCtr is a job container's inspect as docker 29.9.3 printed it in the
// overseer's 2026-11-24 capture, with the fields the rule reads: Id, Image, Name,
// State.Status and State.StartedAt.
func engTaskCtr(t *testing.T, id byte, name, status, startedAt string) ciEngineContainer {
	t.Helper()
	raw := fmt.Sprintf(`{"Id":%q,"Image":%q,"Name":%q,"State":{"Status":%q,"StartedAt":%q}}`,
		engHex64(id), engImageID('a'), name, status, startedAt)
	var c ciEngineContainer
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("decoding the container: %v", err)
	}
	return c
}

// engJob is a running Actions job container's inspect for engListing.
func engJob(id byte, task int64, running time.Duration) map[string]any {
	c := engCtr(id, 'a', "running", running)
	c["Name"] = fmt.Sprintf("/FORGEJO-ACTIONS-TASK-%d_WF_JOB", task)
	c["State"].(map[string]any)["StartedAt"] = engAgo(running)
	return c
}

// TestCIEngineOrphanCandidates: only a running container whose name is a Forgejo
// Actions job's and whose process started more than the age ago is a candidate, and
// it carries the task id from its name.
func TestCIEngineOrphanCandidates(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ctr        ciEngineContainer
		wantTaskID int64 // 0: not a candidate
	}{
		"a three-day job at 12h":     {ctr: engTaskCtr(t, '1', "/FORGEJO-ACTIONS-TASK-22148_WORKFLOW-abc_JOB-check", "running", engAgo(72*time.Hour)), wantTaskID: 22148},
		"a job an hour old at 12h":   {ctr: engTaskCtr(t, '2', "/FORGEJO-ACTIONS-TASK-22149_WORKFLOW-abc_JOB-check", "running", engAgo(time.Hour))},
		"a job exactly the age old":  {ctr: engTaskCtr(t, '3', "/FORGEJO-ACTIONS-TASK-22150_WORKFLOW-abc_JOB-check", "running", engAgo(12*time.Hour))},
		"another name":               {ctr: engTaskCtr(t, '4', "/ci-base", "running", engAgo(72*time.Hour))},
		"a task name with no digits": {ctr: engTaskCtr(t, '5', "/FORGEJO-ACTIONS-TASK-check_WORKFLOW_JOB", "running", engAgo(72*time.Hour))},
		"an exited task container":   {ctr: engTaskCtr(t, '6', "/FORGEJO-ACTIONS-TASK-22151_WORKFLOW-abc_JOB-check", "exited", engAgo(72*time.Hour))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := ciEngineOrphanCandidates([]ciEngineContainer{tc.ctr}, ciCacheTestStart, 12*time.Hour)
			if err != nil {
				t.Fatalf("candidates: %v", err)
			}
			if tc.wantTaskID == 0 {
				if len(got) != 0 {
					t.Fatalf("got %d candidate(s), want none", len(got))
				}
				return
			}
			if len(got) != 1 || got[0].TaskID != tc.wantTaskID || got[0].Container.ID != tc.ctr.ID {
				t.Fatalf("candidates = %+v, want one: the container %s, task %d", got, tc.ctr.ID, tc.wantTaskID)
			}
		})
	}
}

// TestCIEngineOrphanCandidatesRefuses: a running job's inspect that does not read is
// an error naming the container, never a container skipped as if it were not a job.
func TestCIEngineOrphanCandidatesRefuses(t *testing.T) {
	t.Parallel()
	for name, ctr := range map[string]ciEngineContainer{
		"started at that is not RFC 3339": engTaskCtr(t, '7', "/FORGEJO-ACTIONS-TASK-22152_WORKFLOW-abc_JOB-check", "running", "three days ago"),
		"task id past an int64":           engTaskCtr(t, '8', "/FORGEJO-ACTIONS-TASK-99999999999999999999_WORKFLOW-abc_JOB-check", "running", engAgo(72*time.Hour)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ciEngineOrphanCandidates([]ciEngineContainer{ctr}, ciCacheTestStart, 12*time.Hour)
			if err == nil {
				t.Fatalf("the container %s was not refused", ctr.Name)
			}
			if !strings.Contains(err.Error(), ctr.Name) {
				t.Errorf("the refusal does not name the container: %v", err)
			}
		})
	}
}

// TestCIEngineSplitOrphans: a candidate whose task no longer runs is an orphan
// and one whose task the set holds as running is kept, both in the listing's
// order; an empty candidate list gives neither.
func TestCIEngineSplitOrphans(t *testing.T) {
	t.Parallel()
	const cancelled, live = 22148, 22149
	job := func(id byte, taskID int64) ciEngineJobContainer {
		return ciEngineJobContainer{
			Container: engTaskCtr(t, id, fmt.Sprintf("/FORGEJO-ACTIONS-TASK-%d_WORKFLOW-abc_JOB-check", taskID), "running", engAgo(72*time.Hour)),
			TaskID:    taskID,
		}
	}
	ids := func(cs []ciEngineContainer) []string {
		out := make([]string, 0, len(cs))
		for _, c := range cs {
			out = append(out, c.ID)
		}
		return out
	}
	for name, tc := range map[string]struct {
		cands       []ciEngineJobContainer
		running     map[int64]bool
		wantOrphans []string
		wantKept    []string
	}{
		"a cancelled task is an orphan": {
			cands:       []ciEngineJobContainer{job('1', cancelled)},
			running:     map[int64]bool{live: true},
			wantOrphans: []string{engHex64('1')},
		},
		"a running task is kept": {
			cands:    []ciEngineJobContainer{job('2', live)},
			running:  map[int64]bool{live: true},
			wantKept: []string{engHex64('2')},
		},
		"no candidates": {
			running: map[int64]bool{live: true},
		},
		"a mixed list keeps the listing's order": {
			cands:       []ciEngineJobContainer{job('3', cancelled), job('4', live), job('5', cancelled)},
			running:     map[int64]bool{live: true},
			wantOrphans: []string{engHex64('3'), engHex64('5')},
			wantKept:    []string{engHex64('4')},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			orphans, kept := ciEngineSplitOrphans(tc.cands, tc.running)
			if got := ids(orphans); !slices.Equal(got, tc.wantOrphans) {
				t.Errorf("orphans = %q, want %q", got, tc.wantOrphans)
			}
			if got := ids(kept); !slices.Equal(got, tc.wantKept) {
				t.Errorf("keptRunning = %q, want %q", got, tc.wantKept)
			}
		})
	}
}

// TestCIEnginePlanOrphan: a running job container past the age is an orphan when
// its task no longer runs, kept and named when it does, and neither when young. A
// dry run lists the orphans and the containers left alone.
func TestCIEnginePlanOrphan(t *testing.T) {
	t.Parallel()
	const cancelled, live, young = 22148, 22149, 22150
	l := engDecode(t, engListing(t, []map[string]any{
		engJob('1', cancelled, 72*time.Hour),
		engJob('2', live, 72*time.Hour),
		engJob('3', young, time.Hour),
	}, nil, nil))
	plan, err := planCIEnginePrune(l, ciCacheTestStart, 48*time.Hour, 24*time.Hour, []string{"ci-base"},
		ciEngineOrphanRule{age: 12 * time.Hour, running: map[int64]bool{live: true}})
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if len(plan.orphans) != 1 || plan.orphans[0].ID != engHex64('1') {
		t.Errorf("orphans = %v, want the cancelled task's old container alone", plan.orphans)
	}
	if len(plan.keptRunning) != 1 || plan.keptRunning[0].ID != engHex64('2') {
		t.Errorf("keptRunning = %v, want the running task's old container alone", plan.keptRunning)
	}
	t.Run("a dry run lists the orphans and the containers left alone", func(t *testing.T) {
		t.Parallel()
		l := engListing(t, []map[string]any{engJob('1', cancelled, 72*time.Hour), engJob('2', live, 72*time.Hour)}, nil, nil)
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeDryRun, l, engineRemoveAnswers{})
		f.d.diskMaint.runningTasks = func(context.Context) (map[int64]bool, error) { return map[int64]bool{live: true}, nil }
		f.tick()
		f.drain()
		logs := f.logs.String()
		for _, want := range []string{
			"dry_run: would remove orphan container " + engHex64('1')[:12],
			"leaves container " + engHex64('2')[:12] + " alone, task still running in Forgejo",
			"1 orphan container(s) planned, 1 left alone, task still running in Forgejo",
		} {
			if !strings.Contains(logs, want) {
				t.Errorf("the dry run's log lacks %q:\n%s", want, logs)
			}
		}
	})
}

// TestCIEnginePlanOrphanRefuses: a failed running-task read plans no orphan and
// the prune runs as it would without the rule, its refusal logged once; an orphan
// age the patrol cannot act on fails the run before the engine is listed.
func TestCIEnginePlanOrphanRefuses(t *testing.T) {
	t.Parallel()
	t.Run("a failed read plans no orphan and the prune continues", func(t *testing.T) {
		t.Parallel()
		l := engListing(t, []map[string]any{engCtr('4', 'e', "exited", 100*time.Hour), engJob('1', 22148, 72*time.Hour)}, nil, nil)
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeDryRun, l, engineRemoveAnswers{})
		f.d.diskMaint.runningTasks = func(context.Context) (map[int64]bool, error) { return nil, errors.New("forgejo is unreachable") }
		f.tick()
		f.drain()
		logs := f.logs.String()
		if want := "dry_run: would remove container " + engHex64('4')[:12]; !strings.Contains(logs, want) {
			t.Errorf("the prune did not continue past the failed read (%q):\n%s", want, logs)
		}
		if strings.Contains(logs, "orphan container") || strings.Contains(logs, "left alone") {
			t.Errorf("a failed read still planned an orphan:\n%s", logs)
		}
		if n := strings.Count(logs, "the running task ids could not be read"); n != 1 {
			t.Errorf("the refusal is logged %d time(s), want once:\n%s", n, logs)
		}
	})
	t.Run("a candidate whose start time does not read fails the plan", func(t *testing.T) {
		t.Parallel()
		c := engJob('1', 22148, 72*time.Hour)
		c["State"].(map[string]any)["StartedAt"] = "three days ago"
		_, err := planCIEnginePrune(engDecode(t, engListing(t, []map[string]any{c}, nil, nil)), ciCacheTestStart,
			48*time.Hour, 24*time.Hour, []string{"ci-base"}, ciEngineOrphanRule{12 * time.Hour, map[int64]bool{}})
		if err == nil {
			t.Errorf("a job container with an unreadable start time was planned")
		}
	})
	t.Run("an orphan age the patrol cannot act on fails the run", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, engListing(t, nil, nil, nil), engineRemoveAnswers{})
		f.d.patrolConfig.Patrols.DiskMaintenance.CIEngineOrphanJobAge = "1h"
		f.tick()
		f.drain()
		if n := len(engineExecs(f, "ci-engine-list")); n != 0 {
			t.Fatalf("a refused orphan age ran %d engine exec(s), want none", n)
		}
		if logs := f.logs.String(); !strings.Contains(logs, "ci_engine_orphan_job_age") {
			t.Errorf("the refusal does not name the setting:\n%s", logs)
		}
	})
}

// TestCIEnginePruneOrphanRemoved: an orphan, a running job container whose task
// no longer runs, goes with the forced verb docker rm -f, and the verdict counts
// it beside the other kinds.
func TestCIEnginePruneOrphanRemoved(t *testing.T) {
	t.Parallel()
	const cancelled = 22148
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply,
		engListing(t, []map[string]any{engJob('1', cancelled, 72*time.Hour)}, nil, nil),
		engineRemoveAnswers{})
	f.tick()
	f.drain()

	execs := engineDockerExecs(f, "rm")
	if len(execs) != 1 {
		t.Fatalf("docker rm ran %d time(s), want once:\n%s", len(execs), f.logs.String())
	}
	i := slices.Index(execs[0].args, "docker")
	if i < 0 {
		t.Fatalf("the orphan removal is no docker command: %q", execs[0].args)
	}
	if got, want := execs[0].args[i:], []string{"docker", "rm", "-f", engHex64('1')}; !slices.Equal(got, want) {
		t.Errorf("orphan removal argv = %q, want the forced verb %q", got, want)
	}
	if want := "removed 0 containers, 0 images, 0 volumes, 1 orphaned job containers"; !strings.Contains(f.logs.String(), want) {
		t.Errorf("the verdict does not count the orphan beside the other kinds (%q):\n%s", want, f.logs.String())
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("a removed orphan raised %d item(s): %+v", len(items), items)
	}
}

// TestCIEnginePruneOrphanDryRun: a dry run removes nothing, naming the orphan it
// would remove, and a run with no orphan keeps the verdict line it always had.
func TestCIEnginePruneOrphanDryRun(t *testing.T) {
	t.Parallel()
	t.Run("a dry run sends no removal", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeDryRun,
			engListing(t, []map[string]any{engJob('1', 22148, 72*time.Hour)}, nil, nil),
			engineRemoveAnswers{})
		f.tick()
		f.drain()
		for _, verb := range []string{"rm", "rmi", "volume rm", "builder prune"} {
			if n := len(engineDockerExecs(f, verb)); n != 0 {
				t.Errorf("a dry run ran %d docker %q command(s)", n, verb)
			}
		}
		if want := "dry_run: would remove orphan container " + engHex64('1')[:12]; !strings.Contains(f.logs.String(), want) {
			t.Errorf("the dry run's log lacks %q:\n%s", want, f.logs.String())
		}
	})
	t.Run("no orphan keeps today's verdict line", func(t *testing.T) {
		t.Parallel()
		f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply,
			engListing(t, []map[string]any{engCtr('4', 'e', "exited", 100*time.Hour)}, nil, nil),
			engineRemoveAnswers{})
		f.tick()
		f.drain()
		logs := f.logs.String()
		if want := "removed 1 containers, 0 images, 0 volumes"; !strings.Contains(logs, want) {
			t.Errorf("the verdict lost its old line (%q):\n%s", want, logs)
		}
		if strings.Contains(logs, "orphaned job containers") {
			t.Errorf("a run without an orphan still names one:\n%s", logs)
		}
	})
}

// TestCIEngineRunningTaskSet: each target is asked once for its repository's
// running task ids with the pass's token, and the set holds the union of the ids
// they answer.
func TestCIEngineRunningTaskSet(t *testing.T) {
	t.Parallel()
	const token = "tok-running-set"
	targets := []landingInfraTarget{
		{Rig: "alpha", Owner: "o", Repo: "a", APIBase: "https://fj/a"},
		{Rig: "beta", Owner: "o", Repo: "b", APIBase: "https://fj/b"},
	}
	answers := map[string][]int64{"a": {1, 2}, "b": {2, 3}}
	var asked []string
	read := func(_ context.Context, apiBase, gotToken, owner, repo string) ([]int64, error) {
		asked = append(asked, apiBase+" "+owner+"/"+repo+" "+gotToken)
		return answers[repo], nil
	}
	got, err := ciEngineRunningTaskSet(context.Background(), targets, token, read)
	if err != nil {
		t.Fatalf("running task set: %v", err)
	}
	if want := map[int64]bool{1: true, 2: true, 3: true}; !maps.Equal(got, want) {
		t.Errorf("set = %v, want the union %v", got, want)
	}
	wantAsked := []string{"https://fj/a o/a tok-running-set", "https://fj/b o/b tok-running-set"}
	if !slices.Equal(asked, wantAsked) {
		t.Errorf("reads = %q, want %q", asked, wantAsked)
	}
}

// TestCIEngineRunningTaskSetRefuses: a failing read, a target whose instance did
// not resolve, an empty token and no target are each an error with no set, and
// no error names the token.
func TestCIEngineRunningTaskSetRefuses(t *testing.T) {
	t.Parallel()
	const token = "tok-must-not-leak"
	ok := []landingInfraTarget{{Rig: "alpha", Owner: "o", Repo: "a", APIBase: "https://fj"}}
	notAsked := func(t *testing.T) func(context.Context, string, string, string, string) ([]int64, error) {
		return func(context.Context, string, string, string, string) ([]int64, error) {
			t.Fatalf("a repository it cannot use was asked")
			return nil, nil
		}
	}
	for name, tc := range map[string]struct {
		targets []landingInfraTarget
		token   string
		read    func(context.Context, string, string, string, string) ([]int64, error)
	}{
		"a failing read": {
			targets: ok,
			token:   token,
			read: func(context.Context, string, string, string, string) ([]int64, error) {
				return nil, fmt.Errorf("the query was refused for %s", token)
			},
		},
		"a target whose instance did not resolve": {
			targets: []landingInfraTarget{{Rig: "broken", BaseErr: errors.New("no remote URL")}},
			token:   token,
			read:    nil, // set below, per subtest
		},
		"an empty token": {
			targets: ok,
			read:    nil,
		},
		"no target": {
			token: token,
			read:  nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			read := tc.read
			if read == nil {
				read = notAsked(t)
			}
			got, err := ciEngineRunningTaskSet(context.Background(), tc.targets, tc.token, read)
			if err == nil {
				t.Fatalf("not refused: set = %v", got)
			}
			if got != nil {
				t.Errorf("the refusal returned a set: %v", got)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("the refusal names the token: %v", err)
			}
		})
	}
}

// TestCIEnginePruneCapImagesRemaining: a run removes at most
// ci_engine_prune_max_per_kind images, the plan's first ones, and the images it
// leaves are not a failure: the run is recorded ok with the usual next due,
// raises no item, and its log names how many wait for a later run.
func TestCIEnginePruneCapImagesRemaining(t *testing.T) {
	t.Parallel()
	// Five images past the image age: the four with three layers order by id, b
	// to e, then the two-layer parent a.
	listing := engListing(t, nil, []map[string]any{
		engImg('a', 100*time.Hour, []string{"sha256:layer-a0", "sha256:layer-a1"}, "gastown-daemon:ci-1"),
		engImg('b', 100*time.Hour, []string{"sha256:layer-a0", "sha256:layer-a1", "sha256:layer-b2"}, "gastown-daemon:ci-2"),
		engImg('c', 100*time.Hour, []string{"sha256:layer-c0", "sha256:layer-c1", "sha256:layer-c2"}, "gastown-daemon:ci-3"),
		engImg('d', 100*time.Hour, []string{"sha256:layer-d0", "sha256:layer-d1", "sha256:layer-d2"}, "gastown-daemon:ci-4"),
		engImg('e', 100*time.Hour, []string{"sha256:layer-e0", "sha256:layer-e1", "sha256:layer-e2"}, "gastown-daemon:ci-5"),
	}, nil)
	const every = time.Hour // the default interval the fixture's empty setting takes
	limit := 2
	f := newCIEngineFixture(t, agentconfig.DiskMaintenanceModeApply, listing, engineRemoveAnswers{})
	f.d.patrolConfig.Patrols.DiskMaintenance.CIEnginePruneMaxPerKind = &limit
	f.tick()
	f.drain()

	execs := engineDockerExecs(f, "rmi")
	if len(execs) != 1 {
		t.Fatalf("docker rmi ran %d time(s), want once:\n%s", len(execs), f.logs.String())
	}
	if got, want := engineDockerIDs(execs[0].args), []string{engImageID('b'), engImageID('c')}; !slices.Equal(got, want) {
		t.Errorf("docker rmi removed %q, want the plan's first two %q", got, want)
	}
	logs := f.logs.String()
	if want := "0 container(s), 3 image(s), 0 volume(s) remain for a later run, over ci_engine_prune_max_per_kind 2"; !strings.Contains(logs, want) {
		t.Errorf("the run's log does not name the images left behind (%q):\n%s", want, logs)
	}
	if !strings.Contains(logs, "removed 0 containers, 2 images, 0 volumes") {
		t.Errorf("the verdict line does not name the capped removal:\n%s", logs)
	}
	if items := enginePruneItems(f); len(items) != 0 {
		t.Errorf("a run that left images raised %d item(s): %+v", len(items), items)
	}

	ledger, err := jobledger.NewLedger(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("opening the job ledger: %v", err)
	}
	runs, err := ledger.Tail(ciEnginePruneName, 10)
	if err != nil {
		t.Fatalf("reading the job ledger: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("the run was recorded %d time(s), want once", len(runs))
	}
	if runs[0].Outcome != ciEngineOutcomeOK {
		t.Errorf("recorded outcome = %q, want %q", runs[0].Outcome, ciEngineOutcomeOK)
	}
	if want := ciCacheTestStart.Add(every); runs[0].NextDue == nil || !runs[0].NextDue.Equal(want) {
		t.Errorf("recorded next due = %v, want the usual %v", runs[0].NextDue, want)
	}
}

// TestCIEngineRunningTasksWired: the production runningTasks seam reads every
// watched repository's running task ids through the landing_infra prober, unions
// them, and sends the first target's viewer token, the one file a town has. It
// refuses a target with no viewer token file, no watched repository and targets
// naming two instances, and asks no repository in each refusal.
func TestCIEngineRunningTasksWired(t *testing.T) {
	t.Parallel()
	viewer := infraTokenFile(t, "viewer", "viewer-token")
	other := infraTokenFile(t, "viewer", "another-file")
	// fjTarget is a target on apiBase whose viewer token file is viewer.
	fjTarget := func(rig, apiBase, viewer string) landingInfraTarget {
		return landingInfraTarget{Rig: rig, Owner: "o", Repo: rig, APIBase: apiBase, ViewerTokenPath: viewer}
	}
	for name, tc := range map[string]struct {
		targets    []landingInfraTarget
		tasks      map[string][]int64
		wantSet    map[int64]bool
		wantTokens []string
		wantErr    string
	}{
		"the seam unions the targets' running task ids with the viewer token": {
			targets:    []landingInfraTarget{fjTarget("alpha", "https://fj", viewer), fjTarget("beta", "https://fj", other)},
			tasks:      map[string][]int64{"o/alpha": {11, 12}, "o/beta": {12, 13}},
			wantSet:    map[int64]bool{11: true, 12: true, 13: true},
			wantTokens: []string{"viewer-token", "viewer-token"},
		},
		"a target with no viewer token file refuses": {
			targets: []landingInfraTarget{{Rig: "alpha", Owner: "o", Repo: "alpha", APIBase: "https://fj"}},
			wantErr: "viewer token file",
		},
		"no watched repository refuses": {
			wantErr: "no watched repository",
		},
		"targets on two Forgejo instances refuse rather than send one token to both": {
			targets: []landingInfraTarget{fjTarget("alpha", "https://fj", viewer), fjTarget("beta", "https://fj-b", viewer)},
			wantErr: "beta: the targets name more than one Forgejo instance",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prober := &fakeProber{tasks: tc.tasks}
			d, _, _ := infraDaemon(t, tc.targets, prober)

			got, err := d.diskMaintenanceSeams().runningTasks(context.Background())

			switch {
			case tc.wantErr != "":
				if err == nil || got != nil {
					t.Fatalf("not refused: set = %v, err = %v", got, err)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("the refusal reads %q, want it to name %q", err, tc.wantErr)
				}
			default:
				if err != nil {
					t.Fatalf("running tasks: %v", err)
				}
				if !maps.Equal(got, tc.wantSet) {
					t.Errorf("set = %v, want %v", got, tc.wantSet)
				}
			}
			if !slices.Equal(prober.taskTokens, tc.wantTokens) {
				t.Errorf("read tokens = %q, want %q", prober.taskTokens, tc.wantTokens)
			}
		})
	}
}
