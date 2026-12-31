//go:build !integration

package makegate

import (
	"fmt"
	"strings"
	"testing"
)

// checkCIBrowser reports why dockerfile and recipe are not the ci-browser job
// image: ci-base plus Chromium, installed as root, ending as BASE_USER, built by
// a target that refuses an empty CI_BASE_IMAGE with exit 2.
func checkCIBrowser(dockerfile, recipe string) error {
	var got []string
	for _, in := range parseDockerfile(dockerfile) {
		got = append(got, in.keyword+" "+strings.Join(strings.Fields(in.args), " "))
	}
	run := "apt-get update && apt-get install -y --no-install-recommends chromium fonts-dejavu-core && rm -rf /var/lib/apt/lists/* && chromium --version"
	want := []string{"ARG CI_BASE_IMAGE", "FROM ${CI_BASE_IMAGE}", "ARG BASE_USER=ci", "USER root", "RUN " + run, "USER ${BASE_USER}"}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		return fmt.Errorf("the Dockerfile is\n%s\nwant\n%s", g, w)
	}
	lines := strings.Split(recipe, "\n")
	if len(lines) != 2 {
		return fmt.Errorf("the ci-browser-image recipe has %d lines, want 2", len(lines))
	}
	guard := strings.Join(strings.Fields(lines[0]), " ")
	if !strings.Contains(guard, `test -n "$(CI_BASE_IMAGE)" ||`) || !strings.Contains(guard, `echo "ci-browser-image: CI_BASE_IMAGE is empty`) || !strings.Contains(guard, "exit 2") {
		return fmt.Errorf("the recipe does not refuse an empty CI_BASE_IMAGE first with exit 2: %q", guard)
	}
	const build = `docker build --build-arg CI_BASE_IMAGE="$(CI_BASE_IMAGE)" -t ci-browser:latest deploy/ci-browser`
	if s := strings.Join(strings.Fields(lines[1]), " "); s != build {
		return fmt.Errorf("the recipe builds %q, want %q", s, build)
	}
	return nil
}

// TestCIBrowserImage pins the Dockerfile and recipe; each row removes the
// Chromium install, the empty-base refusal or the last unprivileged user.
func TestCIBrowserImage(t *testing.T) {
	t.Parallel()
	dockerfile := readRepoFile(t, "deploy/ci-browser/Dockerfile")
	lines := recipeLines(readRepoFile(t, "Makefile"), "ci-browser-image")
	recipe := strings.Join(lines, "\n")
	if err := checkCIBrowser(dockerfile, recipe); err != nil {
		t.Fatalf("the shipped files were refused: %v", err)
	}
	rows := []struct {
		file     int // 0 Dockerfile, 1 recipe
		old, new string
	}{
		{0, "apt-get install -y --no-install-recommends chromium fonts-dejavu-core", "true"},
		{0, "chromium --version", "true"},
		{0, "rm -rf /var/lib/apt/lists/*", "true"},
		{0, "USER root\n", ""},
		{0, "USER ${BASE_USER}\n", ""},
		{0, "ARG CI_BASE_IMAGE\n", "ARG CI_BASE_IMAGE=ci-base:latest\n"},
		{1, lines[0] + "\n", ""},
		{1, "exit 2", "exit 0"},
		{1, "ci-browser-image: CI_BASE_IMAGE is empty", "ci-browser-image: base is empty"},
		{1, "-t ci-browser:latest deploy/ci-browser", "-t ci-browser:latest deploy/ci-base"},
		{1, "ci-browser:latest", "ci-browser:dev"},
	}
	for _, r := range rows {
		files := []string{dockerfile, recipe}
		files[r.file] = mutate(t, files[r.file], r.old, r.new)
		if checkCIBrowser(files[0], files[1]) == nil {
			t.Errorf("the check accepted the mutation %q in %s", r.old, []string{"Dockerfile", "recipe"}[r.file])
		}
	}
}
