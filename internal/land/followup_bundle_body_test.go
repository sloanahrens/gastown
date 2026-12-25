package land

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

const (
	bundleFirst  = "0123456789abcdef0123456789abcdef01234567"
	bundleSecond = "89abcdef89abcdef89abcdef89abcdef89abcdef"
)

func bundleLanding(id, commit string, score float64) (Work, Result) {
	return Work{BeadID: id, Rig: "gastown"}, Result{LandedCommit: commit, Verdict: Verdict{Verdict: VerdictApprove, Score: score}}
}

// bundleGroupAt is a group whose key and package are both pkg: these body tests
// check the body and its title for a package, not how findings are cut, so the
// key the bundle's labels are read from is the same string.
func bundleGroupAt(pkg string, findings ...Finding) followupGroup {
	return followupGroup{Key: pkg, Package: pkg, Findings: followupCandidates(findings)}
}

// TestBundleSpecLabelsByItsCutKey: a bundle's labels name its group's cut key, not
// its package, so two source files of one package never share a bundle
// (gt-841oj0).
func TestBundleSpecLabelsByItsCutKey(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := followupGroup{Key: "internal/land/note.go", Package: "internal/land",
		Findings: followupCandidates([]Finding{minorAt("internal/land/note.go", 230, "swap the nil check")})}
	labels := bundleSpec(w, res, day, g).Labels
	if want := BundleLabels(day, "internal/land/note.go"); !slices.Equal(labels[len(labels)-2:], want) {
		t.Errorf("bundle labels = %v, want the cut key's %v", labels, want)
	}
}

// TestFollowupTitle: a bundle is titled by its group's cut key, the source file
// its work belongs to, and by the repository root when the key is empty.
func TestFollowupTitle(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	w, res := bundleLanding("gt-ma07ji", bundleFirst, 0.8)
	for _, tc := range []struct {
		name, key, pkg, path, title string
	}{
		{"source file", "internal/cmd/spec.go", "internal/cmd", "internal/cmd/spec.go",
			"Follow-ups in internal/cmd/spec.go for 2026-11-24"},
		{"empty key", "", "", "README.md", "Follow-ups in the repository root for 2026-11-24"},
		{"empty key with a package", "", "internal/cmd", "internal/cmd/spec.go",
			"Follow-ups in the repository root for 2026-11-24"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := followupGroup{Key: tc.key, Package: tc.pkg,
				Findings: followupCandidates([]Finding{minorAt(tc.path, 10, "name the error")})}
			if got := bundleSpec(w, res, day, g).Title; got != tc.title {
				t.Errorf("title = %q, want %q", got, tc.title)
			}
		})
	}
}

// TestBundleSpec: the open-bundle spec, its shaped body, boxes and labels.
func TestBundleSpec(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 21, 23, 30, 0, 0, time.UTC)
	// utcDay is 23:30 on the 21st at UTC-6, so its UTC day is the 22nd: a title or
	// label formatted without UTC names the 21st instead (gt-4tze6m).
	utcDay := time.Date(2026, 11, 21, 23, 30, 0, 0, time.FixedZone("UTC-6", -6*3600))
	fs := []Finding{minorAt("internal/land/note.go", 230, "swap the nil check"),
		minorAt("internal/land/hook.go", 0, "document the hook")}
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	for _, tc := range []struct {
		pkg, title, dayLabel string
		day                  time.Time
	}{
		{"internal/land", "Follow-ups in internal/land for 2026-11-21", "2026-11-21", day},
		{"", "Follow-ups in the repository root for 2026-11-21", "2026-11-21", day},
		{"internal/land", "Follow-ups in internal/land for 2026-11-22", "2026-11-22", utcDay},
	} {
		g := bundleGroupAt(tc.pkg, fs...)
		spec := bundleSpec(w, res, tc.day, g)
		if spec.Title != tc.title {
			t.Errorf("title = %q, want %q", spec.Title, tc.title)
		}
		sections := specdispatch.Sections(spec.Body)
		for _, name := range specdispatch.DefaultSections {
			if strings.TrimSpace(sections[strings.ToLower(name)]) == "" {
				t.Errorf("%s is empty in:\n%s", name, spec.Body)
			}
		}
		if n := specdispatch.CountAcceptance(sections["acceptance"]); n != len(fs) {
			t.Errorf("acceptance boxes = %d, want %d:\n%s", n, len(fs), spec.Body)
		}
		want := append([]string{FollowUpLabel}, Fingerprint("internal/land/note.go", "swap the nil check"),
			Fingerprint("internal/land/hook.go", "document the hook"))
		want = append(want, BundleLabels(tc.day, tc.pkg)...)
		if !slices.Equal(spec.Labels, want) {
			t.Errorf("labels = %v, want %v", spec.Labels, want)
		}
		if want := FollowUpDayLabelPrefix + tc.dayLabel; !slices.Contains(spec.Labels, want) {
			t.Errorf("labels = %v, want %q", spec.Labels, want)
		}
		if spec.Priority != followUpPriority {
			t.Errorf("priority = %d, want %d", spec.Priority, followUpPriority)
		}
		if ids := followupIDsForCommit([]ExistingFollowup{{ID: "gt-b", Description: spec.Body}}, bundleFirst); !ids["gt-b"] {
			t.Errorf("followupIDsForCommit does not find the landed commit in:\n%s", spec.Body)
		}
		s := specdispatch.Spec{ID: "gt-b", Title: spec.Title, Type: "task", Status: "open", Description: spec.Body, Acceptance: spec.Acceptance}
		if v := specdispatch.Lint(s, specdispatch.LoadTemplate("")); !v.Clean() {
			t.Errorf("the body does not lint clean: %s\n%s", v.Line("gt-b"), spec.Body)
		}
	}
}

// TestBundleAddition: one Goal line, box and fingerprint per finding added.
func TestBundleAddition(t *testing.T) {
	t.Parallel()
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := bundleGroupAt("internal/land", minorAt("internal/land/note.go", 230, "swap the nil check"))
	add := bundleAddition(w, res, g)
	if len(add.Lines) != 1 || len(add.Boxes) != 1 || len(add.Labels) != 1 {
		t.Fatalf("addition = %+v, want one line, box and label", add)
	}
	if want := "- " + g.Findings[0].Detail + " (from gt-abc, landed " + bundleFirst + ")"; add.Lines[0] != want {
		t.Errorf("line = %q, want %q", add.Lines[0], want)
	}
	if !strings.HasPrefix(add.Boxes[0], "- [ ] "+findingResolved) {
		t.Errorf("box = %q, want the acceptance text", add.Boxes[0])
	}
	if want := Fingerprint("internal/land/note.go", "swap the nil check"); add.Labels[0] != want {
		t.Errorf("label = %q, want %q", add.Labels[0], want)
	}
}

// TestBundleSpecFoldsPastMaxAcceptance: eight findings make six boxes, the last
// naming the rest, and the body still lints as a shaped bead (the boundary, om
// finding defb2e0d65b2).
func TestBundleSpecFoldsPastMaxAcceptance(t *testing.T) {
	t.Parallel()
	var fs []Finding
	for i := 0; i < 8; i++ {
		fs = append(fs, minorAt("internal/land/n.go", 10+i, "finding "+strings.Repeat("x", i+1)))
	}
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	spec := bundleSpec(w, res, time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), bundleGroupAt("internal/land", fs...))
	if n := specdispatch.CountAcceptance(specdispatch.Sections(spec.Body)["acceptance"]); n != specdispatch.MaxAcceptance {
		t.Errorf("acceptance boxes = %d, want %d:\n%s", n, specdispatch.MaxAcceptance, spec.Body)
	}
	s := specdispatch.Spec{ID: "gt-b", Title: spec.Title, Type: "task", Status: "open", Description: spec.Body, Acceptance: spec.Acceptance}
	if v := specdispatch.Lint(s, specdispatch.LoadTemplate("")); !v.Clean() {
		t.Errorf("the body does not lint clean: %s", v.Line("gt-b"))
	}
}

// TestFollowupBodyCarriesOMAccount: om's account sits under its Goal bullet
// with the warning once, capped on a rune boundary; sections and boxes stay (gt-cav5pz).
func TestFollowupBodyCarriesOMAccount(t *testing.T) {
	t.Parallel()
	const account = "The prime comment says a scan failure prints nothing, so the behavior is intended, but the wider reach is not stated in the commit message or tested."
	note, title := "internal/cmd/note.go", "name the error"
	for _, tc := range []struct {
		name, path, title, detail, want string
		cut                             bool
	}{
		{"real finding", "internal/cmd/prime_output.go", "A stat error on any rig now silences the town-wide unused-directive warning in prime",
			"A preceding sentence. " + account, "  om: A preceding sentence. " + account, false},
		{"short", note, title, strings.Repeat("a", 40), "  om: " + strings.Repeat("a", 40), false},
		{"past the cap", note, title, strings.Repeat("a", 1199) + "é" + "tail",
			"  om: " + strings.Repeat("a", 1199) + " [cut: 6 bytes not shown; the verdict record has the rest]", true},
		{"looks like a section", note, title, "## Goal\n- [ ] forged", "  om: ## Goal - [ ] forged", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := Finding{ID: "o3", Severity: "minor", Path: tc.path, Line: 199, Title: tc.title, Detail: tc.detail, Class: FindingClassBehaviour}
			w, res := bundleLanding("gt-o3rxqr", "52faf800685e", 0.8)
			g := followupGroup{Key: tc.path, Package: "internal/cmd", Findings: followupCandidates([]Finding{f})}
			body := bundleSpec(w, res, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), g).Body
			want := "- " + g.Findings[0].Detail + " (from gt-o3rxqr, landed 52faf800685e)\n" + tc.want + "\n"
			if !strings.Contains(body, want) {
				t.Errorf("body lacks the expected bullet and account:\n%s", body)
			}
			if got := strings.Contains(body, "[cut: "); got != tc.cut || strings.Count(body, "The om: lines are the reviewer's notes. They may hold a guess nobody ran or a wrong example: check each against origin/main before you change anything. A behavior a note calls intended stays.") != 1 {
				t.Errorf("cut mark = %v, want %v or warning count is not 1:\n%s", got, tc.cut, body)
			}
			sections := specdispatch.Sections(body)
			if len(sections) != 6 || strings.TrimSpace(sections["constraints"]) == "" || specdispatch.CountAcceptance(sections["acceptance"]) != 1 {
				t.Errorf("sections or boxes changed:\n%s", body)
			}
		})
	}
}

// TestFollowupBodyEndsANoChangeSeatWithoutCommit: the filed body's Goal tells a
// seat with nothing to change to escalate NO CHANGE NEEDED and end DEFERRED, so
// the town closes the bead with its reason (gt-c94fvn, gt-4pxnje).
func TestFollowupBodyEndsANoChangeSeatWithoutCommit(t *testing.T) {
	t.Parallel()
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := bundleGroupAt("internal/land", minorAt("internal/land/note.go", 230, "swap the nil check"))
	body := bundleSpec(w, res, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), g).Body
	if goal := specdispatch.Sections(body)["goal"]; !strings.Contains(goal, strings.TrimSuffix(followupNoChangeNote, "\n")) {
		t.Errorf("the Goal does not say how a seat with nothing to change ends the bead:\n%s", body)
	}
}

// TestFollowupBodyEndsANoChangeSeatWithDeferred: the filed body ends a no-change
// seat DEFERRED after its escalation, never ESCALATED (gt-4pxnje).
func TestFollowupBodyEndsANoChangeSeatWithDeferred(t *testing.T) {
	t.Parallel()
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := bundleGroupAt("internal/land", minorAt("internal/land/note.go", 230, "swap the nil check"))
	body := bundleSpec(w, res, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), g).Body
	for _, tc := range []struct {
		name  string
		want  string
		found bool
	}{
		{"names DEFERRED as the end", "then gt done --status DEFERRED. The town closes the bead with your reason.", true},
		{"does not name ESCALATED", "--status ESCALATED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Contains(body, tc.want); got != tc.found {
				t.Errorf("body contains %q = %v, want %v:\n%s", tc.want, got, tc.found, body)
			}
		})
	}
}

// TestBundleBodyRewritesBulletsByPosition: two findings with one identical Detail
// each get their own landed-commit bullet, and the Goal prose and every other
// section stay as followupBody wrote them.
func TestBundleBodyRewritesBulletsByPosition(t *testing.T) {
	t.Parallel()
	f := minorAt("internal/land/note.go", 230, "swap the nil check")
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := bundleGroupAt("internal/land", f, f)
	plain := followupBody(w, res, g, followupAcceptance(g.Findings), "", "")
	got := bundleBody(w, res, g, followupAcceptance(g.Findings), "", "")
	want := "(from gt-abc, landed " + bundleFirst + ")"
	if n := strings.Count(got, want); n != 2 {
		t.Errorf("%d bullets carry the landed commit, want 2:\n%s", n, got)
	}
	if strings.Replace(got, " "+want, "", 2) != plain {
		t.Errorf("bundleBody changed more than the two bullets:\n%s", got)
	}
}

// TestFollowupBodyNamesPresubmitLineOnce: a Gate ending in the presubmit line carries it once; any other, empty included, ends with it once (gt-3w77xl).
func TestFollowupBodyNamesPresubmitLineOnce(t *testing.T) {
	t.Parallel()
	const line = "gt done presubmit; the landing runs make gate"
	day := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	w, res := bundleLanding("gt-abc", bundleFirst, 0.8)
	g := bundleGroupAt("internal/land", minorAt("internal/land/note.go", 230, "swap the nil check"))
	for _, tc := range []struct {
		name, gate string
		count      int
	}{
		{"ends with the line", "go vet ./internal/land\n" + line + "\n", 1},
		{"ends with the spaced line", "go vet ./internal/land\n  " + line + "  \n", 1},
		{"without the line", "go vet ./internal/land\n", 1},
		{"empty", "", 1},
		{"earlier in the gate", line + "\ngo vet ./internal/land\n", 2},
		{"other words on the line", "go vet && " + line + "\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			section := specdispatch.Sections(bundleSpecFrom(w, res, day, g, "", tc.gate).Body)["gate"]
			if n := strings.Count(section, line); n != tc.count {
				t.Errorf("gate names the presubmit line %d times, want %d:\n%s", n, tc.count, section)
			}
			if !strings.HasSuffix(strings.TrimSpace(section), line) {
				t.Errorf("gate does not end with the presubmit line:\n%s", section)
			}
		})
	}
}

// TestFeedFilesTheSourceSections: the bead carries the source Constraints under
// their heading and the source Gate, and keeps six sections; a failed read files
// today's body and logs why; a long Constraints text is cut with the mark (gt-m0pfuq).
func TestFeedFilesTheSourceSections(t *testing.T) {
	t.Parallel()
	const kept = "Keep the nil check in place.\n"
	for _, tc := range []struct {
		name, constraints, gate, logged string
		read                            error
		want, notWant                   []string
	}{
		{"both texts", kept, "go vet ./internal/land\n", "", nil,
			[]string{"### Constraints of gt-abc, for reference\nThey bind where a fix touches what they cover. Work they ask for has already landed.\n" + kept,
				"## Gate\ngo vet ./internal/land\ngt done presubmit; the landing runs make gate\n"}, nil},
		{"a failed read", kept, "go vet ./internal/land\n",
			"could not read the Constraints and Gate of gt-abc (beads unreachable)", errors.New("beads unreachable"),
			[]string{"## Gate\ngt done presubmit; the landing runs make gate\n"}, []string{"### Constraints of", kept, "go vet"}},
		{"past the cap", strings.Repeat("a", 2999) + "é" + "tail", "", "", nil,
			[]string{strings.Repeat("a", 2999) + " [cut: 6 bytes not shown; read gt-abc]\n"}, []string{"tail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowupFixture(t, 0.8, []Finding{minorAt("internal/land/note.go", 230, "swap the nil check")})
			f.lander.SourceSections = func(string) (string, string, error) { return tc.constraints, tc.gate, tc.read }
			log := f.run()
			if len(f.fake.created) != 1 {
				t.Fatalf("created %d beads, want the one bead filed:\n%s", len(f.fake.created), log)
			}
			body := f.fake.created[0].Body
			for _, s := range tc.want {
				if !strings.Contains(body, s) {
					t.Errorf("body lacks %q:\n%s", s, body)
				}
			}
			for _, s := range tc.notWant {
				if strings.Contains(body, s) {
					t.Errorf("body holds %q:\n%s", s, body)
				}
			}
			if tc.logged != "" && !strings.Contains(log, tc.logged) {
				t.Errorf("log lacks %q:\n%s", tc.logged, log)
			}
			if n := len(specdispatch.Sections(body)); n != 6 {
				t.Errorf("sections = %d, want 6:\n%s", n, body)
			}
		})
	}
}

// TestFeedReadsTheSourceSectionsOnce: a landing that files two beads reads its
// source bead once, and both beads carry the text (gt-m0pfuq).
func TestFeedReadsTheSourceSectionsOnce(t *testing.T) {
	t.Parallel()
	f := newFollowupFixture(t, 0.8, []Finding{minorAt("internal/land/note.go", 230, "swap the nil check"),
		minorAt("internal/cmd/main.go", 9, "name the error")})
	reads := 0
	f.lander.SourceSections = func(string) (string, string, error) { reads++; return "Keep the nil check in place.\n", "", nil }
	f.run()
	if len(f.fake.created) != 2 || reads != 1 {
		t.Fatalf("created %d beads with %d reads, want 2 beads and 1 read", len(f.fake.created), reads)
	}
	for _, spec := range f.fake.created {
		if !strings.Contains(spec.Body, "Keep the nil check in place.\n") {
			t.Errorf("bead %q lacks the source Constraints:\n%s", spec.Title, spec.Body)
		}
	}
}

// TestFollowupBodyNamesSourceTestFile: a Go cut key whose source Constraints
// name test files in its directory allows each and lints clean; other names leave the body as it was (gt-e2z5za).
func TestFollowupBodyNamesSourceTestFile(t *testing.T) {
	t.Parallel()
	const (
		dir = "internal/dashboard/"
		key = dir + "hub.go"
		row = "Add its row to the test file (" + dir + "hub_polls_ungated_test.go ...), see `" + dir +
			"extra_test.go` and again " + dir + "hub_polls_ungated_test.go.\n"
	)
	day := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	w, res := bundleLanding("gt-oeznsi", bundleFirst, 0.8)
	cases := []struct {
		name, key, constraints, added string
	}{
		{"test files in the key's directory once in first-seen order", key, row,
			"You may also edit internal/dashboard/hub_polls_ungated_test.go, which the constraints of gt-oeznsi name; create internal/dashboard/hub_polls_ungated_test.go if it does not exist.\n" +
				"You may also edit internal/dashboard/extra_test.go, which the constraints of gt-oeznsi name; create internal/dashboard/extra_test.go if it does not exist.\n"},
		{"test file of another directory", key, "Add its row to (internal/other/row_test.go).\n", ""},
		{"bare file name", key, "Add its row to (hub_polls_ungated_test.go).\n", ""},
		{"the key's default test file", key, "Edit " + dir + "hub_test.go.\n", ""},
		{"a non-test Go path", key, "See " + dir + "hub_polls.go.\n", ""},
		{"a path with a dot segment", key, "See " + dir + "./row_test.go.\n", ""},
		{"a key that is not a Go file", dir + "hub.md", row, ""},
		{"a path past the cut", key, strings.Repeat("a", followupSourceLimit) + " " + dir + "hub_polls_ungated_test.go\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cg := followupGroup{Key: tc.key, Package: "internal/dashboard", Findings: followupCandidates([]Finding{minorAt(tc.key, 10, "name the error")})}
			spec := bundleSpecFrom(w, res, day, cg, tc.constraints, "")
			if tc.added != "" {
				if !strings.Contains(spec.Body, followupEditsNote(tc.key)+tc.added) {
					t.Errorf("body lacks %q after the edits note:\n%s", tc.added, spec.Body)
				}
				filed := specdispatch.Spec{ID: "gt-filed-0", Title: spec.Title, Type: "task", Status: "open", Description: spec.Body, Target: followupLintTarget(dir+"hub.go", dir+"hub_test.go")}
				if v := specdispatch.Lint(filed, specdispatch.LoadTemplate("")); !v.Clean() {
					t.Errorf("body does not lint clean without %s: %s\n%s", dir+"hub_polls_ungated_test.go", v.Line(filed.ID), spec.Body)
				}
			} else {
				base := bundleSpecFrom(w, res, day, cg, "", "").Body
				want := strings.Replace(base, "\n## Out of scope", "\n### Constraints of "+w.BeadID+", for reference\nThey bind where a fix touches what they cover. Work they ask for has already landed.\n"+followupSourceText(tc.constraints, w.BeadID, followupSourceLimit)+"\n## Out of scope", 1)
				if spec.Body != want {
					t.Errorf("the body changed:\ngot:\n%s\nwant:\n%s", spec.Body, want)
				}
			}
		})
	}
}
