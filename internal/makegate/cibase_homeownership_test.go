//go:build !integration

package makegate

import (
	"fmt"
	"strings"
	"testing"
)

// ciBaseHomeDirs are the dirs a runner mounts a named volume at; a foreign-owned
// entry copied into an empty volume leaves it unwritable by the job user (gt-n23opk).
var ciBaseHomeDirs = []string{"/home/ci/go", "/home/ci/.cache/go-build", "/home/ci/.npm"}

func ciBaseHomeDirList(dirs []string) string { return strings.Join(dirs, " ") }

func namesAllCIBaseHomeDirs(s string) bool {
	for _, dir := range ciBaseHomeDirs {
		if !strings.Contains(s, dir) {
			return false
		}
	}
	return true
}

// checkCIBaseHomeOwnership reports why a ci-base Dockerfile does not leave the
// home-volume dirs writable by BASE_USER via one RUN step, or nil. One chain must
// install and chown them to BASE_USER, then assign find's output to a variable
// and test it empty, in that order.
func checkCIBaseHomeOwnership(text string) error {
	ins := parseDockerfile(text)
	layer, at, found, last := "", -1, 0, -1
	for i, in := range ins {
		if in.keyword == "USER" {
			last = i
		}
		if in.keyword == "RUN" && namesAllCIBaseHomeDirs(in.args) {
			layer, at, found = in.args, i, found+1
		}
	}
	if found != 1 {
		return fmt.Errorf("%d RUN steps name all three home-volume dirs, want one", found)
	}
	if at > last {
		return fmt.Errorf("the ownership step at line %d is not before the final USER line", ins[at].line)
	}
	created, chowned, assigned, checked := -1, -1, -1, -1
	for i, raw := range strings.Split(layer, "&&") {
		seg := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(seg, `install -d -o "${BASE_USER}" `) && namesAllCIBaseHomeDirs(seg):
			created = i
		case strings.HasPrefix(seg, `chown -R "${BASE_USER}" `) && namesAllCIBaseHomeDirs(seg):
			chowned = i
		case strings.HasPrefix(seg, "out=$(find ") && strings.HasSuffix(seg, ")") &&
			strings.Contains(seg, ` ! -user "${BASE_USER}"`) && namesAllCIBaseHomeDirs(seg):
			assigned = i
		case seg == `test -z "$out"`:
			checked = i
		}
	}
	switch {
	case created < 0:
		return fmt.Errorf(`no install -d -o "${BASE_USER}" of every one of %v`, ciBaseHomeDirs)
	case chowned < 0:
		return fmt.Errorf(`no chown -R "${BASE_USER}" of every one of %v`, ciBaseHomeDirs)
	case assigned < 0:
		return fmt.Errorf("no `out=$(find ...)` over %v kept in a variable", ciBaseHomeDirs)
	case checked < 0:
		return fmt.Errorf(`no test -z "$out" on the variable the find is assigned to`)
	case !(created < chowned && chowned < assigned && assigned < checked):
		return fmt.Errorf("the ownership steps are out of order: install, chown, find, test")
	}
	return nil
}

// ciBaseHomeLayer returns the args of the shipped Dockerfile's one RUN step that
// names all three dirs, so the mutations below edit the shipped text rather than
// a second copy of it kept in a Go constant.
func ciBaseHomeLayer(t *testing.T) string {
	t.Helper()
	for _, in := range parseDockerfile(readCIBaseDockerfile(t)) {
		if in.keyword == "RUN" && namesAllCIBaseHomeDirs(in.args) {
			return in.args
		}
	}
	t.Fatalf("the shipped Dockerfile has no RUN step naming all three of %v", ciBaseHomeDirs)
	return ""
}

// withStep replaces exactly one occurrence of old in the layer, failing when the
// mutation matches nothing so it cannot pass for a check.
func withStep(t *testing.T, layer, old, new string) string {
	t.Helper()
	if n := strings.Count(layer, old); n != 1 {
		t.Fatalf("%q occurs %d times in the ownership RUN, want once", old, n)
	}
	return strings.Replace(layer, old, new, 1)
}

// TestCIBaseDockerfileHomeOwnership checks the step that leaves the home-volume
// dirs writable by the job user; each mutation breaks one requirement and the
// check must refuse it (gt-n23opk).
func TestCIBaseDockerfileHomeOwnership(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	layer := ciBaseHomeLayer(t)
	dirs := ciBaseHomeDirList(ciBaseHomeDirs)
	install := `install -d -o "${BASE_USER}" `
	chown := `chown -R "${BASE_USER}" `
	assign := `out=$(find ` + dirs + ` ! -user "${BASE_USER}")`
	check := `test -z "$out"`
	without := func(i int) string {
		return ciBaseHomeDirList(append(append([]string{}, ciBaseHomeDirs[:i]...), ciBaseHomeDirs[i+1:]...))
	}

	tests := []struct {
		name, old, new, text string // edits the shipped layer, or checks text instead
		wantErr              bool
	}{
		{name: "shipped file"},
		{name: "install omits /home/ci/go", old: install + dirs, new: install + without(0), wantErr: true},
		{name: "chown omits /home/ci/go", old: chown + dirs, new: chown + without(0), wantErr: true},
		{name: "chown omits /home/ci/.cache/go-build", old: chown + dirs, new: chown + without(1), wantErr: true},
		{name: "chown omits /home/ci/.npm", old: chown + dirs, new: chown + without(2), wantErr: true},
		{name: "install owner not BASE_USER", old: install + dirs, new: "install -d -o root " + dirs, wantErr: true},
		{name: "chown owner not BASE_USER", old: chown + dirs, new: "chown -R root " + dirs, wantErr: true},
		{name: "ownership check removed", old: " && " + assign + " && " + check, wantErr: true},
		{name: "find status discarded", old: assign + " && " + check, new: `test -z "$(find ` + dirs + ` ! -user "${BASE_USER}")"`, wantErr: true},
		{name: "test -n instead of -z", old: check, new: `test -n "$out"`, wantErr: true},
		{name: "check test removed", old: " && " + check, wantErr: true},
		{name: "check before find", old: assign + " && " + check, new: check + " && " + assign, wantErr: true},
		{name: "ownership step removed", text: "FROM base\nARG BASE_USER=ci\nUSER root\nUSER ${BASE_USER}\n", wantErr: true},
		{name: "step after the final USER line", text: "FROM base\nARG BASE_USER=ci\nUSER root\nUSER ${BASE_USER}\nRUN " + layer + "\n", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text
			if text == "" {
				text = shipped
				if tc.old != "" {
					text = "FROM base\nARG BASE_USER=ci\nUSER root\nRUN " + withStep(t, layer, tc.old, tc.new) + "\nUSER ${BASE_USER}\n"
				}
			}
			if err := checkCIBaseHomeOwnership(text); (err != nil) != tc.wantErr {
				t.Fatalf("checkCIBaseHomeOwnership error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
