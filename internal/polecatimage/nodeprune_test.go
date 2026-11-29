package polecatimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const nodeEndpoint = "unix:///run/k3s/containerd/containerd.sock"

// nodeRepos are the repositories the fake node holds, five images each.
var nodeRepos = []string{"gastown-polecat", "gastown-daemon", "gastown-bd"}

func imageID(repo string, n int) string { return fmt.Sprintf("%s-%d", repo, n) }

func imageDigest(repo string, n int) string { return fmt.Sprintf("%s@sha256:d%d", repo, n) }

// wouldRemove is the line the dry run prints for image n of repo.
func wouldRemove(repo string, n int) string {
	return fmt.Sprintf("node-prune: would remove %s %s created 2026-11-%02dT00:00:00Z\n", imageID(repo, n), repo, n)
}

// nodeCall is one program call the helper made: the program, its arguments, and the crictl verb in them.
type nodeCall struct {
	name string
	args []string
	verb string
}

// fakeNode is a node of nodeRepos: image n of each repository is created on day n of November 2026,
// tagged <repo>:v<n> and digested <repo>@sha256:d<n>. ps is the reply to `crictl ps`; failImages makes
// the images read fail; failRemove is the image id whose `crictl rmi` fails. run answers the program
// calls and records each one in calls.
type fakeNode struct {
	t          *testing.T
	ps         string
	failImages bool
	failRemove string
	images     []byte
	created    map[string]string
	calls      []nodeCall
}

func newFakeNode(t *testing.T, ps string, failImages bool) *fakeNode {
	t.Helper()
	type image struct {
		ID          string   `json:"id"`
		RepoTags    []string `json:"repoTags"`
		RepoDigests []string `json:"repoDigests"`
	}
	var list struct {
		Images []image `json:"images"`
	}
	created := map[string]string{}
	for _, repo := range nodeRepos {
		for n := 1; n <= 5; n++ {
			id := imageID(repo, n)
			list.Images = append(list.Images, image{
				ID:          id,
				RepoTags:    []string{fmt.Sprintf("%s:v%d", repo, n)},
				RepoDigests: []string{imageDigest(repo, n)},
			})
			created[id] = fmt.Sprintf("2026-11-%02dT00:00:00Z", n)
		}
	}
	images, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("encoding the fake images: %v", err)
	}
	return &fakeNode{t: t, ps: ps, failImages: failImages, images: images, created: created}
}

// run answers one program call from the fake node.
func (n *fakeNode) run(name string, args ...string) ([]byte, error) {
	verb := crictlVerbOf(args)
	n.calls = append(n.calls, nodeCall{name: name, args: args, verb: verb})
	switch verb {
	case "images":
		if n.failImages {
			return nil, errors.New("exit status 1")
		}
		return n.images, nil
	case "inspecti":
		data, err := json.Marshal(map[string]any{
			"info": map[string]any{"imageSpec": map[string]string{"created": n.created[args[len(args)-1]]}},
		})
		if err != nil {
			n.t.Fatalf("encoding the fake inspect reply: %v", err)
		}
		return data, nil
	case "ps":
		return []byte(n.ps), nil
	case "rmi":
		if args[len(args)-1] == n.failRemove {
			return nil, errors.New("exit status 1")
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected crictl verb %q", verb)
}

// crictlVerbOf is the crictl verb in a call's arguments.
func crictlVerbOf(args []string) string {
	for _, a := range args {
		switch a {
		case "images", "inspecti", "ps", "rmi":
			return a
		}
	}
	return ""
}

// removedIDs is the image id of each rmi call, in call order; a dry run makes none.
func (n *fakeNode) removedIDs() []string {
	var ids []string
	for _, c := range n.calls {
		if c.verb == "rmi" {
			ids = append(ids, c.args[len(c.args)-1])
		}
	}
	return ids
}

// removals counts the calls that remove an image.
func (n *fakeNode) removals() int {
	return len(n.removedIDs())
}

// plannedIDs is the image id on each would-remove line of a dry run's output.
func plannedIDs(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "node-prune: would remove "); ok {
			ids = append(ids, strings.Fields(rest)[0])
		}
	}
	return ids
}

// runNodePrune runs the helper against node, the fake, and returns its exit code and output.
func runNodePrune(node *fakeNode, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := nodePruneWith(args, &out, &errOut, node.run)
	return code, out.String(), errOut.String()
}

func TestNodePruneDryRunNamesWhatItWouldRemove(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t, "{}", false)
	code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	var want strings.Builder
	for _, repo := range nodeRepos {
		want.WriteString(wouldRemove(repo, 2))
		want.WriteString(wouldRemove(repo, 1))
	}
	want.WriteString("node-prune: dry run planned 6 images\n")
	if out != want.String() {
		t.Errorf("stdout:\n%s\nwant:\n%s", out, want.String())
	}
	if n := node.removals(); n != 0 {
		t.Errorf("dry run made %d rmi calls, want 0", n)
	}
}

func TestNodePruneDryRunFailedRead(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t, "{}", true)
	code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint)
	if code != 3 {
		t.Errorf("exit %d, want 3", code)
	}
	if out != "" {
		t.Errorf("stdout %q, want nothing: a node that was not read plans nothing", out)
	}
	if !strings.Contains(errOut, "cannot read the node") {
		t.Errorf("stderr %q, want the reason the node could not be read", errOut)
	}
	if n := node.removals(); n != 0 {
		t.Errorf("made %d rmi calls, want 0", n)
	}
}

// TestNodePruneDryRunSpares: a --spare value, an image id or a digest, is in use, so the plan leaves that
// image out. The rows cover a node whose ps reply lists a container, and each way crictl says a node has
// none: JSON null, an empty object, an empty containers list and a containers key that is null.
func TestNodePruneDryRunSpares(t *testing.T) {
	t.Parallel()
	const listed = `{"containers":[{"id":"c1","imageRef":"docker.io/library/busybox@sha256:b1"}]}`
	tests := []struct {
		name  string
		spare string
		ps    string
	}{
		{"id on a node with a container listed", imageID("gastown-daemon", 2), listed},
		{"id on a node with no containers (null)", imageID("gastown-daemon", 2), "null"},
		{"digest on a node with no containers (null)", imageDigest("gastown-daemon", 2), "null"},
		{"id on a node with an empty object", imageID("gastown-daemon", 2), "{}"},
		{"digest on a node with an empty object", imageDigest("gastown-daemon", 2), "{}"},
		{"id on a node with an empty list", imageID("gastown-daemon", 2), `{"containers":[]}`},
		{"id on a node with a containers key that is null", imageID("gastown-daemon", 2), `{"containers":null}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := newFakeNode(t, tc.ps, false)
			code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint, "--spare", tc.spare)
			if code != 0 {
				t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
			}
			var want strings.Builder
			want.WriteString(wouldRemove("gastown-polecat", 2))
			want.WriteString(wouldRemove("gastown-polecat", 1))
			want.WriteString(wouldRemove("gastown-daemon", 1))
			want.WriteString(wouldRemove("gastown-bd", 2))
			want.WriteString(wouldRemove("gastown-bd", 1))
			want.WriteString("node-prune: dry run planned 5 images\n")
			if out != want.String() {
				t.Errorf("stdout:\n%s\nwant:\n%s", out, want.String())
			}
			if n := node.removals(); n != 0 {
				t.Errorf("dry run made %d rmi calls, want 0", n)
			}
		})
	}
}

// TestNodePruneNullReplyWithoutSpareIsPlanned: crictl prints JSON null for a node with no containers, and with
// no --spare that reply is read as no containers, not refused. Keeping all five images of each repository
// (--keep 5) leaves the plan empty: exit 0, a dry-run summary of zero and no would-remove line.
func TestNodePruneNullReplyWithoutSpareIsPlanned(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t, "null", false)
	code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint, "--keep", "5")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	if want := "node-prune: dry run planned 0 images\n"; out != want {
		t.Errorf("stdout %q, want %q", out, want)
	}
	if n := node.removals(); n != 0 {
		t.Errorf("dry run made %d rmi calls, want 0", n)
	}
}

// TestNodePruneRefusesAnUnreadablePsReply: a ps reply that is not one of the forms the plan reads (JSON null,
// an object whose only key is containers, a list or null) cannot say which images a container uses. Read as
// no containers, it would plan removing images in use, so the node is refused with exit 3, the reason on
// stderr and no would-remove line, with or without a --spare.
func TestNodePruneRefusesAnUnreadablePsReply(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ps   string
		args []string
	}{
		{"reply that is not JSON", "not json", nil},
		{"reply that is not JSON with a spare", "not json", []string{"--spare", imageID("gastown-daemon", 2)}},
		{"containers that is not a list", `{"containers":"oops"}`, nil},
		{"reply that is a list, not an object", `[]`, nil},
		{"object with a key the plan does not read", `{"foo":1}`, nil},
		{"two JSON values in one reply", `{}{}`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := newFakeNode(t, tc.ps, false)
			code, out, errOut := runNodePrune(node, append([]string{"--endpoint", nodeEndpoint}, tc.args...)...)
			if code != 3 {
				t.Errorf("exit %d, want 3", code)
			}
			if out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
			if !strings.Contains(errOut, "cannot read the node") || !strings.Contains(errOut, "crictl ps") {
				t.Errorf("stderr %q, want the reason the containers could not be read", errOut)
			}
			if n := node.removals(); n != 0 {
				t.Errorf("made %d rmi calls, want 0", n)
			}
		})
	}
}

// TestNodePruneNamesWhatFollowsThePsReply: bytes after the containers object are refused for what they
// are. A second JSON value is named as more than one, and bytes that are not JSON are named as such, never
// as a second value: they are different defects.
func TestNodePruneNamesWhatFollowsThePsReply(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		ps      string
		want    string
		notWant string
	}{
		{"trailing bytes that are not JSON", `{"containers":[]} not-json`, "not JSON", "more than one JSON value"},
		{"a second JSON value", `{"containers":[]} {}`, "more than one JSON value", "not JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := newFakeNode(t, tc.ps, false)
			code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint)
			if code != 3 {
				t.Fatalf("exit %d, want 3; stderr %q", code, errOut)
			}
			if out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Errorf("stderr %q, want it to say %q", errOut, tc.want)
			}
			if strings.Contains(errOut, tc.notWant) {
				t.Errorf("stderr %q says %q, which is not what the bytes are", errOut, tc.notWant)
			}
			if n := node.removals(); n != 0 {
				t.Errorf("made %d rmi calls, want 0", n)
			}
		})
	}
}

// TestNodePruneRunsCrictlThroughTheProgram: crictl runs through --crictl-bin and its --crictl-arg lead,
// with the CRI socket as --runtime-endpoint, before the call's own arguments.
func TestNodePruneRunsCrictlThroughTheProgram(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t, "{}", false)
	code, _, errOut := runNodePrune(node, "--endpoint", nodeEndpoint, "--crictl-bin", "k3s", "--crictl-arg", "crictl")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	if len(node.calls) == 0 {
		t.Fatal("no program call was made")
	}
	first := node.calls[0]
	if first.name != "k3s" {
		t.Errorf("program %q, want k3s", first.name)
	}
	wantPrefix := "crictl --runtime-endpoint " + nodeEndpoint + " --timeout 120s images"
	if got := strings.Join(first.args, " "); !strings.HasPrefix(got, wantPrefix) {
		t.Errorf("arguments %q, want the prefix %q", got, wantPrefix)
	}
}

// TestNodePruneApplyRemovesThePlan: --apply removes exactly the images the dry run named, in the same
// order, prints one removed line each and the summary, and exits 0.
func TestNodePruneApplyRemovesThePlan(t *testing.T) {
	t.Parallel()
	dry := newFakeNode(t, "{}", false)
	dryCode, dryOut, dryErr := runNodePrune(dry, "--endpoint", nodeEndpoint)
	if dryCode != 0 {
		t.Fatalf("dry run exit %d, want 0; stderr %q", dryCode, dryErr)
	}
	planned := plannedIDs(dryOut)
	if len(planned) == 0 {
		t.Fatal("the dry run planned no images, so there is nothing to apply")
	}

	node := newFakeNode(t, "{}", false)
	code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint, "--apply")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	var want strings.Builder
	for _, id := range planned {
		want.WriteString("node-prune: removed " + id + "\n")
	}
	fmt.Fprintf(&want, "node-prune: applied removed %d failed 0\n", len(planned))
	if out != want.String() {
		t.Errorf("stdout:\n%s\nwant:\n%s", out, want.String())
	}
	if got := node.removedIDs(); !slices.Equal(got, planned) {
		t.Errorf("rmi calls %v, want the dry run's plan %v", got, planned)
	}
}

// TestNodePruneApplyReportsAFailure: one rmi failing does not stop the others. The failed image is named
// on stderr, the summary counts it, and the exit status is 3. The planner lists images in --repos order, so
// the rows run the same plan in the default order and in another; the checks compare sorted lines and ids,
// never the order the planner chose.
func TestNodePruneApplyReportsAFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		repos []string
	}{
		{"default repository order", nodeRepos},
		{"repositories listed in another order", []string{"gastown-bd", "gastown-daemon", "gastown-polecat"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := []string{
				imageID("gastown-polecat", 2), imageID("gastown-polecat", 1),
				imageID("gastown-daemon", 2), imageID("gastown-daemon", 1),
				imageID("gastown-bd", 2), imageID("gastown-bd", 1),
			}
			node := newFakeNode(t, "{}", false)
			node.failRemove = imageID("gastown-daemon", 2)
			code, out, errOut := runNodePrune(node, "--endpoint", nodeEndpoint, "--apply", "--repos", strings.Join(tc.repos, ","))
			if code != 3 {
				t.Errorf("exit %d, want 3", code)
			}
			wantLines := []string{"node-prune: applied removed 5 failed 1"}
			for _, id := range plan {
				if id != node.failRemove {
					wantLines = append(wantLines, "node-prune: removed "+id)
				}
			}
			gotLines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			slices.Sort(gotLines)
			slices.Sort(wantLines)
			if !slices.Equal(gotLines, wantLines) {
				t.Errorf("stdout lines %q, want %q in any order", gotLines, wantLines)
			}
			if !strings.Contains(errOut, "node-prune: cannot remove "+node.failRemove) {
				t.Errorf("stderr %q, want the failed image named", errOut)
			}
			removed := node.removedIDs()
			wantIDs := slices.Clone(plan)
			slices.Sort(removed)
			slices.Sort(wantIDs)
			if !slices.Equal(removed, wantIDs) {
				t.Errorf("rmi calls %v, want every planned image %v in any order", removed, wantIDs)
			}
		})
	}
}

// TestNodePruneRefusesFlagsItDoesNotKnow: -h and --help print the usage and exit 0. A flag the helper does not
// parse, an unknown one or a value it cannot read, exits 3 with the reason on stderr, and no program runs.
func TestNodePruneRefusesFlagsItDoesNotKnow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		want    int
		wantErr string
	}{
		{"-h prints the usage", []string{"-h"}, 0, "Usage of node-prune:"},
		{"--help prints the usage", []string{"--help"}, 0, "Usage of node-prune:"},
		{"unknown flag", []string{"--endpoint", nodeEndpoint, "--bogus"}, 3, "flag provided but not defined: -bogus"},
		{"value that is not a number", []string{"--endpoint", nodeEndpoint, "--keep", "abc"}, 3, "invalid value"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := newFakeNode(t, "{}", false)
			code, _, errOut := runNodePrune(node, tc.args...)
			if code != tc.want {
				t.Errorf("exit %d, want %d; stderr %q", code, tc.want, errOut)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Errorf("stderr %q, want it to contain %q", errOut, tc.wantErr)
			}
			if len(node.calls) != 0 {
				t.Errorf("made %d program calls, want none", len(node.calls))
			}
		})
	}
}

// TestNodePruneUsageRefusals: a usage error the helper checks itself exits 2 before any program runs.
func TestNodePruneUsageRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"no endpoint", []string{"--keep", "3"}, 2},
		{"negative keep", []string{"--endpoint", nodeEndpoint, "--keep", "-1"}, 2},
		{"empty repository", []string{"--endpoint", nodeEndpoint, "--repos", "gastown-polecat,"}, 2},
		{"empty spare", []string{"--endpoint", nodeEndpoint, "--spare", ""}, 2},
		{"spare with a quote", []string{"--endpoint", nodeEndpoint, "--spare", `a"b`}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			node := newFakeNode(t, "{}", false)
			code, _, _ := runNodePrune(node, tc.args...)
			if code != tc.want {
				t.Errorf("exit %d, want %d", code, tc.want)
			}
			if len(node.calls) != 0 {
				t.Errorf("made %d program calls, want none", len(node.calls))
			}
		})
	}
}
