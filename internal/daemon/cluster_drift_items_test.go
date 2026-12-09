package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestClusterDriftItemsNamesEachObjectOnce: a compare that differs in three
// objects, two lines for one of them, raises one drift item naming each object
// once, in the order the lines first name them, and none of the JSON paths or
// fingerprints the lines carry (gt-wbt9pn).
func TestClusterDriftItemsNamesEachObjectOnce(t *testing.T) {
	t.Parallel()

	items := clusterDriftItems(clusterDriftResult{Differing: []string{
		"deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4",
		"deployment/gt-daemon: spec.template.spec.containers[0].image fingerprint a1b2 != e5f6",
		"serviceaccount/gt-daemon: metadata.labels fingerprint a1b2 != c3d4",
		"cronjob/tracker-backup: spec.schedule fingerprint a1b2 != g7h8",
	}}, nil)
	if len(items) != 1 {
		t.Fatalf("clusterDriftItems returned %d items, want 1: %+v", len(items), items)
	}
	it := items[0]
	if !clusterDriftKeyIs(it.Key, attention.RuleClusterDrift) {
		t.Errorf("item key = %q, want %q or that key carrying the differing object set", it.Key, attention.RuleClusterDrift)
	}
	if it.Kind != attention.KindClusterDrift {
		t.Errorf("item kind = %q, want %q", it.Kind, attention.KindClusterDrift)
	}
	if it.Severity != attention.SeverityMedium {
		t.Errorf("item severity = %q, want the warn loudness %q", it.Severity, attention.SeverityMedium)
	}
	want := "cluster differs from render: deployment/gt-daemon, serviceaccount/gt-daemon, cronjob/tracker-backup"
	if it.Summary != want {
		t.Errorf("summary = %q, want %q", it.Summary, want)
	}
	for _, leaked := range []string{"spec.", "fingerprint", "a1b2", "c3d4"} {
		if strings.Contains(it.Summary, leaked) {
			t.Errorf("summary %q carries %q, want object names only", it.Summary, leaked)
		}
	}
}

// TestClusterDriftItemsCapsNamesAtTen: fourteen differing objects raise one
// item that names the first ten and ends with the count it left out (gt-wbt9pn).
func TestClusterDriftItemsCapsNamesAtTen(t *testing.T) {
	t.Parallel()

	names := make([]string, 0, 14)
	lines := make([]string, 0, 14)
	for i := 0; i < 14; i++ {
		name := fmt.Sprintf("deployment/object-%02d", i)
		names = append(names, name)
		lines = append(lines, name+": spec.replicas fingerprint a1b2 != c3d4")
	}

	items := clusterDriftItems(clusterDriftResult{Differing: lines}, nil)
	if len(items) != 1 {
		t.Fatalf("clusterDriftItems returned %d items, want 1", len(items))
	}
	// The contract pins ten, so the test writes ten rather than reading the
	// builder's constant and following it if the cap moves.
	want := "cluster differs from render: " + strings.Join(names[:10], ", ") + " and 4 more"
	if got := items[0].Summary; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// TestClusterDriftItemsSummaryStaysUnderTheCap: when whole object names would
// push the summary past its cap, the builder drops whole objects and says how
// many it left out, instead of cutting a name or a character (gt-wbt9pn).
func TestClusterDriftItemsSummaryStaysUnderTheCap(t *testing.T) {
	t.Parallel()

	names := make([]string, 0, 14)
	lines := make([]string, 0, 14)
	for i := 0; i < 14; i++ {
		name := fmt.Sprintf("deployment/%s-%02d", strings.Repeat("x", 40), i)
		names = append(names, name)
		lines = append(lines, name+": spec.replicas fingerprint a1b2 != c3d4")
	}

	items := clusterDriftItems(clusterDriftResult{Differing: lines}, nil)
	if len(items) != 1 {
		t.Fatalf("clusterDriftItems returned %d items, want 1", len(items))
	}
	summary := items[0].Summary
	if n := utf8.RuneCountInString(summary); n > 400 {
		t.Fatalf("summary is %d characters, want at most 400: %q", n, summary)
	}

	body, ok := strings.CutPrefix(summary, "cluster differs from render: ")
	if !ok {
		t.Fatalf("summary %q does not start with the drift preamble", summary)
	}
	more := 0
	if rest, tail, found := strings.Cut(body, " and "); found {
		body = rest
		if _, err := fmt.Sscanf(tail, "%d more", &more); err != nil {
			t.Fatalf("summary tail %q is not \"N more\": %v", tail, err)
		}
	}
	var listed []string
	if body != "" {
		listed = strings.Split(body, ", ")
	}
	if len(listed) > 10 {
		t.Errorf("summary names %d objects, want at most 10", len(listed))
	}
	if more == 0 {
		t.Errorf("summary %q names every one of %d long objects, want the cap to drop some", summary, len(names))
	}
	if got, want := len(listed)+more, len(names); got != want {
		t.Errorf("summary names %d objects and says %d more, which is %d of %d; want every object accounted for", len(listed), more, got, want)
	}
	for i, name := range listed {
		if name != names[i] {
			t.Errorf("summary object %d = %q, want the whole name %q in order", i, name, names[i])
		}
	}
}

// TestClusterDriftItemsUnreadable: a read error raises one unreadable item and
// no drift item even when the answer carries differences; an error wrapping
// errNoRecordedRender says there is no recorded render in words, naming the
// command that records one (gt-wbt9pn).
func TestClusterDriftItemsUnreadable(t *testing.T) {
	t.Parallel()

	plain := errors.New("kubectl get deployment/gt-daemon: forbidden")
	recorded := fmt.Errorf("the drift compare's stderr: %w", errNoRecordedRender)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"plain", plain, "cluster drift unreadable: " + plain.Error()},
		{"no recorded render", recorded, "cluster drift unreadable: " + errNoRecordedRender.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The answer carries a difference, which the error must outrank: an
			// unreadable compare is not a cluster in step.
			items := clusterDriftItems(clusterDriftResult{Differing: []string{
				"deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4",
			}}, tc.err)
			if len(items) != 1 {
				t.Fatalf("clusterDriftItems returned %d items, want 1: %+v", len(items), items)
			}
			it := items[0]
			if it.Key != attention.RuleClusterDriftUnreadable {
				t.Errorf("item key = %q, want %q", it.Key, attention.RuleClusterDriftUnreadable)
			}
			if it.Kind != attention.KindClusterDriftUnreadable {
				t.Errorf("item kind = %q, want %q", it.Kind, attention.KindClusterDriftUnreadable)
			}
			if it.Key == attention.RuleClusterDrift || it.Kind == attention.KindClusterDrift {
				t.Errorf("item %+v carries the drift key or kind beside the unreadable one", it)
			}
			if it.Summary != tc.want {
				t.Errorf("summary = %q, want %q", it.Summary, tc.want)
			}
			if errors.Is(tc.err, errNoRecordedRender) {
				for _, want := range []string{
					"no live render has recorded its flags",
					"gt town cluster render --record-flags",
				} {
					if !strings.Contains(it.Summary, want) {
						t.Errorf("summary %q does not carry %q", it.Summary, want)
					}
				}
			}
		})
	}
}

// TestClusterDriftItemsNothing: a compare that read fine and differed in
// nothing raises no item, so a collector clears the drift item it held
// (gt-wbt9pn).
func TestClusterDriftItemsNothing(t *testing.T) {
	t.Parallel()

	for _, res := range []clusterDriftResult{{}, {Differing: []string{}}} {
		if items := clusterDriftItems(res, nil); len(items) != 0 {
			t.Errorf("clusterDriftItems(%+v, nil) = %+v, want no items", res, items)
		}
	}
}

// TestClusterDriftItemsKeyCarriesTheObjectSet: the drift item's key carries the
// set of differing objects, so a set that grows raises a new item, the same set
// in any order or in more lines keeps the key, an ack covers only the set it was
// given for, and a name past the summary's ten changes the key.
func TestClusterDriftItemsKeyCarriesTheObjectSet(t *testing.T) {
	t.Parallel()
	const up, policy = "role/gt-update", "clusterrole/deployer-policy"
	line := func(name string) string { return name + ": spec.rules fingerprint a1b2 != c3d4" }
	item := func(t *testing.T, lines ...string) attention.Item {
		t.Helper()
		items := clusterDriftItems(clusterDriftResult{Differing: lines}, nil)
		if len(items) != 1 {
			t.Fatalf("clusterDriftItems(%q) returned %d items, want 1", lines, len(items))
		}
		return items[0]
	}
	first := item(t, line(up)).Key
	second := item(t, line(up), line(policy)).Key
	if first == second || !strings.HasPrefix(first, attention.RuleClusterDrift+":") || !strings.HasPrefix(second, attention.RuleClusterDrift+":") {
		t.Errorf("keys %q and %q, want two different keys each starting with %q", first, second, attention.RuleClusterDrift+":")
	}
	for _, lines := range [][]string{
		{line(policy), line(up)},
		{line(up), line(policy), up + ": spec.verbs fingerprint a1b2 != e5f6"},
	} {
		if got := item(t, lines...).Key; got != second {
			t.Errorf("key for %q = %q, want %q", lines, got, second)
		}
	}
	acked := attention.Acks{Acks: []attention.Ack{{Key: first}}}
	if !attention.AckedKey(acked, first) || attention.AckedKey(acked, second) || attention.AckedKey(attention.Acks{Acks: []attention.Ack{{Key: second}}}, first) {
		t.Errorf("acks of %q and %q, want each ack to cover exactly its own set", first, second)
	}
	if got := item(t, line(up)).Key; got != first || !attention.AckedKey(acked, got) {
		t.Errorf("key for the first set again = %q, want %q, which the first ack covers", got, first)
	}
	var base []string
	for i := 0; i < 10; i++ {
		base = append(base, line(fmt.Sprintf("deployment/object-%02d", i)))
	}
	itA := item(t, append(append([]string(nil), base...), line("role/extra-a"))...)
	itB := item(t, append(append([]string(nil), base...), line("role/extra-b"))...)
	if itA.Summary != itB.Summary {
		t.Errorf("summaries %q and %q differ, want the eleventh name past the cap hidden from both", itA.Summary, itB.Summary)
	}
	if itA.Key == itB.Key {
		t.Errorf("keys %q and %q are equal, want a name past the cap to change the key", itA.Key, itB.Key)
	}
	unreadable := clusterDriftItems(clusterDriftResult{}, errors.New("kubectl get: forbidden"))
	if len(unreadable) != 1 || unreadable[0].Key != attention.RuleClusterDriftUnreadable {
		t.Errorf("unreadable items = %+v, want one with key %q", unreadable, attention.RuleClusterDriftUnreadable)
	}
}

// TestClusterDriftItemsRBACReadsHigh: a drift item whose set holds a Role,
// RoleBinding, ClusterRole or ClusterRoleBinding reads high, even past the
// summary's ten names; a set with none, a kind-like name and the unreadable
// item stay medium (gt-wtp48d).
func TestClusterDriftItemsRBACReadsHigh(t *testing.T) {
	t.Parallel()
	line := func(name string) string { return name + ": spec.rules fingerprint a1b2 != c3d4" }
	capped := make([]string, 0, 11)
	for i := 0; i < 10; i++ {
		capped = append(capped, line(fmt.Sprintf("deployment/object-%02d", i)))
	}
	capped = append(capped, line("role/extra"))
	for _, tc := range []struct {
		lines []string
		want  attention.Severity
	}{
		{[]string{line("role/gt-update")}, attention.SeverityHigh},
		{[]string{line("clusterrole/deployer-policy")}, attention.SeverityHigh},
		{[]string{line("rolebinding/x")}, attention.SeverityHigh},
		{[]string{line("clusterrolebinding/y")}, attention.SeverityHigh},
		{[]string{line("deployment/gt-daemon"), line("role/gt-update")}, attention.SeverityHigh},
		{[]string{line("deployment/gt-daemon")}, attention.SeverityMedium},
		{[]string{line("serviceaccount/gt-daemon")}, attention.SeverityMedium},
		{[]string{line("rolefoo/x")}, attention.SeverityMedium},
		{[]string{line("clusterroles/x")}, attention.SeverityMedium},
		{capped, attention.SeverityHigh},
	} {
		items := clusterDriftItems(clusterDriftResult{Differing: tc.lines}, nil)
		if len(items) != 1 || items[0].Severity != tc.want {
			t.Fatalf("clusterDriftItems(%q) = %+v, want one item at %q", tc.lines, items, tc.want)
		}
	}
	if items := clusterDriftItems(clusterDriftResult{Differing: capped}, nil); len(items) != 1 || strings.Contains(items[0].Summary, "role/extra") {
		t.Errorf("capped items = %+v, want one whose summary hides the eleventh name", items)
	}
	if items := clusterDriftItems(clusterDriftResult{}, errors.New("kubectl get: forbidden")); len(items) != 1 || items[0].Severity != attention.SeverityMedium {
		t.Errorf("unreadable items = %+v, want one at %q", items, attention.SeverityMedium)
	}
}

// TestClusterDriftItemsRefusesAnAnswerThatNamesNoObject: a line without the
// command's "<resource>: " shape cannot be read as a difference, so the answer
// is unreadable rather than a clear (gt-wbt9pn).
func TestClusterDriftItemsRefusesAnAnswerThatNamesNoObject(t *testing.T) {
	t.Parallel()

	for _, line := range []string{"", "   ", "no separator here", ": spec.replicas fingerprint a1b2 != c3d4"} {
		t.Run(fmt.Sprintf("%q", line), func(t *testing.T) {
			t.Parallel()
			items := clusterDriftItems(clusterDriftResult{Differing: []string{
				"deployment/gt-daemon: spec.replicas fingerprint a1b2 != c3d4",
				line,
			}}, nil)
			if len(items) != 1 {
				t.Fatalf("clusterDriftItems returned %d items, want 1: %+v", len(items), items)
			}
			if items[0].Key != attention.RuleClusterDriftUnreadable {
				t.Errorf("item key = %q, want %q", items[0].Key, attention.RuleClusterDriftUnreadable)
			}
			if items[0].Summary == "" {
				t.Error("unreadable item has no summary")
			}
		})
	}
}
