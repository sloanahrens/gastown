package update

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// liveDigest is a valid sha256 digest of one hex digit repeated 64 times.
func liveDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// liveImage is a gastown image, in a registry, at digest c.
func liveImage(repo, c string) string { return "registry:5000/bot/" + repo + "@" + liveDigest(c) }

// liveList wraps items in a kubectl List document.
func liveList(items ...string) string {
	return `{"kind":"List","items":[` + strings.Join(items, ",") + `]}`
}

// liveObject is one workload named name whose single container runs image, with
// status as its status object.
func liveObject(kind, name, image, status string) string {
	var spec string
	switch kind {
	case "CronJob":
		spec = fmt.Sprintf(`{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"image":%q}]}}}}}`, image)
	case "Pod":
		spec = fmt.Sprintf(`{"containers":[{"image":%q}]}`, image)
	default:
		spec = fmt.Sprintf(`{"template":{"spec":{"containers":[{"image":%q}]}}}`, image)
	}
	return fmt.Sprintf(`{"kind":%q,"metadata":{"name":%q},"spec":%s,"status":%s}`, kind, name, spec, status)
}

func TestPruneLiveDigestsReadsEveryWorkloadKind(t *testing.T) {
	t.Parallel()
	listing := liveList(
		liveObject("Deployment", "daemon", liveImage("gastown-daemon", "a"), "{}"),
		liveObject("CronJob", "reporter", liveImage("gastown-polecat", "b"), "{}"),
		liveObject("Job", "update", liveImage("gastown-bd", "c"), "{}"),
		// A Pod whose only container is an init container still names its digest.
		`{"kind":"Pod","metadata":{"name":"runner"},"spec":{"initContainers":[{"image":"`+liveImage("gastown-daemon", "d")+`"}]}}`,
		// One digest named by two objects reports the first in sorted order,
		// not the first listed: "Deployment/alpha" is listed first but sorts
		// after "CronJob/zeta", so first-seen and sorted order differ.
		liveObject("Deployment", "alpha", liveImage("gastown-daemon", "f"), "{}"),
		liveObject("CronJob", "zeta", liveImage("gastown-daemon", "f"), "{}"),
		// Non-gastown images, tagged or digested, are absent.
		liveObject("Pod", "web", liveImage("nginx", "e"), "{}"),
		liveObject("Pod", "tagged", "registry:5000/bot/nginx:latest", "{}"),
	)
	got, err := PruneLiveDigests([]byte(listing))
	if err != nil {
		t.Fatalf("PruneLiveDigests: %v", err)
	}
	want := map[string]string{
		liveDigest("a"): "Deployment/daemon",
		liveDigest("b"): "CronJob/reporter",
		liveDigest("c"): "Job/update",
		liveDigest("d"): "Pod/runner",
		liveDigest("f"): "CronJob/zeta",
	}
	if !maps.Equal(got, want) {
		t.Errorf("digests = %v, want %v", got, want)
	}
}

func TestPruneLiveDigestsSkipsOnlyFinishedObjects(t *testing.T) {
	t.Parallel()
	listing := liveList(
		liveObject("Deployment", "daemon", liveImage("gastown-daemon", "a"), "{}"),
		liveObject("Job", "completed", liveImage("gastown-daemon", "b"), `{"conditions":[{"type":"Complete","status":"True"}]}`),
		liveObject("Job", "failed", liveImage("gastown-daemon", "c"), `{"conditions":[{"type":"Failed","status":"True"}]}`),
		liveObject("Pod", "succeeded", liveImage("gastown-daemon", "d"), `{"phase":"Succeeded"}`),
		liveObject("Pod", "failed", liveImage("gastown-daemon", "e"), `{"phase":"Failed"}`),
		// A condition at "False" and a running Pod are still live.
		liveObject("Job", "pending", liveImage("gastown-daemon", "f"), `{"conditions":[{"type":"Complete","status":"False"}]}`),
		liveObject("Pod", "running", liveImage("gastown-daemon", "1"), `{"phase":"Running"}`),
	)
	got, err := PruneLiveDigests([]byte(listing))
	if err != nil {
		t.Fatalf("PruneLiveDigests: %v", err)
	}
	want := map[string]string{
		liveDigest("a"): "Deployment/daemon",
		liveDigest("f"): "Job/pending",
		liveDigest("1"): "Pod/running",
	}
	if !maps.Equal(got, want) {
		t.Errorf("digests = %v, want %v", got, want)
	}
}

func TestPruneLiveDigestsRefusals(t *testing.T) {
	t.Parallel()
	dep := liveObject("Deployment", "daemon", liveImage("gastown-daemon", "a"), "{}")
	rows := []struct{ name, list, want string }{
		{"listing does not parse", `{"kind":"List","items":[`, ""},
		{"document does not decode", `[]`, ""},
		{"item does not decode", `{"kind":"List","items":["oops"]}`, ""},
		{"top kind is not List", `{"kind":"Service","items":[` + dep + `]}`, ""},
		{"item kind is not a workload", liveList(`{"kind":"Service","metadata":{"name":"svc"}}`), "svc"},
		{"item has no name", liveList(`{"kind":"Deployment"}`), ""},
		{"listing has no Deployment", liveList(liveObject("Pod", "runner", liveImage("gastown-daemon", "a"), "{}")), ""},
		{"unfinished object has no container", liveList(`{"kind":"Deployment","metadata":{"name":"daemon"}}`), "daemon"},
		{"container has no image", liveList(`{"kind":"Deployment","metadata":{"name":"daemon"},"spec":{"template":{"spec":{"containers":[{}]}}}}`), "daemon"},
		{"gastown image has no digest", liveList(liveObject("Deployment", "daemon", "registry:5000/bot/gastown-daemon:latest", "{}")), "daemon"},
		{"listing names no gastown digest", liveList(liveObject("Deployment", "daemon", liveImage("nginx", "e"), "{}")), ""},
	}
	for _, row := range rows {
		got, err := PruneLiveDigests([]byte(row.list))
		if got != nil {
			t.Errorf("%s: map = %v, want nil", row.name, got)
		}
		if !errors.Is(err, ErrPruneRefused) {
			t.Errorf("%s: err = %v, want ErrPruneRefused", row.name, err)
		}
		if row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
			t.Errorf("%s: err = %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}
