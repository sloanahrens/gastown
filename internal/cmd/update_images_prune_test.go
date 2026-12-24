package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/update"
)

// pruneTestVersion is one package version the fake packages listing serves, in
// the shape the listing answers: no manifest digest.
type pruneTestVersion struct {
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

// pruneTestTag is one tag of an image in the fake listing.
type pruneTestTag struct {
	name   string
	pushed time.Time
}

// pruneTestRegistry is the registry an injected HTTP client answers for. It
// serves the packages listing from tags, and each tag's manifest, and it records
// every request, so a test sees what the command sent. Its digest reads run in
// parallel, so RoundTrip holds mu for the whole answer.
type pruneTestRegistry struct {
	mu      sync.Mutex
	tags    map[string][]pruneTestTag
	status  map[string]int
	methods []string
	paths   []string
	// bytesRefused names image:tag whose manifest the bytes step cannot read: the
	// digest read answers, and every later manifest read of the tag is a 500.
	bytesRefused  map[string]bool
	manifestsSeen map[string]int
	// bodies overrides the manifest bytes a tag answers with, keyed by image:tag.
	bodies map[string][]byte
	// deleteStatus is the status the packages API answers every DELETE with; zero
	// answers 204. deleteStatusByTag overrides it for one image:tag, so a test
	// fails a delete after earlier ones succeeded.
	deleteStatus      int
	deleteStatusByTag map[string]int
	// listingChanged makes the daemon listing report a total two short of what it serves.
	listingChanged bool
	// deletes is the packages API path of every DELETE the fake answered, and
	// deleteCredentials the basic-auth credential each DELETE carried, in order.
	deletes           []string
	deleteCredentials []fakeCredential
}

// RoundTrip answers a packages listing request for the image its q names, a
// manifest read for the tag its path names, and a packages API delete.
func (f *pruneTestRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods = append(f.methods, req.Method)
	f.paths = append(f.paths, req.URL.Path)
	if req.Method == http.MethodDelete {
		f.deletes = append(f.deletes, req.URL.Path)
		var cred fakeCredential
		cred.user, cred.pass, _ = req.BasicAuth()
		f.deleteCredentials = append(f.deleteCredentials, cred)
		status := f.deleteStatus
		if parts := strings.Split(req.URL.Path, "/"); len(parts) == 8 {
			if code := f.deleteStatusByTag[parts[6]+":"+parts[7]]; code != 0 {
				status = code
			}
		}
		if status != 0 {
			return pruneTestResponse(req, status, nil, 0), nil
		}
		return pruneTestResponse(req, http.StatusNoContent, nil, 0), nil
	}
	if parts := strings.Split(req.URL.Path, "/"); len(parts) == 6 && parts[4] == "manifests" {
		return f.manifest(req, parts[3], parts[5]), nil
	}
	image := req.URL.Query().Get("q")
	if code := f.status[image]; code != 0 {
		return pruneTestResponse(req, code, nil, 0), nil
	}
	var items []pruneTestVersion
	if req.URL.Query().Get("page") == "1" {
		for _, t := range f.tags[image] {
			items = append(items, pruneTestVersion{Name: image, Version: t.name, CreatedAt: t.pushed})
		}
	}
	body, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	total := len(f.tags[image])
	if f.listingChanged && image == imagevalues.DaemonImage {
		total -= 2
	}
	return pruneTestResponse(req, http.StatusOK, body, total), nil
}

// manifest answers a manifest read of image at tag with the tag's manifest bytes
// and their digest, as a registry does. A tag the fake does not hold is a 404.
func (f *pruneTestRegistry) manifest(req *http.Request, image, tag string) *http.Response {
	if f.manifestsSeen == nil {
		f.manifestsSeen = map[string]int{}
	}
	key := image + ":" + tag
	f.manifestsSeen[key]++
	for _, t := range f.tags[image] {
		if t.name == tag {
			if f.bytesRefused[key] && f.manifestsSeen[key] > 1 {
				return pruneTestResponse(req, http.StatusInternalServerError, nil, 0)
			}
			body := pruneTestManifest(tag)
			if b, ok := f.bodies[key]; ok {
				body = b
			}
			resp := pruneTestResponse(req, http.StatusOK, body, 0)
			resp.Header.Set("Docker-Content-Digest", pruneTestDigestOf(body))
			return resp
		}
	}
	return pruneTestResponse(req, http.StatusNotFound, nil, 0)
}

// pruneTestResponse answers one request with code, body and the listing total.
func pruneTestResponse(req *http.Request, code int, body []byte, total int) *http.Response {
	h := http.Header{}
	h.Set("X-Total-Count", strconv.Itoa(total))
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(bytes.NewReader(body)), Request: req}
}

// pruneTestLedger is the digest install's record the command reads its pairs
// from.
type pruneTestLedger struct {
	rec update.ImageRecord
	err error
}

// Read returns the record, or the error the test set.
func (l pruneTestLedger) Read() (update.ImageRecord, error) { return l.rec, l.err }

// pruneTestRuns is the job ledger an apply reads its tail from and appends its
// run to: Tail answers the runs or the error the test set, and Append keeps
// each run or returns appendErr.
type pruneTestRuns struct {
	runs      []jobledger.Run
	err       error
	appendErr error
	appended  []jobledger.Run
}

// Tail returns the runs the test set, or its error.
func (l *pruneTestRuns) Tail(string, int) ([]jobledger.Run, error) { return l.runs, l.err }

// Append keeps the run, or returns appendErr.
func (l *pruneTestRuns) Append(run jobledger.Run) error {
	if l.appendErr == nil {
		l.appended = append(l.appended, run)
	}
	return l.appendErr
}

// pruneTestName and pruneTestDigest are the tag name and manifest digest of the
// n-th tag a fixture makes.
func pruneTestName(n int) string { return fmt.Sprintf("%012x", n) }

// pruneTestLayerSize is the compressed size of the one layer each fixture tag
// holds, so a delete of one tag frees one gigabyte.
const pruneTestLayerSize = 1000000000

// pruneTestManifest is the manifest a tag names: one layer of its own, of
// pruneTestLayerSize bytes. pruneTestDigestOf is its digest: the hash of its
// bytes, the form the registry reports and the reader checks.
func pruneTestManifest(tag string) []byte {
	layer := pruneTestDigestOf([]byte("layer " + tag))
	return []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":%q,"size":%d}]}`, layer, pruneTestLayerSize))
}

func pruneTestDigestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func pruneTestDigest(n int) string { return pruneTestDigestOf(pruneTestManifest(pruneTestName(n))) }

// pruneTestRef is the pair ref the record holds for image at digest n.
func pruneTestRef(image string, n int) string {
	return "forgejo.test/" + testUpdateImagesOwner + "/" + image + "@" + pruneTestDigest(n)
}

// pruneTestRecord is a record whose installed and previous pairs name digests no
// listed tag carries.
func pruneTestRecord() update.ImageRecord {
	pair := func(base int) update.ImagePair {
		return update.ImagePair{
			Daemon:  pruneTestRef(imagevalues.DaemonImage, base),
			Polecat: pruneTestRef(imagevalues.PolecatImage, base+1),
			Bd:      pruneTestRef(imagevalues.BdImage, base+2),
			Commit:  testUpdateImagesSHA,
		}
	}
	return update.ImageRecord{Current: pair(900), Previous: pair(910)}
}

// pruneTestPopulated is a registry whose daemon image has 22 tags, one an hour
// apart, and whose bd image has one. The polecat image has no tags.
func pruneTestPopulated() *pruneTestRegistry {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var daemon []pruneTestTag
	for i := 0; i < 22; i++ {
		n := i + 1
		daemon = append(daemon, pruneTestTag{name: pruneTestName(n), pushed: base.Add(time.Duration(i) * time.Hour)})
	}
	return &pruneTestRegistry{tags: map[string][]pruneTestTag{
		imagevalues.DaemonImage: daemon,
		imagevalues.BdImage:     {{name: pruneTestName(100), pushed: base}},
	}}
}

// pruneTestSeams wires the command over reg, with the record, the green refs and
// the planner the production build uses unless a test replaces one.
func pruneTestSeams(reg *pruneTestRegistry) updateImagesSeams {
	return updateImagesSeams{
		FindTownRoot: func() (string, error) { return "town", nil },
		Registry: func(string) (imagevalues.Registry, error) {
			return imagevalues.Registry{Scheme: "https", Host: "forgejo.test", Owner: testUpdateImagesOwner}, nil
		},
		Credentials: func() (string, string, error) { return testUpdateImagesUser, testUpdateImagesToken, nil },
		HTTPClient:  &http.Client{Transport: reg},
		PruneLedger: func(string) update.PruneLedger { return pruneTestLedger{rec: pruneTestRecord()} },
		PruneGreen: func(context.Context, string) (map[string]bool, error) {
			return map[string]bool{pruneTestName(1): true}, nil
		},
		PlanPrune:        update.PlanPrune,
		PruneLive:        func(context.Context) (map[string]string, error) { return nil, nil },
		PruneCredentials: func() (string, string, error) { return testUpdateImagesUser, testUpdateImagesToken, nil },
		PruneJobLedger:   func(string) (updateImagesPruneRuns, error) { return &pruneTestRuns{}, nil },
		Now:              func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) },
	}
}

// pruneTestApplyPopulated is pruneTestPopulated with count daemon tags instead
// of 22, so every tag from 2 to count-20 is a delete candidate, newest first.
func pruneTestApplyPopulated(count int) *pruneTestRegistry {
	reg := pruneTestPopulated()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	daemon := reg.tags[imagevalues.DaemonImage]
	for n := len(daemon) + 1; n <= count; n++ {
		daemon = append(daemon, pruneTestTag{name: pruneTestName(n), pushed: base.Add(time.Duration(n-1) * time.Hour)})
	}
	reg.tags[imagevalues.DaemonImage] = daemon
	return reg
}

// pruneTestCredentialReader is the production registry bot credential reader
// over one token path, so a test drives the file's refusals.
func pruneTestCredentialReader(path string) func() (string, string, error) {
	return roleCredentialReader(func(string) (string, error) { return path, nil }, config.ForgejoRoleRegistry)
}

// pruneTestDeletePath is the packages API path one image's tag delete reaches.
func pruneTestDeletePath(image, tag string) string {
	return "/api/v1/packages/" + testUpdateImagesOwner + "/container/" + image + "/" + tag
}

// pruneTestCandidateNames is the newest-first tags of a 52-tag daemon listing
// the plan deletes, cut to the first n.
func pruneTestCandidateNames(n int) []string {
	var names []string
	for tag := 52 - updateImagesPruneKeepNewest; len(names) < n; tag-- {
		names = append(names, pruneTestName(tag))
	}
	return names
}

// runUpdateImagesPruneCmd runs `gt update images prune` over seams with args and
// returns what it printed to stdout and its error. Stderr is kept apart, so a
// refusal's message is not read as a plan line.
func runUpdateImagesPruneCmd(t *testing.T, seams updateImagesSeams, args ...string) (string, error) {
	t.Helper()
	c := newUpdateImagesCmd(seams)
	var out, errOut bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(append([]string{"prune"}, args...))
	err := c.Execute()
	return out.String(), err
}

// TestUpdateImagesPruneFailsClosedOnAnUnreadableInput: a reader error or a
// planner refusal exits non-zero and prints no line, so nothing is listed for
// deletion.
func TestUpdateImagesPruneFailsClosedOnAnUnreadableInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(s *updateImagesSeams, reg *pruneTestRegistry)
	}{
		{"ledger unreadable", func(s *updateImagesSeams, _ *pruneTestRegistry) {
			s.PruneLedger = func(string) update.PruneLedger { return pruneTestLedger{err: errors.New("record unreadable")} }
		}},
		{"registry listing refused", func(_ *updateImagesSeams, reg *pruneTestRegistry) {
			reg.status = map[string]int{imagevalues.PolecatImage: http.StatusInternalServerError}
		}},
		{"green refs unreadable", func(s *updateImagesSeams, _ *pruneTestRegistry) {
			s.PruneGreen = func(context.Context, string) (map[string]bool, error) {
				return nil, errors.New("branch listing failed")
			}
		}},
		{"planner refuses", func(s *updateImagesSeams, _ *pruneTestRegistry) {
			s.PlanPrune = func(update.PruneInput) (update.PrunePlan, error) {
				return update.PrunePlan{}, fmt.Errorf("%w: test refusal", update.ErrPruneRefused)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := pruneTestPopulated()
			seams := pruneTestSeams(reg)
			tc.setup(&seams, reg)
			out, err := runUpdateImagesPruneCmd(t, seams)
			if err == nil {
				t.Fatal("prune exited zero over an unreadable input")
			}
			if out != "" {
				t.Fatalf("prune printed a plan after a refusal:\n%s", out)
			}
		})
	}
}

// pruneTestFlagSet is one of the four flag sets a cobra command can show: its
// own, the flags local to it, the flags it inherits, and the flags it persists
// to its children.
type pruneTestFlagSet struct {
	kind string
	set  *pflag.FlagSet
}

// pruneTestFlagSets lists every flag set a command can show, so a check looks in
// all of them. LocalFlags and InheritedFlags merge persistent flags into the
// command's flag set on first use; TestMain's presortCommandTree does that merge
// for the whole command tree before any test runs, so parallel callers only read.
func pruneTestFlagSets(c *cobra.Command) []pruneTestFlagSet {
	return []pruneTestFlagSet{
		{"Flags", c.Flags()},
		{"LocalFlags", c.LocalFlags()},
		{"InheritedFlags", c.InheritedFlags()},
		{"PersistentFlags", c.PersistentFlags()},
	}
}

// TestUpdateImagesPruneSendsOnlyReads: with no flag the command makes only GET
// requests to the registry, whatever delete candidates its plan holds, and the
// registered `gt update images prune` chain offers no flag that authorises a
// delete. It walks the chain the package registers, prune up to the root, so a
// deletion flag added as a persistent flag on an ancestor is seen too.
func TestUpdateImagesPruneSendsOnlyReads(t *testing.T) {
	t.Parallel()
	reg := pruneTestApplyPopulated(25)
	seams := pruneTestSeams(reg)
	if _, err := runUpdateImagesPruneCmd(t, seams); err != nil {
		t.Fatalf("prune over readable inputs: %v", err)
	}
	if len(reg.methods) == 0 {
		t.Fatal("prune made no registry read")
	}
	for i, m := range reg.methods {
		if m != http.MethodGet {
			t.Fatalf("request %d is %s %s, want only GET reads", i, m, reg.paths[i])
		}
	}
	if len(reg.deletes) != 0 {
		t.Fatalf("prune without --apply deleted %v", reg.deletes)
	}

	// Resolve the command the user types, not a detached one built for the test,
	// so inherited flags exist on the chain.
	prune, rest, err := rootCmd.Traverse([]string{"update", "images", "prune"})
	if err != nil {
		t.Fatalf("rootCmd.Traverse(update images prune): %v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("rootCmd.Traverse(update images prune) left %v unresolved", rest)
	}
	if prune.Name() != "prune" {
		t.Fatalf("rootCmd.Traverse(update images prune) reached %q, want prune", prune.Name())
	}

	// One row per forbidden name: no command from prune up to the root shows a
	// flag named delete or yes in any of its flag sets, so no ancestor can smuggle
	// a deletion flag past the command's own.
	for _, tc := range []struct{ name string }{
		{"delete"},
		{"yes"},
	} {
		for c := prune; c != nil; c = c.Parent() {
			for _, fs := range pruneTestFlagSets(c) {
				if f := fs.set.Lookup(tc.name); f != nil {
					t.Errorf("%s %s shows --%s; only --apply may authorise a delete", c.CommandPath(), fs.kind, f.Name)
				}
			}
		}
	}

	// --apply is prune's one gated deletion flag, added by gt-67z80k. The overseer
	// decision on gt-jtpvh1 (11-29) made it prune's own local flag rather than a
	// forbidden name, so the test pins it here: present and local on prune, and
	// declared by no ancestor nor inherited or persisted by prune.
	if prune.LocalFlags().Lookup("apply") == nil {
		t.Error("prune local flags do not declare --apply, its gated deletion flag")
	}
	for c := prune.Parent(); c != nil; c = c.Parent() {
		for _, fs := range pruneTestFlagSets(c) {
			if f := fs.set.Lookup("apply"); f != nil {
				t.Errorf("%s %s shows --apply; it must be prune's own local flag", c.CommandPath(), fs.kind)
			}
		}
	}
	if prune.InheritedFlags().Lookup("apply") != nil {
		t.Error("prune inherits --apply; it must be prune's own local flag")
	}
	if prune.PersistentFlags().Lookup("apply") != nil {
		t.Error("prune persists --apply to its children; it must be its own local flag")
	}
}

// The shapes of the plan's lines: a tag line is a keep or delete prefix, then
// the image, tag, digest and a reason this test does not read; a count line is
// one image's counts; the total line sums every image.
var (
	prunePrintedTagLine   = regexp.MustCompile(`^(keep|delete) +(\S+):(\S+) (sha256:[0-9a-f]{64}): .+$`)
	prunePrintedCountLine = regexp.MustCompile(`^(\S+): keep ([0-9]+), delete ([0-9]+)$`)
	prunePrintedTotalLine = regexp.MustCompile(`^total: keep ([0-9]+), delete ([0-9]+); nothing is deleted by this command$`)
)

// TestUpdateImagesPrunePrintsEachImagesKeepAndDeleteLines: the plan prints one
// keep or delete line per entry with its image, tag and digest, then each
// image's counts and the total's. It pins those shapes and counts, not the
// planner's reason wording, so a reworded reason leaves it green.
func TestUpdateImagesPrunePrintsEachImagesKeepAndDeleteLines(t *testing.T) {
	t.Parallel()
	seams := pruneTestSeams(pruneTestPopulated())
	out, err := runUpdateImagesPruneCmd(t, seams)
	if err != nil {
		t.Fatalf("prune over readable inputs: %v", err)
	}

	// The daemon's newest 20 tags are kept by rank; the 21st is kept by its green
	// ref; the oldest, the 22nd, is the one delete candidate. The plan prints
	// them in that order, then the bd image's one kept tag.
	type printedTag struct{ prefix, image, tag, digest string }
	var wantTags []printedTag
	for n := 22; n >= 3; n-- {
		wantTags = append(wantTags, printedTag{"keep", imagevalues.DaemonImage, pruneTestName(n), pruneTestDigest(n)})
	}
	wantTags = append(wantTags,
		printedTag{"keep", imagevalues.DaemonImage, pruneTestName(1), pruneTestDigest(1)},
		printedTag{"delete", imagevalues.DaemonImage, pruneTestName(2), pruneTestDigest(2)},
		printedTag{"keep", imagevalues.BdImage, pruneTestName(100), pruneTestDigest(100)},
	)
	wantCounts := map[string][2]string{
		imagevalues.DaemonImage:  {"21", "1"},
		imagevalues.PolecatImage: {"0", "0"},
		imagevalues.BdImage:      {"1", "0"},
	}

	var gotTags []printedTag
	gotCounts := map[string][2]string{}
	var gotTotal [2]string
	totalSeen := false
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if m := prunePrintedTagLine.FindStringSubmatch(line); m != nil {
			gotTags = append(gotTags, printedTag{prefix: m[1], image: m[2], tag: m[3], digest: m[4]})
			continue
		}
		if strings.HasPrefix(line, "keep ") || strings.HasPrefix(line, "delete ") {
			t.Fatalf("tag line not in the pinned shape (prefix, image:tag, digest, reason): %q", line)
		}
		if m := prunePrintedCountLine.FindStringSubmatch(line); m != nil {
			gotCounts[m[1]] = [2]string{m[2], m[3]}
			continue
		}
		if m := prunePrintedTotalLine.FindStringSubmatch(line); m != nil {
			if totalSeen {
				t.Fatalf("total line printed more than once:\n%s", out)
			}
			totalSeen = true
			gotTotal = [2]string{m[1], m[2]}
		}
	}

	if len(gotTags) != len(wantTags) {
		t.Fatalf("prune printed %d keep and delete lines, want %d:\n%s", len(gotTags), len(wantTags), out)
	}
	for i, want := range wantTags {
		if gotTags[i] != want {
			t.Errorf("line %d = %+v, want %+v", i+1, gotTags[i], want)
		}
	}
	if len(gotCounts) != len(wantCounts) {
		t.Errorf("prune printed counts for %d images, want %d: %v", len(gotCounts), len(wantCounts), gotCounts)
	}
	for image, want := range wantCounts {
		got, ok := gotCounts[image]
		if !ok {
			t.Errorf("no count line for %s", image)
			continue
		}
		if got != want {
			t.Errorf("%s counts = keep %s, delete %s; want keep %s, delete %s", image, got[0], got[1], want[0], want[1])
		}
	}
	if !totalSeen {
		t.Fatal("no total line")
	}
	if gotTotal != [2]string{"22", "1"} {
		t.Errorf("total = keep %s, delete %s; want keep 22, delete 1", gotTotal[0], gotTotal[1])
	}
}

// TestUpdateImagesPruneUnreadableManifestLeavesFigureOut: a tag whose manifest
// cannot be read is named in a bytes unknown line in place of its image's
// figure. The command still exits zero, and its keep and delete lines are those
// of a run that reads every manifest.
func TestUpdateImagesPruneUnreadableManifestLeavesFigureOut(t *testing.T) {
	t.Parallel()
	clean, err := runUpdateImagesPruneCmd(t, pruneTestSeams(pruneTestPopulated()))
	if err != nil {
		t.Fatalf("prune over readable inputs: %v", err)
	}

	reg := pruneTestPopulated()
	reg.bytesRefused = map[string]bool{imagevalues.DaemonImage + ":" + pruneTestName(2): true}
	out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg))
	if err != nil {
		t.Fatalf("prune with an unreadable manifest exited non-zero: %v", err)
	}
	unknown := "bytes unknown: " + imagevalues.DaemonImage + ":" + pruneTestName(2) + "\n"
	if !strings.Contains(out, unknown) {
		t.Fatalf("prune output has no %q line:\n%s", unknown, out)
	}
	if strings.Contains(out, imagevalues.DaemonImage+": would free") {
		t.Fatalf("daemon's figure printed over an unreadable manifest:\n%s", out)
	}
	if got, want := pruneListLines(out), pruneListLines(clean); got != want {
		t.Fatalf("tag lists changed by an unreadable manifest:\n%s\nwant:\n%s", got, want)
	}
}

// TestUpdateImagesPruneKeptUnreadableNamedOnce: an unreadable kept tag leaves
// every image's figure out, and its bytes unknown line is printed once, after
// the last image's counts, however many images the output names.
func TestUpdateImagesPruneKeptUnreadableNamedOnce(t *testing.T) {
	t.Parallel()
	kept := imagevalues.DaemonImage + ":" + pruneTestName(22)
	reg := pruneTestPopulated()
	reg.bytesRefused = map[string]bool{kept: true}
	out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg))
	if err != nil {
		t.Fatalf("prune with an unreadable kept tag exited non-zero: %v", err)
	}
	line := "bytes unknown: " + kept + "\n"
	if n := strings.Count(out, line); n != 1 {
		t.Fatalf("%q appears %d times, want once:\n%s", line, n, out)
	}
	for _, image := range []string{imagevalues.DaemonImage, imagevalues.PolecatImage, imagevalues.BdImage} {
		if !strings.Contains(out, image+": figure left out\n") {
			t.Fatalf("prune output has no figure-left-out line for %s:\n%s", image, out)
		}
	}
	if strings.Contains(out, ": would free") {
		t.Fatalf("a figure printed over an unreadable kept tag:\n%s", out)
	}
	if strings.Index(out, line) < strings.Index(out, imagevalues.BdImage+": keep ") {
		t.Fatalf("kept unknown line printed before the last image's counts:\n%s", out)
	}
}

// TestUpdateImagesPruneRefusedSumPrintsItsReason: a layer with no size cannot be
// summed, so its image's figure prints the refusal's reason in place of the
// figure. The command still exits zero and its tag lists are those of a clean run.
func TestUpdateImagesPruneRefusedSumPrintsItsReason(t *testing.T) {
	t.Parallel()
	clean, err := runUpdateImagesPruneCmd(t, pruneTestSeams(pruneTestPopulated()))
	if err != nil {
		t.Fatalf("prune over readable inputs: %v", err)
	}
	cases := []struct {
		name string
		tag  string
		body []byte
	}{
		{"layer with no size", pruneTestName(2), []byte(`{"layers":[{"digest":"` + pruneTestDigestOf([]byte("unsized")) + `"}]}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestPopulated()
			reg.bodies = map[string][]byte{imagevalues.DaemonImage + ":" + tc.tag: tc.body}
			out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg))
			if err != nil {
				t.Fatalf("prune exited non-zero: %v", err)
			}
			if !strings.Contains(out, imagevalues.DaemonImage+": bytes unknown: ") || !strings.Contains(out, "no known size") {
				t.Fatalf("prune output has no bytes unknown line with the reason:\n%s", out)
			}
			if strings.Contains(out, imagevalues.DaemonImage+": would free") {
				t.Fatalf("daemon's figure printed over a refused sum:\n%s", out)
			}
			// The overridden tag serves another manifest, so its digest differs; the
			// lists must still name the same tags for the same reasons.
			if got, want := pruneDigestRe.ReplaceAllString(pruneListLines(out), ""), pruneDigestRe.ReplaceAllString(pruneListLines(clean), ""); got != want {
				t.Fatalf("tag lists changed by a refused sum:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestUpdateImagesPruneBytesCredentialFailurePrintsNothing: a viewer credential
// that reads for the listing but not for the bytes step stops the command with
// an error and prints no line.
func TestUpdateImagesPruneBytesCredentialFailurePrintsNothing(t *testing.T) {
	t.Parallel()
	seams := pruneTestSeams(pruneTestPopulated())
	reads := 0
	seams.Credentials = func() (string, string, error) {
		reads++
		if reads > 1 {
			return "", "", errors.New("no token file")
		}
		return testUpdateImagesUser, testUpdateImagesToken, nil
	}
	out, err := runUpdateImagesPruneCmd(t, seams)
	if err == nil {
		t.Fatal("prune exited zero with the bytes step's credential unreadable")
	}
	if out != "" {
		t.Fatalf("prune printed a plan after the bytes step failed:\n%s", out)
	}
}

// pruneDigestRe matches one sha256 digest in a plan line.
var pruneDigestRe = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

// pruneListLines is the keep and delete lines of out, one per tag, in order.
func pruneListLines(out string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(line, "keep ") || strings.HasPrefix(line, "delete ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// TestUpdateImagesPruneDigestWired holds that the plan reads each listed tag's
// digest from the registry: every tag gets a manifest read, and each plan entry
// carries the digest the registry holds for its tag. A reader built without the
// digest read would refuse the plan instead.
func TestUpdateImagesPruneDigestWired(t *testing.T) {
	t.Parallel()
	reg := pruneTestPopulated()
	plan, _, err := planUpdateImagesPrune(context.Background(), pruneTestSeams(reg), nil)
	if err != nil {
		t.Fatalf("planUpdateImagesPrune() error = %v", err)
	}
	var manifests int
	for _, p := range reg.paths {
		if strings.Contains(p, "/manifests/") {
			manifests++
		}
	}
	// The fixture lists 22 daemon tags and 1 bd tag, so 23 manifest reads.
	if manifests != 23 {
		t.Errorf("manifest reads = %d, want one per listed tag (23)", manifests)
	}
	want := map[string]string{pruneTestName(100): pruneTestDigest(100)}
	for n := 1; n <= 22; n++ {
		want[pruneTestName(n)] = pruneTestDigest(n)
	}
	entries := append(plan.Keep, plan.Delete...)
	if len(entries) != 23 {
		t.Fatalf("plan holds %d entries, want 23", len(entries))
	}
	for _, e := range entries {
		if e.Digest != want[e.Tag] {
			t.Errorf("%s:%s planned with digest %s, want the registry's %s", e.Image, e.Tag, e.Digest, want[e.Tag])
		}
	}
}

// TestUpdateImagesPruneRefusesAnUnwiredSeam: a prune with any seam unwired
// refuses before it reads anything, so it never prints a plan over a read it
// did not make.
func TestUpdateImagesPruneRefusesAnUnwiredSeam(t *testing.T) {
	t.Parallel()
	if err := validateUpdateImagesPruneSeams(productionUpdateImagesSeams()); err != nil {
		t.Fatalf("the production seams are not fully wired: %v", err)
	}
	cases := []struct {
		name  string
		unset func(s *updateImagesSeams)
	}{
		{"town lookup", func(s *updateImagesSeams) { s.FindTownRoot = nil }},
		{"registry", func(s *updateImagesSeams) { s.Registry = nil }},
		{"credentials", func(s *updateImagesSeams) { s.Credentials = nil }},
		{"HTTP client", func(s *updateImagesSeams) { s.HTTPClient = nil }},
		{"digest install record", func(s *updateImagesSeams) { s.PruneLedger = nil }},
		{"green refs reader", func(s *updateImagesSeams) { s.PruneGreen = nil }},
		{"retention planner", func(s *updateImagesSeams) { s.PlanPrune = nil }},
		{"live workload reader", func(s *updateImagesSeams) { s.PruneLive = nil }},
		{"registry bot credential", func(s *updateImagesSeams) { s.PruneCredentials = nil }},
		{"job ledger", func(s *updateImagesSeams) { s.PruneJobLedger = nil }},
		{"clock", func(s *updateImagesSeams) { s.Now = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := pruneTestPopulated()
			seams := pruneTestSeams(reg)
			tc.unset(&seams)
			out, err := runUpdateImagesPruneCmd(t, seams)
			if err == nil {
				t.Fatal("prune exited zero with a seam unwired")
			}
			if out != "" || len(reg.methods) != 0 {
				t.Fatalf("prune read or printed with a seam unwired: %d requests, output %q", len(reg.methods), out)
			}
		})
	}
}

// TestUpdateImagesPruneKeepsLiveWorkloadDigests: a tag whose digest a live
// workload of the gt namespace names is kept with the workload's Kind/name as
// its reason, and an apply deletes the other candidates while leaving that tag
// alone.
func TestUpdateImagesPruneKeepsLiveWorkloadDigests(t *testing.T) {
	t.Parallel()
	const liveKind = "Deployment/trackerd"
	t.Run("the dry run keeps the live digest", func(t *testing.T) {
		t.Parallel()
		seams := pruneTestSeams(pruneTestPopulated())
		seams.PruneLive = func(context.Context) (map[string]string, error) {
			return map[string]string{pruneTestDigest(2): liveKind}, nil
		}
		out, err := runUpdateImagesPruneCmd(t, seams)
		if err != nil {
			t.Fatalf("prune over a live read: %v", err)
		}
		// Tag 2 is the oldest but one and the fixture's only delete candidate; a
		// live workload naming its digest moves it to the keep list.
		want := fmt.Sprintf(" %s:%s %s: run by %s\n", imagevalues.DaemonImage, pruneTestName(2), pruneTestDigest(2), liveKind)
		if !strings.Contains(out, want) {
			t.Fatalf("prune output has no %q line:\n%s", strings.TrimSpace(want), out)
		}
		if strings.Contains(out, "delete "+imagevalues.DaemonImage+":"+pruneTestName(2)+" ") {
			t.Fatalf("prune printed a delete line for the live tag:\n%s", out)
		}
	})
	t.Run("an apply deletes the other candidates", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestApplyPopulated(25)
		seams := pruneTestSeams(reg)
		seams.PruneLive = func(context.Context) (map[string]string, error) {
			return map[string]string{pruneTestDigest(3): liveKind}, nil
		}
		if _, err := runUpdateImagesPruneCmd(t, seams, "--apply", "--max", "3"); err != nil {
			t.Fatalf("prune --apply over a live read: %v", err)
		}
		// Tag 3, which the cap would otherwise reach, is kept by its live workload.
		wantDeletes := []string{
			pruneTestDeletePath(imagevalues.DaemonImage, pruneTestName(5)),
			pruneTestDeletePath(imagevalues.DaemonImage, pruneTestName(4)),
			pruneTestDeletePath(imagevalues.DaemonImage, pruneTestName(2)),
		}
		if !slices.Equal(reg.deletes, wantDeletes) {
			t.Fatalf("deletes = %v, want %v", reg.deletes, wantDeletes)
		}
	})
}

// TestUpdateImagesPruneRefusesWhenLiveWorkloadsCannotBeRead: a live read that
// fails ends the plan, so a dry run prints no keep or delete line and an apply
// prints no deleted line and sends no DELETE.
func TestUpdateImagesPruneRefusesWhenLiveWorkloadsCannotBeRead(t *testing.T) {
	t.Parallel()
	liveErr := errors.New("kubectl: the API server is unreachable")
	cases := []struct {
		name string
		args []string
	}{
		{"dry run", nil},
		{"apply", []string{"--apply"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			seams := pruneTestSeams(reg)
			seams.PruneLive = func(context.Context) (map[string]string, error) {
				return nil, liveErr
			}
			out, err := runUpdateImagesPruneCmd(t, seams, tc.args...)
			if err == nil {
				t.Fatal("prune exited zero over an unreadable live workload set")
			}
			if !strings.Contains(err.Error(), liveErr.Error()) {
				t.Fatalf("prune error = %v, want it to carry the live read's error", err)
			}
			if out != "" {
				t.Fatalf("prune printed a plan over an unreadable live workload set:\n%s", out)
			}
			if len(reg.deletes) != 0 {
				t.Fatalf("prune --apply deleted %v over an unreadable live workload set", reg.deletes)
			}
		})
	}
}

// TestUpdateImagesPruneRefusesAnUnreadableTownOrRegistry: a town the command
// cannot find, or a registry it cannot address, refuses before any read.
func TestUpdateImagesPruneRefusesAnUnreadableTownOrRegistry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(s *updateImagesSeams)
	}{
		{"town root not found", func(s *updateImagesSeams) {
			s.FindTownRoot = func() (string, error) { return "", errors.New("no town here") }
		}},
		{"registry not resolved", func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{}, errors.New("no registry rig")
			}
		}},
		{"registry owner unusable", func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{Scheme: "https", Host: "forgejo.test", Owner: "Bad Owner"}, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := pruneTestPopulated()
			seams := pruneTestSeams(reg)
			tc.setup(&seams)
			out, err := runUpdateImagesPruneCmd(t, seams)
			if err == nil {
				t.Fatal("prune exited zero over an unreadable town or registry")
			}
			if out != "" || len(reg.methods) != 0 {
				t.Fatalf("prune read or printed over an unreadable town or registry: %d requests, output %q", len(reg.methods), out)
			}
		})
	}
}

// TestUpdateImagesPruneGreenRefsRefuseAnUnreadableRemote: a remote the green
// refs cannot be read from, or a viewer token that is not readable, refuses
// with no set of refs, since a set missing its refs would let a green image be
// listed for delete.
func TestUpdateImagesPruneGreenRefsRefuseAnUnreadableRemote(t *testing.T) {
	t.Parallel()
	absentToken := filepath.Join(t.TempDir(), "viewer-token")
	cases := []struct {
		name   string
		remote string
	}{
		{"remote is not a URL", "https://forgejo.test/\x7f/gastown"},
		{"remote has no scheme and host", ""},
		{"remote names no repository", "https://forgejo.test/onlyone"},
		{"viewer token unreadable", "https://forgejo.test/town/gastown.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refs, err := pruneGreenRefs(context.Background(), "gastown", tc.remote, absentToken)
			if err == nil {
				t.Fatal("green refs read from an unreadable remote or token")
			}
			if refs != nil {
				t.Fatalf("green refs returned with an error: %v", refs)
			}
		})
	}
}

// TestUpdateImagesPruneGreenRefsNeedAnImageRig: a town that names no image rig
// has no repository to read green refs from, and the read refuses.
func TestUpdateImagesPruneGreenRefsNeedAnImageRig(t *testing.T) {
	t.Parallel()
	refs, err := productionPruneGreen(context.Background(), t.TempDir())
	if err == nil {
		t.Fatal("green refs read from a town with no image rig")
	}
	if refs != nil {
		t.Fatalf("green refs returned with an error: %v", refs)
	}
}

// TestUpdateImagesPruneApplyRefusesBeforeAnyDelete: a missing registry bot
// credential file names the file and sends no request at all; a refused plan
// ends the run before any delete, and a negative --max refuses before any read.
func TestUpdateImagesPruneApplyRefusesBeforeAnyDelete(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "forgejo-registry.env")
	cases := []struct {
		name           string
		args           []string
		setup          func(s *updateImagesSeams)
		wantFile       string
		wantNoRequests bool
	}{
		{"credential file missing", []string{"--apply"}, func(s *updateImagesSeams) {
			s.PruneCredentials = pruneTestCredentialReader(path)
		}, path, true},
		{"plan refused", []string{"--apply"}, func(s *updateImagesSeams) {
			s.PlanPrune = func(update.PruneInput) (update.PrunePlan, error) {
				return update.PrunePlan{}, fmt.Errorf("%w: test refusal", update.ErrPruneRefused)
			}
		}, "", false},
		{"negative max", []string{"--apply", "--max=-1"}, nil, "", true},
		{"seam unwired", []string{"--apply"}, func(s *updateImagesSeams) { s.PruneCredentials = nil }, "", false},
		{"town root unreadable", []string{"--apply"}, func(s *updateImagesSeams) {
			s.FindTownRoot = func() (string, error) { return "", errors.New("no town here") }
		}, "", false},
		{"registry not resolved", []string{"--apply"}, func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{}, errors.New("no registry rig")
			}
		}, "", false},
		{"registry owner unusable", []string{"--apply"}, func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{Scheme: "https", Host: "forgejo.test", Owner: "Bad Owner"}, nil
			}
		}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			seams := pruneTestSeams(reg)
			if tc.setup != nil {
				tc.setup(&seams)
			}
			out, err := runUpdateImagesPruneCmd(t, seams, tc.args...)
			if err == nil {
				t.Fatal("prune --apply exited zero over a refusal")
			}
			if out != "" {
				t.Fatalf("prune --apply printed output over a refusal:\n%s", out)
			}
			if len(reg.deletes) != 0 {
				t.Fatalf("prune --apply deleted %v over a refusal", reg.deletes)
			}
			if tc.wantFile != "" && !strings.Contains(err.Error(), tc.wantFile) {
				t.Fatalf("refusal does not name the credential file %s: %v", tc.wantFile, err)
			}
			if tc.wantNoRequests && len(reg.methods) != 0 {
				t.Fatalf("refusal made %d registry requests before it refused: %v", len(reg.methods), reg.methods)
			}
		})
	}
}

// TestUpdateImagesPruneApplyRefusesAnUnreadableLedger: an apply whose job ledger
// cannot be opened or read refuses before the credential and before any
// registry request, and the refusal names the ledger. The credential reader
// fails, so a credential read ahead of the ledger would name the credential.
func TestUpdateImagesPruneApplyRefusesAnUnreadableLedger(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(s *updateImagesSeams)
	}{
		{"ledger cannot be opened", func(s *updateImagesSeams) {
			s.PruneJobLedger = func(string) (updateImagesPruneRuns, error) {
				return nil, errors.New("ledger unopenable")
			}
		}},
		{"ledger cannot be read", func(s *updateImagesSeams) {
			s.PruneJobLedger = func(string) (updateImagesPruneRuns, error) {
				return &pruneTestRuns{err: errors.New("ledger unreadable")}, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			seams := pruneTestSeams(reg)
			seams.PruneCredentials = func() (string, string, error) {
				return "", "", errors.New("credential read first")
			}
			tc.setup(&seams)
			out, err := runUpdateImagesPruneCmd(t, seams, "--apply")
			if err == nil || !strings.Contains(err.Error(), "job ledger") {
				t.Fatalf("prune --apply refusal does not name the job ledger: %v", err)
			}
			if out != "" {
				t.Fatalf("prune --apply printed output over a refusal:\n%s", out)
			}
			if len(reg.methods) != 0 {
				t.Fatalf("prune --apply made %d registry requests before the ledger refused: %v", len(reg.methods), reg.methods)
			}
		})
	}
}

// TestUpdateImagesPrunePlanReadsNoLedger: a plan without --apply reads no job
// ledger, so a ledger that cannot be read does not stop the plan.
func TestUpdateImagesPrunePlanReadsNoLedger(t *testing.T) {
	t.Parallel()
	reg := pruneTestPopulated()
	seams := pruneTestSeams(reg)
	seams.PruneJobLedger = func(string) (updateImagesPruneRuns, error) {
		return &pruneTestRuns{err: errors.New("ledger unreadable")}, nil
	}
	out, err := runUpdateImagesPruneCmd(t, seams)
	if err != nil {
		t.Fatalf("plan refused over a ledger it never reads: %v", err)
	}
	if out == "" {
		t.Fatal("plan printed no lines")
	}
}

// TestUpdateImagesPruneApplyDeletesAtMostMax: --apply deletes at most --max
// candidates (the default 30 with no flag), newest first, one line per deleted
// tag and then the counts of deleted and skipped tags.
func TestUpdateImagesPruneApplyDeletesAtMostMax(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		count int
		args  []string
		tags  []string
	}{
		{"capped at 2 of 4", 25, []string{"--max", "2"}, []string{pruneTestName(5), pruneTestName(4)}},
		{"default 30 of 31", 52, nil, pruneTestCandidateNames(30)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(tc.count)
			out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), append([]string{"--apply"}, tc.args...)...)
			if err != nil {
				t.Fatalf("prune --apply: %v\n%s", err, out)
			}
			var wantDeletes []string
			var want strings.Builder
			for _, tag := range tc.tags {
				wantDeletes = append(wantDeletes, pruneTestDeletePath(imagevalues.DaemonImage, tag))
				fmt.Fprintf(&want, "deleted %s:%s\n", imagevalues.DaemonImage, tag)
			}
			fmt.Fprintf(&want, "deleted %d, skipped 0 (deleted tags, not freed bytes)\n", len(tc.tags))
			if !slices.Equal(reg.deletes, wantDeletes) {
				t.Fatalf("deletes = %v, want %v", reg.deletes, wantDeletes)
			}
			if out != want.String() {
				t.Fatalf("prune --apply output:\n%s\nwant:\n%s", out, want.String())
			}
		})
	}
}

// TestUpdateImagesPruneApplySkipsAndFailuresExitNonZero: a candidate the
// re-check protects is named and skipped with no delete, and a refused delete
// stops the run at once; each exits non-zero.
func TestUpdateImagesPruneApplySkipsAndFailuresExitNonZero(t *testing.T) {
	t.Parallel()
	t.Run("re-check protects every candidate", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestApplyPopulated(25)
		seams := pruneTestSeams(reg)
		reads := 0
		seams.PruneGreen = func(context.Context, string) (map[string]bool, error) {
			reads++
			green := map[string]bool{pruneTestName(1): true}
			if reads > 1 {
				// A green ref appears for every candidate after the plan was made.
				for n := 2; n <= 5; n++ {
					green[pruneTestName(n)] = true
				}
			}
			return green, nil
		}
		out, err := runUpdateImagesPruneCmd(t, seams, "--apply")
		if err == nil {
			t.Fatal("prune --apply exited zero with every delete skipped by the re-check")
		}
		if len(reg.deletes) != 0 {
			t.Fatalf("prune --apply deleted %v after the re-check protected every tag", reg.deletes)
		}
		// One line per candidate, newest first, each naming its tag and a reason,
		// then the counts. The reason's wording is the update package's, so the
		// test holds that a reason is there rather than its text.
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(lines) != 5 {
			t.Fatalf("prune --apply printed %d lines, want 4 skip lines and the counts:\n%s", len(lines), out)
		}
		for i, n := range []int{5, 4, 3, 2} {
			prefix := fmt.Sprintf("skipped %s:%s: ", imagevalues.DaemonImage, pruneTestName(n))
			if !strings.HasPrefix(lines[i], prefix) {
				t.Fatalf("line %d = %q, want the skip of %s:%s", i, lines[i], imagevalues.DaemonImage, pruneTestName(n))
			}
			if strings.TrimSpace(strings.TrimPrefix(lines[i], prefix)) == "" {
				t.Fatalf("line %d = %q, want the re-check's reason", i, lines[i])
			}
		}
		if want := "deleted 0, skipped 4 (deleted tags, not freed bytes)"; lines[4] != want {
			t.Fatalf("counts line = %q, want %q", lines[4], want)
		}
	})
	t.Run("delete refused", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestApplyPopulated(25)
		reg.deleteStatus = http.StatusInternalServerError
		out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), "--apply", "--max", "3")
		if err == nil {
			t.Fatal("prune --apply exited zero after a refused delete")
		}
		if len(reg.deletes) != 1 {
			t.Fatalf("the run sent %d deletes after a refused one, want one with no retry", len(reg.deletes))
		}
		if !strings.Contains(out, "deleted 0, skipped 0 (deleted tags, not freed bytes)\n") {
			t.Fatalf("prune --apply printed no counts over a refused delete:\n%s", out)
		}
	})
}

// TestUpdateImagesPruneApplyFailedDeleteKeepsTheProgress: a delete that fails
// after earlier progress still prints the deleted line, the skipped line and the
// counts, exits non-zero, and stops without trying the remaining candidates.
func TestUpdateImagesPruneApplyFailedDeleteKeepsTheProgress(t *testing.T) {
	t.Parallel()
	failed := pruneTestName(3)
	reg := pruneTestApplyPopulated(25)
	reg.deleteStatusByTag = map[string]int{imagevalues.DaemonImage + ":" + failed: http.StatusInternalServerError}
	seams := pruneTestSeams(reg)
	reads := 0
	seams.PruneGreen = func(context.Context, string) (map[string]bool, error) {
		reads++
		green := map[string]bool{pruneTestName(1): true}
		if reads > 1 {
			// The second candidate is protected after the plan was made.
			green[pruneTestName(4)] = true
		}
		return green, nil
	}
	out, err := runUpdateImagesPruneCmd(t, seams, "--apply")
	if err == nil {
		t.Fatal("prune --apply exited zero after a failed delete")
	}
	wantDeletes := []string{
		pruneTestDeletePath(imagevalues.DaemonImage, pruneTestName(5)),
		pruneTestDeletePath(imagevalues.DaemonImage, failed),
	}
	if !slices.Equal(reg.deletes, wantDeletes) {
		t.Fatalf("deletes = %v, want %v (the failed delete once, no retry, nothing after it)", reg.deletes, wantDeletes)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("prune --apply printed %d lines, want the deleted line, the skipped line and the counts:\n%s", len(lines), out)
	}
	if want := "deleted " + imagevalues.DaemonImage + ":" + pruneTestName(5); lines[0] != want {
		t.Fatalf("first line = %q, want %q", lines[0], want)
	}
	prefix := "skipped " + imagevalues.DaemonImage + ":" + pruneTestName(4) + ": "
	if !strings.HasPrefix(lines[1], prefix) || strings.TrimSpace(strings.TrimPrefix(lines[1], prefix)) == "" {
		t.Fatalf("second line = %q, want a reason after %q", lines[1], prefix)
	}
	if want := "deleted 1, skipped 1 (deleted tags, not freed bytes)"; lines[2] != want {
		t.Fatalf("counts line = %q, want %q", lines[2], want)
	}
}

// TestUpdateImagesPruneApplyRecordsItsRun: every apply that reaches the deletes
// appends one run, ok when nothing was skipped or refused and failed after a
// refused delete, which keeps the last ok run's due. A plan appends none, and an
// append that fails after the deletes exits non-zero, keeping an apply error.
func TestUpdateImagesPruneApplyRecordsItsRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	goodDue := now.Add(-2 * time.Hour)
	lastGood := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, NextDue: &goodDue}
	cases := []struct {
		name      string
		args      []string
		runs      []jobledger.Run
		deleteTag string
		appendErr error
		wantKept  int
		wantOK    bool
		wantDue   time.Time
		deleted   int64
		wantErr   string
	}{
		{"a clean apply appends one ok run", []string{"--apply"}, nil, "", nil, 1, true, now.Add(updateImagesPrunePeriod + updateImagesPruneDueSlack), 4, ""},
		{"--if-older-than sets the ok run's due", []string{"--apply", "--if-older-than=2h"}, nil, "", nil, 1, true, now.Add(2*time.Hour + updateImagesPruneDueSlack), 4, ""},
		{"a failed delete appends a failed run with the last ok due", []string{"--apply"}, []jobledger.Run{lastGood}, pruneTestName(4), nil, 1, false, goodDue, 1, "delete " + imagevalues.DaemonImage},
		{"a plan records none", nil, nil, "", nil, 0, false, time.Time{}, 0, ""},
		{"an append that fails exits non-zero", []string{"--apply"}, nil, "", errors.New("ledger unwritable"), 0, false, time.Time{}, 4, "recording the run in the job ledger"},
		{"an append that fails keeps the delete error", []string{"--apply"}, nil, pruneTestName(4), errors.New("ledger unwritable"), 0, false, time.Time{}, 1, "delete " + imagevalues.DaemonImage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			if tc.deleteTag != "" {
				reg.deleteStatusByTag = map[string]int{imagevalues.DaemonImage + ":" + tc.deleteTag: http.StatusInternalServerError}
			}
			ledger := &pruneTestRuns{runs: tc.runs, appendErr: tc.appendErr}
			seams := pruneTestSeams(reg)
			seams.PruneJobLedger = func(string) (updateImagesPruneRuns, error) { return ledger, nil }
			seams.Now = func() time.Time { return now }
			_, err := runUpdateImagesPruneCmd(t, seams, tc.args...)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("prune exited non-zero: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("prune error = %v, want it to name %q", err, tc.wantErr)
			}
			if tc.args != nil && len(reg.deletes) == 0 {
				t.Fatal("an apply that appends its run sent no delete")
			}
			if len(ledger.appended) != tc.wantKept {
				t.Fatalf("kept %d runs, want %d", len(ledger.appended), tc.wantKept)
			}
			if tc.wantKept != 1 {
				return
			}
			run := ledger.appended[0]
			if (run.Outcome == updateImagesPruneOutcomeOK) != tc.wantOK {
				t.Errorf("outcome = %q, want ok %v", run.Outcome, tc.wantOK)
			}
			if run.NextDue == nil || !run.NextDue.Equal(tc.wantDue) {
				t.Errorf("next due = %v, want %v", run.NextDue, tc.wantDue)
			}
			if run.Stats["deleted"] != tc.deleted {
				t.Errorf("deleted stat = %d, want %d", run.Stats["deleted"], tc.deleted)
			}
		})
	}
}

// pruneTestTokenFile writes a registry credential file holding user and token
// under a fresh temporary directory, at mode, and returns its path.
func pruneTestTokenFile(t *testing.T, user, token string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "forgejo-registry.env")
	body := fmt.Sprintf("FORGEJO_USER=%s\nFORGEJO_TOKEN=%s\n", user, token)
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("writing the credential file: %v", err)
	}
	// WriteFile's mode is masked by the umask, so set it again to hold the
	// table's mode whatever the host's umask is.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("setting the credential file's mode: %v", err)
	}
	return path
}

// TestUpdateImagesPruneApplyTokenFile: --registry-token-file makes --apply carry
// that file's credential on every delete, and a file that is absent or not
// private refuses before any request, naming the file and never a value.
func TestUpdateImagesPruneApplyTokenFile(t *testing.T) {
	t.Parallel()
	const (
		fileUser  = "file-registry-bot"
		fileToken = "file-token-7c1d2e"
	)
	t.Run("the deletes carry the file's credential", func(t *testing.T) {
		t.Parallel()
		path := pruneTestTokenFile(t, fileUser, fileToken, 0o600)
		reg := pruneTestApplyPopulated(25)
		out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), "--apply", "--max", "2", "--registry-token-file", path)
		if err != nil {
			t.Fatalf("prune --apply --registry-token-file: %v\n%s", err, out)
		}
		// The seams' own credential reader answers with the fixture's viewer
		// credential, so a delete that carries the file's proves the flag wins.
		if len(reg.deletes) != 2 || len(reg.deleteCredentials) != 2 {
			t.Fatalf("deletes = %v with credentials %v, want the two capped candidates", reg.deletes, reg.deleteCredentials)
		}
		for i, got := range reg.deleteCredentials {
			if got.user != fileUser || got.pass != fileToken {
				t.Fatalf("delete %d carried %q/%q, want the token file's login and token", i, got.user, got.pass)
			}
		}
	})
	cases := []struct {
		name string
		path func(t *testing.T) string
		// wantValue is a value the file holds that the refusal must not name.
		wantValue string
	}{
		{"missing file", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "absent-registry.env")
		}, ""},
		{"file the group can read", func(t *testing.T) string {
			return pruneTestTokenFile(t, fileUser, fileToken, 0o644)
		}, fileToken},
		// A flag whose value expanded to nothing names no file, so the run is
		// refused rather than falling back to the config directory's credential.
		{"empty path", func(t *testing.T) string { return "" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name+" refuses with no request", func(t *testing.T) {
			t.Parallel()
			path := tc.path(t)
			reg := pruneTestApplyPopulated(25)
			out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), "--apply", "--registry-token-file", path)
			if err == nil {
				t.Fatal("prune --apply exited zero over an unreadable token file")
			}
			if path != "" && !strings.Contains(err.Error(), path) {
				t.Fatalf("the refusal does not name the token file %s: %v", path, err)
			}
			if tc.wantValue != "" && strings.Contains(err.Error(), tc.wantValue) {
				t.Fatalf("the refusal names a value the file holds: %v", err)
			}
			if len(reg.methods) != 0 || len(reg.deletes) != 0 {
				t.Fatalf("the refusal sent %d requests and %d deletes, want none", len(reg.methods), len(reg.deletes))
			}
			if out != "" {
				t.Fatalf("the refusal printed output:\n%s", out)
			}
		})
	}
}

// TestUpdateImagesPruneApplyTokenFileNeedsApply: --registry-token-file without
// --apply is refused before any read, naming both flags and printing no value
// the file holds.
func TestUpdateImagesPruneApplyTokenFileNeedsApply(t *testing.T) {
	t.Parallel()
	const fileToken = "file-token-7c1d2e"
	path := pruneTestTokenFile(t, "file-registry-bot", fileToken, 0o600)
	reg := pruneTestApplyPopulated(25)
	out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), "--registry-token-file", path)
	if err == nil {
		t.Fatal("prune read --registry-token-file without --apply")
	}
	for _, flag := range []string{"--registry-token-file", "--apply"} {
		if !strings.Contains(err.Error(), flag) {
			t.Errorf("the refusal does not name %s: %v", flag, err)
		}
	}
	if strings.Contains(err.Error(), fileToken) {
		t.Fatalf("the refusal names the token file's value: %v", err)
	}
	if len(reg.methods) != 0 || out != "" {
		t.Fatalf("the refusal sent %d requests and printed %q, want no read", len(reg.methods), out)
	}
}

// TestUpdateImagesPruneApplyProductionCredential: the production seam builder
// reads the prune's credential from the registry bot's token file, not the
// read-only viewer's the plan's reads use.
func TestUpdateImagesPruneApplyProductionCredential(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"forgejo-registry.env": "FORGEJO_USER=registry-bot\nFORGEJO_TOKEN=registry-token\n",
		"forgejo-viewer.env":   "FORGEJO_USER=viewer-bot\nFORGEJO_TOKEN=viewer-token\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	seams := updateImagesSeamsWithTokenPath(func(role string) (string, error) {
		return filepath.Join(dir, "forgejo-"+role+".env"), nil
	})
	user, token, err := seams.PruneCredentials()
	if err != nil {
		t.Fatalf("prune credential: %v", err)
	}
	if user != "registry-bot" || token != "registry-token" {
		t.Fatalf("prune credential = %q/%q, want the registry bot's", user, token)
	}
}

// TestUpdateImagesPruneRun: an ok apply run is due a day plus the scheduling
// slack after it ends and carries the deleted and skipped counts; a failed run
// keeps the due time the last ok run set, and falls back to its own end when
// there is no ok run or the ok run set none.
func TestUpdateImagesPruneRun(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	ended := started.Add(5 * time.Minute)
	lastGoodDue := ended.Add(-3 * time.Hour)
	lastGood := &jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, NextDue: &lastGoodDue}
	res := update.PruneApplyResult{
		Deleted: []update.PruneEntry{{Image: "gastown", Tag: "abc"}, {Image: "bd", Tag: "def"}},
		Skipped: []update.PruneSkip{{Entry: update.PruneEntry{Image: "polecat", Tag: "ghi"}}},
	}
	cases := []struct {
		name     string
		ok       bool
		lastGood *jobledger.Run
		want     string
		wantDue  time.Time
	}{
		{"ok is due a day plus the slack after its end", true, nil, updateImagesPruneOutcomeOK, ended.Add(updateImagesPrunePeriod + updateImagesPruneDueSlack)},
		{"ok overrides an earlier ok run's due", true, lastGood, updateImagesPruneOutcomeOK, ended.Add(updateImagesPrunePeriod + updateImagesPruneDueSlack)},
		{"failed keeps the last ok run's due", false, lastGood, updateImagesPruneOutcomeFailed, lastGoodDue},
		{"failed over an ok run with no due", false, &jobledger.Run{Outcome: updateImagesPruneOutcomeOK}, updateImagesPruneOutcomeFailed, ended},
		{"failed with no last ok run", false, nil, updateImagesPruneOutcomeFailed, ended},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := updateImagesPruneRun(started, ended, tc.ok, 0, tc.lastGood, res)
			if run.Job != updateImagesPruneJob {
				t.Errorf("job = %q, want %q", run.Job, updateImagesPruneJob)
			}
			if !run.StartedAt.Equal(started) || !run.EndedAt.Equal(ended) {
				t.Errorf("run spans %v to %v, want %v to %v", run.StartedAt, run.EndedAt, started, ended)
			}
			if run.Outcome != tc.want {
				t.Errorf("outcome = %q, want %q", run.Outcome, tc.want)
			}
			if run.NextDue == nil {
				t.Fatalf("next due is nil, want %v", tc.wantDue)
			}
			if !run.NextDue.Equal(tc.wantDue) {
				t.Errorf("next due = %v, want %v", run.NextDue, tc.wantDue)
			}
			if got, ok := run.Stats["deleted"]; !ok || got != 2 {
				t.Errorf("deleted stat = %d (present %v), want 2", got, ok)
			}
			if got, ok := run.Stats["skipped"]; !ok || got != 1 {
				t.Errorf("skipped stat = %d (present %v), want 1", got, ok)
			}
			if len(run.Stats) != 2 {
				t.Errorf("stats has %d keys, want deleted and skipped only: %v", len(run.Stats), run.Stats)
			}
		})
	}
}

// TestUpdateImagesPruneRunIfOlderThanSetsTheDue: an ok run is due the
// --if-older-than age plus the scheduling slack after it ends, and a day plus
// the slack after it with no age given.
func TestUpdateImagesPruneRunIfOlderThanSetsTheDue(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	ended := started.Add(5 * time.Minute)
	cases := []struct {
		name string
		age  time.Duration
		want time.Duration
	}{
		{"the flag's age plus the slack after the end", 2 * time.Hour, 2*time.Hour + updateImagesPruneDueSlack},
		{"a day plus the slack with no flag", 0, updateImagesPrunePeriod + updateImagesPruneDueSlack},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := updateImagesPruneRun(started, ended, true, tc.age, nil, update.PruneApplyResult{})
			if run.NextDue == nil || !run.NextDue.Equal(ended.Add(tc.want)) {
				t.Fatalf("next due = %v, want %v", run.NextDue, ended.Add(tc.want))
			}
		})
	}
}

// TestUpdateImagesPruneApplyIfOlderThanGatesOnRuns: with --if-older-than a young
// ok run prints one line and exits zero, and a newest failed run exits non-zero
// naming it; a due run or no recorded run applies; without the flag neither applies.
func TestUpdateImagesPruneApplyIfOlderThanGatesOnRuns(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	at := func(outcome string, age time.Duration) jobledger.Run {
		return jobledger.Run{Job: updateImagesPruneJob, Outcome: outcome, StartedAt: now.Add(-age - time.Minute), EndedAt: now.Add(-age)}
	}
	young, older := at(updateImagesPruneOutcomeOK, 5*time.Minute), at(updateImagesPruneOutcomeOK, 4*time.Hour)
	failed, olderFailed := at(updateImagesPruneOutcomeFailed, 2*time.Minute), at(updateImagesPruneOutcomeFailed, 6*time.Hour)
	gated := []string{"--apply", "--if-older-than=2h"}
	cases := []struct {
		name string
		args []string
		runs []jobledger.Run
		// gated: stops before the credential reader, which the test makes fail.
		gated, young bool
		deletes      int
	}{
		{"young ok run is not due", gated, []jobledger.Run{young}, true, true, 0},
		{"due ok run applies", gated, []jobledger.Run{older}, false, false, 4},
		{"failed newest under a young ok run parks", gated, []jobledger.Run{young, failed}, true, false, 0},
		{"failed newest with no ok run parks", gated, []jobledger.Run{failed}, true, false, 0},
		{"an older failed run does not park", gated, []jobledger.Run{olderFailed, young}, true, true, 0},
		{"no recorded run applies", gated, nil, false, false, 4},
		{"no flag gates nothing", []string{"--apply"}, []jobledger.Run{young, failed}, false, false, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			ledger := &pruneTestRuns{runs: tc.runs}
			seams := pruneTestSeams(reg)
			seams.PruneJobLedger = func(string) (updateImagesPruneRuns, error) { return ledger, nil }
			seams.Now = func() time.Time { return now }
			if tc.gated {
				seams.PruneCredentials = func() (string, string, error) { return "", "", errors.New("credential read before the due check") }
			}
			out, err := runUpdateImagesPruneCmd(t, seams, tc.args...)
			switch {
			case tc.young:
				if lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); err != nil || len(lines) != 1 || !strings.Contains(lines[0], "younger than --if-older-than") {
					t.Fatalf("a young ok run: err %v, output %q, want one not-due line", err, out)
				}
			case tc.gated:
				if want := failed.EndedAt.Format(time.RFC3339); err == nil || !strings.Contains(err.Error(), want) || out != "" {
					t.Fatalf("a newest failed run: err %v, output %q, want a refusal naming %s", err, out, want)
				}
			case err != nil:
				t.Fatalf("prune --apply: %v", err)
			}
			if len(reg.deletes) != tc.deletes || tc.gated && (len(reg.methods) != 0 || len(ledger.appended) != 0) {
				t.Fatalf("deletes %v, requests %d, recorded %d, want %d deletes and no request or run for a gated one", reg.deletes, len(reg.methods), len(ledger.appended), tc.deletes)
			}
		})
	}
}

// TestUpdateImagesPruneIfOlderThanRefusesBeforeAnyRequest: --if-older-than
// without --apply, and a zero or negative age, each exit non-zero with the
// refusal's own text, before any registry request and before any delete. A zero
// given by hand is refused, not read as not given.
func TestUpdateImagesPruneIfOlderThanRefusesBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		args     []string
		wantText string
	}{
		{"flag without apply", []string{"--if-older-than=2h"}, "--if-older-than is read only with --apply"},
		{"zero with apply", []string{"--apply", "--if-older-than=0s"}, "--if-older-than 0s is not a positive duration"},
		{"negative with apply", []string{"--apply", "--if-older-than=-1h"}, "--if-older-than -1h0m0s is not a positive duration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("prune %v error = %v, want it to say %q", tc.args, err, tc.wantText)
			}
			if out != "" {
				t.Fatalf("prune %v printed output over a refusal:\n%s", tc.args, out)
			}
			if len(reg.methods) != 0 || len(reg.deletes) != 0 {
				t.Fatalf("prune %v made %d requests and %d deletes before it refused", tc.args, len(reg.methods), len(reg.deletes))
			}
		})
	}
}

// TestUpdateImagesPruneKeepDigestKeepsItsTag: a tag whose digest --keep-digest
// names is kept whatever the other rules say. The fixture's one delete candidate
// is the 21st newest daemon tag, and a run that names its digest prints it as a
// keep line with the flag as its reason, and deletes nothing in --apply.
func TestUpdateImagesPruneKeepDigestKeepsItsTag(t *testing.T) {
	t.Parallel()
	candidate := pruneTestName(2)
	keepLine := fmt.Sprintf("%-6s %s:%s %s: named by --keep-digest\n", "keep", imagevalues.DaemonImage, candidate, pruneTestDigest(2))

	t.Run("plan prints it as kept", func(t *testing.T) {
		t.Parallel()
		out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(pruneTestPopulated()), "--keep-digest", pruneTestDigest(2))
		if err != nil {
			t.Fatalf("prune --keep-digest: %v\n%s", err, out)
		}
		if !strings.Contains(out, keepLine) {
			t.Fatalf("prune output lacks the keep line %q:\n%s", keepLine, out)
		}
		if !strings.Contains(out, imagevalues.DaemonImage+": keep 22, delete 0\n") {
			t.Fatalf("prune output does not count the tag as kept:\n%s", out)
		}
	})

	t.Run("apply deletes nothing", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestPopulated()
		out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), "--apply", "--keep-digest", pruneTestDigest(2))
		if err != nil {
			t.Fatalf("prune --apply --keep-digest: %v\n%s", err, out)
		}
		if len(reg.deletes) != 0 {
			t.Fatalf("deletes = %v, want none: the kept digest's tag %s is protected", reg.deletes, candidate)
		}
	})
}

// TestUpdateImagesPruneKeepDigestRefusesBeforeAnyDelete: a --keep-digest value
// that is malformed, or that no listed tag has, refuses the run with no line
// printed and no delete sent, in the plan and in --apply.
func TestUpdateImagesPruneKeepDigestRefusesBeforeAnyDelete(t *testing.T) {
	t.Parallel()
	noTag := "sha256:" + strings.Repeat("0", 64)
	cases := []struct {
		name string
		args []string
		// noRequest is true for a value refused before any request is sent.
		noRequest bool
	}{
		{"malformed, plan", []string{"--keep-digest", "sha256:ABC"}, true},
		{"malformed, apply", []string{"--apply", "--keep-digest", "sha256:ABC"}, true},
		{"malformed, one of two", []string{"--keep-digest", pruneTestDigest(2), "--keep-digest", "2222"}, true},
		{"no tag has it, plan", []string{"--keep-digest", noTag}, false},
		{"no tag has it, apply", []string{"--apply", "--keep-digest", noTag}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestPopulated()
			out, err := runUpdateImagesPruneCmd(t, pruneTestSeams(reg), tc.args...)
			if err == nil {
				t.Fatalf("prune %v exited zero over a refused --keep-digest:\n%s", tc.args, out)
			}
			if out != "" {
				t.Fatalf("prune printed output after a refusal:\n%s", out)
			}
			if len(reg.deletes) != 0 {
				t.Fatalf("deletes = %v, want none after a refusal", reg.deletes)
			}
			if tc.noRequest && len(reg.methods) != 0 {
				t.Fatalf("requests = %v, want none for a value refused before any request", reg.paths)
			}
		})
	}
}

func pruneTestDeferredSeams(reg *pruneTestRegistry, runs []jobledger.Run, now time.Time) (updateImagesSeams, *pruneTestRuns) {
	ledger := &pruneTestRuns{runs: runs}
	seams := pruneTestSeams(reg)
	seams.PruneJobLedger = func(string) (updateImagesPruneRuns, error) { return ledger, nil }
	seams.Now = func() time.Time { return now }
	return seams, ledger
}

// TestUpdateImagesPruneListingChangeDefers: a scheduled run whose listing changed records a deferred run due the last ok run's due plus an hour.
func TestUpdateImagesPruneListingChangeDefers(t *testing.T) {
	t.Parallel()
	due, wantDue, notify := time.Date(2026, 12, 7, 22, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 23, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 22, 46, 32, 0, time.UTC)
	lastGood := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, EndedAt: time.Date(2026, 12, 7, 20, 30, 12, 0, time.UTC), NextDue: &due}
	reg := pruneTestApplyPopulated(25)
	reg.listingChanged = true
	seams, ledger := pruneTestDeferredSeams(reg, []jobledger.Run{lastGood}, time.Date(2026, 12, 7, 22, 30, 4, 0, time.UTC))
	out, err := runUpdateImagesPruneCmd(t, seams, "--apply", "--if-older-than=1h")
	if err == nil || !errors.Is(err, update.ErrListingChanged) || out != "" || len(ledger.appended) != 1 {
		t.Fatalf("prune over a changed listing: err %v, output %q, recorded %d", err, out, len(ledger.appended))
	}
	if run := ledger.appended[0]; run.Outcome != updateImagesPruneOutcomeDeferred || run.NextDue == nil || !run.NextDue.Equal(wantDue) || !run.NextDue.After(notify) || run.Stats["deleted"] != 0 || run.Stats["skipped"] != 0 {
		t.Fatalf("deferred run = %+v, want deferred, zero counts and a due after %v", run, notify)
	}
}

// TestUpdateImagesPruneDeferredRunDoesNotPark: a second collision keeps the due the first deferred run recorded, and a deferred newest run never parks.
func TestUpdateImagesPruneDeferredRunDoesNotPark(t *testing.T) {
	t.Parallel()
	lastDue, deferredDue, now := time.Date(2026, 12, 7, 22, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 23, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 22, 35, 4, 0, time.UTC)
	lastGood := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, EndedAt: time.Date(2026, 12, 7, 20, 30, 12, 0, time.UTC), NextDue: &lastDue}
	deferred := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeDeferred, EndedAt: now, NextDue: &deferredDue}
	t.Run("a second collision keeps the same due", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestApplyPopulated(25)
		reg.listingChanged = true
		seams, ledger := pruneTestDeferredSeams(reg, []jobledger.Run{lastGood, deferred}, now)
		_, err := runUpdateImagesPruneCmd(t, seams, "--apply", "--if-older-than=1h")
		if err == nil || len(ledger.appended) != 1 || ledger.appended[0].NextDue == nil || !ledger.appended[0].NextDue.Equal(deferredDue) {
			t.Fatalf("second collision: err %v, recorded %+v, want one run due %v", err, ledger.appended, deferredDue)
		}
	})
	t.Run("a deferred newest run does not park", func(t *testing.T) {
		t.Parallel()
		reg := pruneTestApplyPopulated(25)
		seams, _ := pruneTestDeferredSeams(reg, []jobledger.Run{lastGood, deferred}, now)
		if out, err := runUpdateImagesPruneCmd(t, seams, "--apply", "--if-older-than=1h"); err != nil || len(reg.deletes) == 0 {
			t.Fatalf("a deferred newest run parked the next run: err %v, deletes %d, output %q", err, len(reg.deletes), out)
		}
	})
}

// TestUpdateImagesPrunePlanErrorRecordsErrored: under --if-older-than a plan
// error other than a changed listing records one errored run due the last ok
// run's due plus an hour and returns the error; a failed append joins both
// errors; without --if-older-than nothing is appended; a changed listing still
// records deferred; and an errored newest run does not park the next run.
func TestUpdateImagesPrunePlanErrorRecordsErrored(t *testing.T) {
	t.Parallel()
	due, wantDue, now := time.Date(2026, 12, 7, 22, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 23, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 22, 35, 4, 0, time.UTC)
	lastGood := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, EndedAt: time.Date(2026, 12, 7, 20, 30, 12, 0, time.UTC), NextDue: &due}
	planErr, appendErr := errors.New("planner failed"), errors.New("ledger append refused")
	cases := []struct {
		name           string
		args           []string
		runs           []jobledger.Run
		planErr        error
		appendErr      error
		listingChanged bool
		wantErrs       []error
		wantAppends    int
		wantDeletes    bool
		wantOutcome    string
	}{
		{"a plan error records one errored run", []string{"--apply", "--if-older-than=1h"}, []jobledger.Run{lastGood}, planErr, nil, false, []error{planErr}, 1, false, updateImagesPruneOutcomeErrored},
		{"a failed append joins both errors", []string{"--apply", "--if-older-than=1h"}, []jobledger.Run{lastGood}, planErr, appendErr, false, []error{planErr, appendErr}, 0, false, ""},
		{"without --if-older-than nothing is appended", []string{"--apply"}, []jobledger.Run{lastGood}, planErr, nil, false, []error{planErr}, 0, false, ""},
		{"a changed listing under --if-older-than still records deferred", []string{"--apply", "--if-older-than=1h"}, []jobledger.Run{lastGood}, nil, nil, true, []error{update.ErrListingChanged}, 1, false, updateImagesPruneOutcomeDeferred},
		{"an errored newest run does not park", []string{"--apply", "--if-older-than=1h"}, []jobledger.Run{lastGood, {Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeErrored, EndedAt: now, NextDue: &wantDue}}, nil, nil, false, nil, 1, true, updateImagesPruneOutcomeOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := pruneTestApplyPopulated(25)
			reg.listingChanged = tc.listingChanged
			seams, ledger := pruneTestDeferredSeams(reg, tc.runs, now)
			ledger.appendErr = tc.appendErr
			if tc.planErr != nil {
				seams.PlanPrune = func(update.PruneInput) (update.PrunePlan, error) {
					return update.PrunePlan{}, tc.planErr
				}
			}
			out, err := runUpdateImagesPruneCmd(t, seams, tc.args...)
			if len(tc.wantErrs) == 0 && err != nil {
				t.Fatalf("prune %v: %v", tc.args, err)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Fatalf("prune %v error = %v, want it to wrap %v", tc.args, err, want)
				}
			}
			if len(tc.wantErrs) > 0 && out != "" {
				t.Fatalf("prune %v printed output over an error: %q", tc.args, out)
			}
			if len(ledger.appended) != tc.wantAppends {
				t.Fatalf("prune %v recorded %d runs, want %d: %+v", tc.args, len(ledger.appended), tc.wantAppends, ledger.appended)
			}
			if (len(reg.deletes) > 0) != tc.wantDeletes {
				t.Fatalf("prune %v made %d deletes, want any %v", tc.args, len(reg.deletes), tc.wantDeletes)
			}
			if tc.wantOutcome == "" {
				return
			}
			run := ledger.appended[0]
			if run.Outcome != tc.wantOutcome {
				t.Errorf("recorded outcome = %q, want %q", run.Outcome, tc.wantOutcome)
			}
			if tc.wantOutcome == updateImagesPruneOutcomeErrored && (run.NextDue == nil || !run.NextDue.Equal(wantDue) || run.Stats["deleted"] != 0 || run.Stats["skipped"] != 0) {
				t.Errorf("errored run = %+v, want zero counts and due %v", run, wantDue)
			}
		})
	}
}

// TestUpdateImagesPruneReadErrorRecordsErrored: under --apply --if-older-than a
// credential, registry or validation error before the plan records one errored
// run due the last ok run's due plus an hour; without the flag nothing is recorded.
func TestUpdateImagesPruneReadErrorRecordsErrored(t *testing.T) {
	t.Parallel()
	due, wantDue, now := time.Date(2026, 12, 7, 22, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 23, 45, 12, 0, time.UTC), time.Date(2026, 12, 7, 22, 35, 4, 0, time.UTC)
	lastGood := jobledger.Run{Job: updateImagesPruneJob, Outcome: updateImagesPruneOutcomeOK, EndedAt: time.Date(2026, 12, 7, 20, 30, 12, 0, time.UTC), NextDue: &due}
	credErr, registryErr := errors.New("credential file unreadable"), errors.New("no registry rig")
	cases := []struct {
		name    string
		mutate  func(*updateImagesSeams)
		wantErr error
	}{
		{"a credential error", func(s *updateImagesSeams) {
			s.PruneCredentials = func() (string, string, error) { return "", "", credErr }
		}, credErr},
		{"a registry error", func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) { return imagevalues.Registry{}, registryErr }
		}, registryErr},
		{"a registry validation error", func(s *updateImagesSeams) {
			s.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{Scheme: "https", Host: "forgejo.test", Owner: "Bad Owner"}, nil
			}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := func(args ...string) (*pruneTestRuns, error) {
				seams, ledger := pruneTestDeferredSeams(pruneTestApplyPopulated(25), []jobledger.Run{lastGood}, now)
				tc.mutate(&seams)
				_, err := runUpdateImagesPruneCmd(t, seams, args...)
				return ledger, err
			}
			ledger, err := run("--apply", "--if-older-than=1h")
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("prune error = %v, want it to wrap %v", err, tc.wantErr)
			}
			if len(ledger.appended) != 1 || ledger.appended[0].Outcome != updateImagesPruneOutcomeErrored || ledger.appended[0].NextDue == nil || !ledger.appended[0].NextDue.Equal(wantDue) {
				t.Fatalf("recorded %+v, want one errored run due %v", ledger.appended, wantDue)
			}
			ledger, err = run("--apply")
			if err == nil || len(ledger.appended) != 0 {
				t.Fatalf("without --if-older-than: error %v, recorded %+v, want an error and no run", err, ledger.appended)
			}
		})
	}
}
