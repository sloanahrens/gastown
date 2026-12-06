package session

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/hooks"
	"github.com/steveyegge/gastown/internal/promptstamp"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// runtimeEntry is one extracted archive member: its body and tar mode.
type runtimeEntry struct {
	body string
	mode int64
}

func untarRuntime(t *testing.T, data []byte) map[string]runtimeEntry {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]runtimeEntry{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = runtimeEntry{body: string(body), mode: h.Mode}
	}
}

// extractRuntime writes the archive's members under root the way the sandbox's
// `tar xzf … -C root` does, so a test reads the layout the seat meets instead
// of one it builds itself (gt-mgh2ga). A header the builder does not emit fails
// the test rather than landing as a shape the sandbox would not produce.
func extractRuntime(t *testing.T, data []byte, root string) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(h.Mode).Perm()); err != nil {
				t.Fatal(err)
			}
		case tar.TypeReg:
			body, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, body, os.FileMode(h.Mode).Perm()); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("archive member %s has type %q, which this extraction does not write", h.Name, h.Typeflag)
		}
	}
}

// The sandbox copy of the system prompt ends with the rule that keeps a
// placeholder out of the conversation.
func TestBuildRuntimeArchiveAppendsTheSandboxNoteToThePrompt(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	data, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	prompt := untarRuntime(t, data)["gt/"+openshellTestRig+"/polecats/.claude/system-prompt-"+openshellTestPolecat+".md"].body
	if !strings.HasPrefix(prompt, "town at ") {
		t.Fatalf("the polecat's own prompt is missing from the sandbox prompt:\n%s", prompt)
	}
	if !strings.HasSuffix(prompt, sandboxPromptNote) {
		t.Errorf("the sandbox note must follow the polecat's own prompt and end it:\n%s", prompt)
	}
}

func TestBuildRuntimeArchiveHoldsTheRenderedSettingsAndPrompt(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	data, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	got := untarRuntime(t, data)
	dir := "gt/" + openshellTestRig + "/polecats/.claude/"
	if len(got) != 8 {
		t.Fatalf("archive entries = %v, want .claude.json, .gitconfig, .githelper, settings.json, the system prompt, %s/, %s and %s", got, runtimeTaskDir, runtimeTaskFile, runtimeModeFile)
	}
	if !strings.Contains(got[dir+"settings.json"].body, "/usr/local/bin/gt prime --hook") {
		t.Errorf("settings.json was not rendered for the sandbox:\n%s", got[dir+"settings.json"].body)
	}
	if prompt := got[dir+"system-prompt-"+openshellTestPolecat+".md"].body; !strings.HasPrefix(prompt, "town at /sandbox/gt/mayor\n") {
		t.Errorf("system prompt = %q, want the town root rewritten", prompt)
	}
}

// A polecat without its system prompt file fails the build and the error names
// the file: a polecat must not start with none of its policy (gt-uoo5j).
func TestBuildRuntimeArchiveFailsWithoutAPromptNamingTheFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	claudeDir := filepath.Join(town, openshellTestRig, "polecats", ".claude")
	promptName := "system-prompt-" + openshellTestPolecat + ".md"
	if err := os.Remove(filepath.Join(claudeDir, promptName)); err != nil {
		t.Fatal(err)
	}
	_, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
	if err == nil {
		t.Fatal("buildRuntimeArchiveLogging without a system prompt = nil error; the polecat would start with none of its policy")
	}
	if !strings.Contains(err.Error(), promptName) {
		t.Errorf("error does not name the missing file %s: %v", promptName, err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error does not wrap the not-exist cause: %v", err)
	}
}

// The uploaded prompt's hash line is the hash of the bytes the archive carries:
// the town root rewritten and the sandbox note appended, not the file as written.
func TestBuildRuntimeArchiveLogsTheHashOfTheUploadedPrompt(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	claudeDir := filepath.Join(town, openshellTestRig, "polecats", ".claude")
	raw, err := os.ReadFile(filepath.Join(claudeDir, "system-prompt-"+openshellTestPolecat+".md"))
	if err != nil {
		t.Fatal(err)
	}
	// The real build, with its spawn log captured: the line it writes must be
	// the hash of the entry it put in the archive, read back from the archive.
	var logged bytes.Buffer
	data, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, &logged, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	uploaded := untarRuntime(t, data)["gt/"+openshellTestRig+"/polecats/.claude/system-prompt-"+openshellTestPolecat+".md"].body
	want := RewriteTownRoot(string(raw), town, sandboxTownRoot) + sandboxPromptNote
	if uploaded != want {
		t.Fatalf("uploaded prompt is not the rewritten prompt with the sandbox note:\n%s", uploaded)
	}
	sum := sha256.Sum256([]byte(uploaded))
	line := "system prompt " + openshellTestPolecat + ": " + strconv.Itoa(len(uploaded)) + " bytes sha256 " + hex.EncodeToString(sum[:]) + "\n"
	if logged.String() != line {
		t.Errorf("spawn log = %q, want the hash of the uploaded entry %q", logged.String(), line)
	}
}

func TestBuildRuntimeArchiveFailsWithoutSettings(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	claudeDir := filepath.Join(town, openshellTestRig, "polecats", ".claude")
	if err := os.Remove(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{}); err == nil {
		t.Fatal("buildRuntimeArchiveLogging without settings.json = nil error; the agent command names that file")
	}
}

// A prompt that exists but cannot be read stops the archive; only a missing
// one is skipped.
func TestBuildRuntimeArchiveReportsAnUnreadablePrompt(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	prompt := filepath.Join(town, openshellTestRig, "polecats", ".claude", "system-prompt-"+openshellTestPolecat+".md")
	if err := os.Remove(prompt); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(prompt, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{}); err == nil {
		t.Fatal("buildRuntimeArchiveLogging with a directory for the system prompt = nil error")
	}
}

// Settings that do not render stop the archive rather than upload a
// half-rendered file.
func TestBuildRuntimeArchiveReportsSettingsThatDoNotRender(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	writeOpenshellFile(t, filepath.Join(town, openshellTestRig, "polecats", ".claude", "settings.json"), "{not json")
	if _, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{}); err == nil {
		t.Fatal("buildRuntimeArchiveLogging with invalid settings JSON = nil error")
	}
}

// A rig or polecat name that is not one path component must not reach the
// host settings path or the tar entry names.
func TestBuildRuntimeArchiveRefusesTraversalInRigOrPolecat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rig     string
		polecat string
	}{
		{"rig dotdot", "..", openshellTestPolecat},
		{"rig traversal", "../escape", openshellTestPolecat},
		{"rig separator", "a/b", openshellTestPolecat},
		{"polecat dotdot", openshellTestRig, ".."},
		{"polecat traversal", openshellTestRig, "../escape"},
		{"polecat backslash", openshellTestRig, `a\b`},
		{"empty polecat", openshellTestRig, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			spec := openshellSpawn(town, work)
			spec.Rig, spec.Polecat = tc.rig, tc.polecat
			_, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
			if err == nil || !strings.Contains(err.Error(), "not a single path segment") {
				t.Fatalf("buildRuntimeArchiveLogging with rig=%q polecat=%q: err=%v, want a path-segment refusal", tc.rig, tc.polecat, err)
			}
		})
	}
}

// A polecat whose settings are missing must stop Prepare before the branch is
// pushed or any sandbox exists.
func TestOpenShellPrepareWithoutSettingsTouchesNothing(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	if err := os.Remove(filepath.Join(town, openshellTestRig, "polecats", ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	fake := &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}}
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err == nil {
		t.Fatal("Prepare = nil error without settings.json")
	}
	if len(*pushes) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("pushes=%v calls=%q; a bad polecat must touch nothing", *pushes, fake.Calls())
	}
}

// A fresh sandbox stops at Claude Code's theme picker unless ~/.claude.json
// says onboarding is done; the worktree must be trusted too (sling 7).
func TestBuildRuntimeArchiveSeedsClaudeJSONForTheSandboxWorktree(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	spec := openshellSpawn(town, work)
	data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	entry, ok := untarRuntime(t, data)[".claude.json"]
	if !ok {
		t.Fatal("the archive has no .claude.json")
	}
	body := entry.body
	rel, err := sandboxRel(spec)
	if err != nil {
		t.Fatalf("sandboxRel: %v", err)
	}
	wantWorkDir := path.Join(sandboxTownRoot, rel)
	var cfg struct {
		Onboarded bool   `json:"hasCompletedOnboarding"`
		Theme     string `json:"theme"`
		Projects  map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatalf(".claude.json is not JSON: %v\n%s", err, body)
	}
	if !cfg.Onboarded || cfg.Theme != "dark" {
		t.Errorf("onboarded=%v theme=%q, want onboarding done and the dark theme", cfg.Onboarded, cfg.Theme)
	}
	if len(cfg.Projects) != 1 || !cfg.Projects[wantWorkDir].Trusted {
		t.Errorf("projects = %v, want exactly %s trusted", cfg.Projects, wantWorkDir)
	}
	if entry.mode != 0o600 {
		t.Errorf(".claude.json mode = %#o, want 0600", entry.mode)
	}
	if strings.Contains(body, town) || strings.Contains(body, "/Users/") {
		t.Errorf(".claude.json names a host path:\n%s", body)
	}
}

// Plain git (and gt done's push) must authenticate inside a sandbox with nothing
// secret in a file: the credential helper reads the token from the environment
// when git asks, and git config prints no token (sling 10, 2026-10-23: the agent
// hit a git auth error and dumped the environment to find out why).
func TestBuildRuntimeArchiveGivesGitACredentialHelperAndNoSecret(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	data, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	got := untarRuntime(t, data)

	cfgEntry, ok := got[".gitconfig"]
	if !ok {
		t.Fatal("the archive has no .gitconfig")
	}
	cfg := cfgEntry.body
	for _, want := range []string{"name = " + openshellTestPolecat, "email = " + openshellTestGitEmail, "helper = /sandbox/.githelper"} {
		if !strings.Contains(cfg, want) {
			t.Errorf(".gitconfig lacks %q:\n%s", want, cfg)
		}
	}
	helperEntry, ok := got[".githelper"]
	if !ok {
		t.Fatal("the archive has no .githelper")
	}
	helper := helperEntry.body
	if helperEntry.mode&0o111 == 0 {
		t.Errorf(".githelper mode = %o, want executable (git runs it as a program)", helperEntry.mode)
	}
	if !strings.HasPrefix(helper, "#!/bin/sh\n") || !strings.Contains(helper, `"password=$FORGEJO_TOKEN"`) {
		t.Errorf(".githelper does not read the token from the environment:\n%s", helper)
	}
	for name, body := range map[string]string{".gitconfig": cfg, ".githelper": helper} {
		if strings.Contains(body, "openshell:resolve") || strings.Contains(strings.ToLower(body), "authorization") {
			t.Errorf("%s holds a credential or an auth header:\n%s", name, body)
		}
	}
}

// The helper answers only for the Forgejo host the clone URL names, so the token
// placeholder never goes to another host's credential prompt. The behaviour (a
// request for github.com prints nothing) is replayed in a sandbox by replay.sh;
// here the generated script is pinned to the host and the early exit.
func TestGitHelperScriptAnswersOnlyForTheForgejoHost(t *testing.T) {
	t.Parallel()
	script := gitHelperScript("host.docker.internal:3000")
	for _, want := range []string{
		`[ "$1" = get ] || exit 0`,
		`case "$line" in host=*) host=${line#host=} ;; esac`,
		`[ "$host" = "host.docker.internal:3000" ] || exit 0`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the helper lacks %q:\n%s", want, script)
		}
	}
	// The credentials are printed only after the host check and the token check.
	hostCheck := strings.Index(script, `[ "$host" = "host.docker.internal:3000" ] || exit 0`)
	tokenCheck := strings.Index(script, `[ -n "$FORGEJO_TOKEN" ] || exit 0`)
	password := strings.Index(script, `echo "password=$FORGEJO_TOKEN"`)
	if hostCheck < 0 || tokenCheck < 0 || password < 0 || hostCheck > password || tokenCheck > password {
		t.Errorf("credentials must follow the host check and the token check (host at %d, token at %d, password at %d):\n%s", hostCheck, tokenCheck, password, script)
	}
}

func TestRepoHostIsTheCloneURLsHostAndPort(t *testing.T) {
	t.Parallel()
	if got, err := SandboxRepoHost("http://host.docker.internal:3000/owner/gastown.git"); err != nil || got != "host.docker.internal:3000" {
		t.Errorf("SandboxRepoHost = %q, %v; want host.docker.internal:3000", got, err)
	}
	for _, bad := range []string{"", "not a url", "http:///no-host", `http://evil"; rm -rf /;:3000/x`, "http://a b:3000/x", "http://host:3000:1/x", "http://ho$(id)st:3000/x", "http://host:99999999/x", "http://-host:3000/x", "http://a..b:3000/x", "http://[fd00::1]:3000/x"} {
		if got, err := SandboxRepoHost(bad); err == nil {
			t.Errorf("SandboxRepoHost(%q) = %q, nil; want an error (the host goes into the helper script)", bad, got)
		}
	}
}

// Commits in a sandbox carry the host's global email, as host polecats' do; the
// polecat@… form stands in when the host has none.
func TestSandboxGitConfigUsesTheHostEmailAndFallsBack(t *testing.T) {
	t.Parallel()
	if cfg := sandboxGitConfig("ace", "dev@example.test"); !strings.Contains(cfg, "email = dev@example.test") || !strings.Contains(cfg, "name = ace") {
		t.Errorf("config does not carry the host email and the polecat name:\n%s", cfg)
	}
	if cfg := sandboxGitConfig("ace", ""); !strings.Contains(cfg, "email = ace@gastown.local") {
		t.Errorf("config does not fall back to ace@gastown.local when the host has no email:\n%s", cfg)
	}
}

func TestSandboxGitConfigRefusesAnUnsafeEmail(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"a b@example.test", "x@example.test\n[core]", "x@exa\"mple.test", "<x@example.test>", "no-at-sign"} {
		if cfg := sandboxGitConfig("ace", bad); strings.Contains(cfg, bad) || !strings.Contains(cfg, "email = ace@gastown.local") {
			t.Errorf("email %q reached .gitconfig or the fallback was not used:\n%s", bad, cfg)
		}
	}
}

func TestGitEmailFromTrimsTheAnswerAndTreatsAFailureAsUnset(t *testing.T) {
	t.Parallel()
	var asked []string
	got := gitEmailFrom(func(name string, args ...string) ([]byte, error) {
		asked = append([]string{name}, args...)
		return []byte("dev@example.test\n"), nil
	})
	if got != "dev@example.test" || strings.Join(asked, " ") != "git config --global user.email" {
		t.Errorf("gitEmailFrom = %q after asking %v", got, asked)
	}
	if got := gitEmailFrom(func(string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }); got != "" {
		t.Errorf("gitEmailFrom after a git failure = %q, want empty (unset)", got)
	}
}

// openshellPromptRender is the renderer the archive tests pass in. It writes the host's prompt file
// to path the way the real renderer does: the host text for a host target, and for a sandbox target
// the host town root rewritten and the sandbox note appended (gt-uvwi6). The host file is the one
// beside the sandbox/ directory path sits in.
func openshellPromptRender(_, townRoot, _, _, path string, target config.SystemPromptTarget) error {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), filepath.Base(path)))
	if err != nil {
		return err
	}
	text := string(raw)
	if target.Sandbox {
		text = RewriteTownRoot(text, townRoot, target.SandboxTownRoot) + target.Note
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

// The tar entry, the file the host rendered and the logged hash are the same bytes: the upload copies
// the render verbatim, so nothing between the render and the archive can change the prompt (gt-uvwi6).
func TestBuildRuntimeArchiveUploadsTheRenderedPromptVerbatim(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	var logged bytes.Buffer
	data, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, &logged, openshellPromptRender, nil, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	rendered, err := os.ReadFile(filepath.Join(town, openshellTestRig, "polecats", ".claude", "sandbox", "system-prompt-"+openshellTestPolecat+".md"))
	if err != nil {
		t.Fatalf("rendered sandbox prompt not on disk: %v", err)
	}
	uploaded := untarRuntime(t, data)["gt/"+openshellTestRig+"/polecats/.claude/system-prompt-"+openshellTestPolecat+".md"].body
	if uploaded != string(rendered) {
		t.Fatalf("tar entry is not the rendered file byte for byte:\n%.400s", uploaded)
	}
	sum := sha256.Sum256(rendered)
	line := "system prompt " + openshellTestPolecat + ": " + strconv.Itoa(len(rendered)) + " bytes sha256 " + hex.EncodeToString(sum[:]) + "\n"
	if logged.String() != line {
		t.Errorf("logged hash = %q, want the hash of the rendered file %q", logged.String(), line)
	}
}

// With no renderer installed the prompt cannot be rendered, so the build refuses and names the file:
// the polecat would otherwise start with none of its policy (gt-uvwi6, gt-uoo5j).
func TestBuildRuntimeArchiveRefusesWithoutAPromptRendererNamingTheFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	_, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, nil, nil, sandboxTracker{})
	if err == nil {
		t.Fatal("buildRuntimeArchiveLogging with no renderer = nil error; the polecat would start with none of its policy")
	}
	if !strings.Contains(err.Error(), "system-prompt-"+openshellTestPolecat+".md") {
		t.Errorf("error does not name the prompt file: %v", err)
	}
}

// A render that fails refuses the build, names the prompt file and keeps the cause (gt-uvwi6).
func TestBuildRuntimeArchiveFailsWhenThePromptWillNotRenderNamingTheFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	cause := errors.New("template unavailable")
	fail := func(_, _, _, _, _ string, _ config.SystemPromptTarget) error { return cause }
	_, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, fail, nil, sandboxTracker{})
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want the render failure wrapped", err)
	}
	if !strings.Contains(err.Error(), "system-prompt-"+openshellTestPolecat+".md") {
		t.Errorf("error does not name the prompt file: %v", err)
	}
}

// A renderer that reports success but leaves no file cannot be uploaded: the build refuses and names the
// file, rather than uploading an empty or missing prompt (gt-uvwi6).
func TestBuildRuntimeArchiveRefusesARenderThatWritesNoFileNamingTheFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	silent := func(_, _, _, _, _ string, _ config.SystemPromptTarget) error { return nil }
	_, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, silent, nil, sandboxTracker{})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want the missing rendered file wrapped", err)
	}
	if !strings.Contains(err.Error(), "system-prompt-"+openshellTestPolecat+".md") {
		t.Errorf("error does not name the prompt file: %v", err)
	}
}

// A file where the sandbox render directory must go stops the render before it starts: the build refuses,
// names the prompt file and keeps the cause (gt-uvwi6).
func TestBuildRuntimeArchiveRefusesWhenTheRenderDirectoryCannotBeMade(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	claudeDir := filepath.Join(town, openshellTestRig, "polecats", ".claude")
	if err := os.WriteFile(filepath.Join(claudeDir, "sandbox"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	rendered := false
	render := func(_, _, _, _, _ string, _ config.SystemPromptTarget) error { rendered = true; return nil }
	_, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, render, nil, sandboxTracker{})
	if err == nil {
		t.Fatal("buildRuntimeArchiveLogging with no render directory = nil error")
	}
	if rendered {
		t.Error("the prompt was rendered although its directory could not be made")
	}
	if !strings.Contains(err.Error(), "system-prompt-"+openshellTestPolecat+".md") {
		t.Errorf("error does not name the prompt file: %v", err)
	}
}

// A store that cannot be written is logged in the spawn log, and the archive is
// still built: the prompt store never fails a spawn (gt-js6di).
func TestBuildRuntimeArchiveSurvivesAStoreFailure(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	// A file where the store directory should be makes the store fail.
	if err := os.MkdirAll(filepath.Join(town, ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, polecatPromptDir), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	if _, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, &logged, openshellPromptRender, nil, sandboxTracker{}); err != nil {
		t.Fatalf("a store failure failed the spawn: %v", err)
	}
	if !strings.Contains(logged.String(), "system prompt store "+openshellTestPolecat+":") {
		t.Errorf("the store failure is not in the spawn log:\n%s", logged.String())
	}
}

// fakePromptComments records the comments a spawn posts on a work bead.
type fakePromptComments struct {
	calls []promptCommentCall
	err   error
}

// promptCommentCall is one recorded comment: its bead, author and text.
type promptCommentCall struct{ id, author, text string }

func (f *fakePromptComments) AddCommentAs(id, author, comment string) error {
	f.calls = append(f.calls, promptCommentCall{id: id, author: author, text: comment})
	return f.err
}

// A polecat spawn with a work bead stamps the stored prompt's hash on it, so a
// landing's rejection is joined to the prompt version its author had (gt-2lu00).
func TestBuildRuntimeArchiveStampsTheStoredPromptOnTheWorkBead(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	spec := openshellSpawn(town, work)
	spec.WorkBeadID = "gt-2lu00"
	comments := &fakePromptComments{}
	data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, comments, sandboxTracker{})
	if err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	prompt := untarRuntime(t, data)["gt/"+openshellTestRig+"/polecats/.claude/system-prompt-"+openshellTestPolecat+".md"].body
	sum := sha256.Sum256([]byte(prompt))
	stored := filepath.Join(town, polecatPromptDir, hex.EncodeToString(sum[:])+".md")
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("the comment would name a prompt the store does not hold: %v", err)
	}
	want := promptstamp.Format(hex.EncodeToString(sum[:]), len(prompt))
	if len(comments.calls) != 1 {
		t.Fatalf("comments = %v, want exactly one", comments.calls)
	}
	got := comments.calls[0]
	if got.id != spec.WorkBeadID || got.text != want {
		t.Errorf("comment = %+v, want id %q text %q", got, spec.WorkBeadID, want)
	}
	if wantAuthor := openshellTestRig + "/polecats/" + openshellTestPolecat; got.author != wantAuthor {
		t.Errorf("comment author = %q, want the polecat's actor %q", got.author, wantAuthor)
	}
}

// A spawn of a polecat that was slung no bead has nothing to stamp, so it posts
// no comment (gt-2lu00).
func TestBuildRuntimeArchiveStampsNothingWithoutAWorkBead(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	comments := &fakePromptComments{}
	if _, err := buildRuntimeArchiveLogging(openshellSpawn(town, work), openshellTestGitEmail, io.Discard, openshellPromptRender, comments, sandboxTracker{}); err != nil {
		t.Fatalf("buildRuntimeArchiveLogging: %v", err)
	}
	if len(comments.calls) != 0 {
		t.Errorf("comments = %v, want none without a work bead", comments.calls)
	}
}

// A build with no commenter posts nothing and says nothing about a comment,
// which is what lets a caller that does not stamp a bead pass nil (gt-2lu00).
// The stamp is skipped before it reaches the store: without that guard the nil
// store is called and the build panics, so this test reds when the skip goes.
// The log is compared whole so the silence is a log with no comment line in it,
// not an empty buffer that would satisfy a search for any line (gt-n7wny).
func TestBuildRuntimeArchiveStampsNothingWithoutACommenter(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	spec := openshellSpawn(town, work)
	spec.WorkBeadID = "gt-2lu00"
	var logged bytes.Buffer
	data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, &logged, openshellPromptRender, nil, sandboxTracker{})
	if err != nil || len(data) == 0 {
		t.Fatalf("buildRuntimeArchiveLogging with no commenter: %v", err)
	}
	uploaded := untarRuntime(t, data)["gt/"+spec.Rig+"/polecats/.claude/system-prompt-"+spec.Polecat+".md"].body
	sum := sha256.Sum256([]byte(uploaded))
	want := "system prompt " + spec.Polecat + ": " + strconv.Itoa(len(uploaded)) + " bytes sha256 " + hex.EncodeToString(sum[:]) + "\n"
	if logged.String() != want {
		t.Errorf("spawn log = %q, want the prompt line alone, %q", logged.String(), want)
	}
}

// A comment that fails is logged in the spawn log and never fails the spawn
// (gt-2lu00).
func TestBuildRuntimeArchiveLogsACommentFailureAndStillBuilds(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	spec := openshellSpawn(town, work)
	spec.WorkBeadID = "gt-2lu00"
	comments := &fakePromptComments{err: errors.New("dolt unreachable")}
	var logged bytes.Buffer
	data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, &logged, openshellPromptRender, comments, sandboxTracker{})
	if err != nil || len(data) == 0 {
		t.Fatalf("a comment failure failed the spawn: %v", err)
	}
	if !strings.Contains(logged.String(), "system prompt comment "+spec.WorkBeadID+":") ||
		!strings.Contains(logged.String(), "dolt unreachable") {
		t.Errorf("the comment failure is not in the spawn log:\n%s", logged.String())
	}
}

// A prompt the store refused is not stamped: the comment would name a hash the
// store holds nothing under (gt-2lu00).
func TestBuildRuntimeArchiveStampsNothingWhenThePromptStoreFails(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	if err := os.MkdirAll(filepath.Join(town, ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, polecatPromptDir), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := openshellSpawn(town, work)
	spec.WorkBeadID = "gt-2lu00"
	comments := &fakePromptComments{}
	if _, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, comments, sandboxTracker{}); err != nil {
		t.Fatalf("a store failure failed the spawn: %v", err)
	}
	if len(comments.calls) != 0 {
		t.Errorf("comments = %v, want none when the prompt was not stored", comments.calls)
	}
}

// A spawn that carries task text stages it at .gt/task/TASK.md in a directory
// the archive creates, with the file-mode marker beside it. The file is
// read-only but readable by every account in the sandbox, since the seat reads
// it and never writes it (gt-0ne2hw). A spawn with no or empty task text is
// refused: every sandbox seat reads its assignment from TASK.md alone
// (gt-vcvu51, gt-9olxox).
func TestRuntimeArchiveStagesTheTaskFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	const taskText = "## Goal\n\nFinish the hooked bead (gt-0ne2hw).\n"
	wantEntries := func() map[string]int64 {
		claudeDir := "gt/" + openshellTestRig + "/polecats/.claude/"
		return map[string]int64{
			".claude.json":              0o600,
			".gitconfig":                0o644,
			".githelper":                0o755,
			claudeDir + "settings.json": 0o644,
			claudeDir + "system-prompt-" + openshellTestPolecat + ".md": 0o644,
			path.Dir(runtimeTaskFile) + "/":                             0o755,
			runtimeTaskFile:                                             0o444,
			runtimeModeFile:                                             0o444,
		}
	}
	cases := []struct {
		name string
		task []byte
	}{
		{name: "task text", task: []byte(taskText)},
		{name: "no task text", task: nil},
		{name: "empty task text", task: []byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := openshellSpawn(town, work)
			spec.TaskFile = tc.task
			if len(tc.task) == 0 {
				if _, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{}); err == nil {
					t.Fatal("buildRuntimeArchiveLogging with no task text = nil error; the seat would read no assignment")
				}
				return
			}
			entries := untarRuntime(t, openshellArchiveBytes(t, spec, sandboxTracker{}))
			want := wantEntries()
			if len(entries) != len(want) {
				t.Fatalf("archive entries = %v, want %v", entries, want)
			}
			for name, mode := range want {
				entry, ok := entries[name]
				if !ok {
					t.Errorf("the archive stages no %s", name)
					continue
				}
				if entry.mode != mode {
					t.Errorf("%s mode = %o, want %o", name, entry.mode, mode)
				}
			}
			for name := range entries {
				if _, ok := want[name]; !ok {
					t.Errorf("the archive stages %s, want only %v", name, want)
				}
			}
			entry, ok := entries[runtimeTaskFile]
			if !ok {
				return
			}
			if entry.body != taskText {
				t.Errorf("%s = %q, want exactly the spec's task text", runtimeTaskFile, entry.body)
			}
		})
	}
}

// A spawn that carries the bead's description as a waiver stages it at
// .gt/task/DELETES_BY_SPEC.md; an empty one stages no waiver entry, while the
// task text and the file-mode marker every spawn stages stay (gt-btubsc).
func TestRuntimeArchiveStagesTheWaiverFile(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	const waiverText = "The bead's description, carrying the deletes-by-spec claim (gt-btubsc).\n"
	cases := []struct {
		name      string
		waiver    []byte
		wantEntry bool
	}{
		{name: "waiver text", waiver: []byte(waiverText), wantEntry: true},
		{name: "empty waiver text", waiver: []byte{}},
	}
	for _, tc := range cases {
		// Not parallel: the subtests share one town and render the same
		// system prompt into it.
		t.Run(tc.name, func(t *testing.T) {
			spec := openshellSpawn(town, work)
			spec.WaiverFile = tc.waiver
			entries := untarRuntime(t, openshellArchiveBytes(t, spec, sandboxTracker{}))

			entry, ok := entries[runtimeWaiverFile]
			if ok != tc.wantEntry {
				t.Fatalf("the archive stages %s = %v, want %v", runtimeWaiverFile, ok, tc.wantEntry)
			}
			if task, ok := entries[runtimeTaskFile]; !ok {
				t.Errorf("the archive stages no %s", runtimeTaskFile)
			} else if task.body != openshellTestTaskFile {
				t.Errorf("%s = %q, want the shared task text", runtimeTaskFile, task.body)
			}
			if marker, ok := entries[runtimeModeFile]; !ok {
				t.Errorf("the archive stages no %s", runtimeModeFile)
			} else if marker.body != taskfile.ModeFiles {
				t.Errorf("%s = %q, want %q", runtimeModeFile, marker.body, taskfile.ModeFiles)
			}
			if _, dirOK := entries[runtimeTaskDir+"/"]; !dirOK {
				t.Errorf("the archive stages no %s/", runtimeTaskDir)
			}
			if !tc.wantEntry {
				return
			}
			if entry.body != waiverText {
				t.Errorf("%s = %q, want exactly the spec's waiver text", runtimeWaiverFile, entry.body)
			}
			if entry.mode != 0o444 {
				t.Errorf("%s mode = %o, want 444", runtimeWaiverFile, entry.mode)
			}
		})
	}
}

// Every sandbox spawn's archive carries .gt/task/MODE with ModeFiles, whatever
// the profile's bead access says: the seat learns its bead access from the
// archive alone and asks no bead (gt-3qkaws). The value "dolt" has had no route
// to Dolt since gt-cgtvb8, so a seat spawned that way could not work
// (gt-9olxox). The marker's body is the one taskfile.FileMode reads as true.
func TestNoBeadAccessRuntimeArchiveStagesTheFileModeMarker(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	const taskText = "## Goal\n\nFinish the hooked bead (gt-3qkaws).\n"
	cases := []struct {
		name       string
		beadAccess string
	}{
		{name: "files mode", beadAccess: config.SandboxBeadAccessFiles},
		{name: "dolt mode", beadAccess: config.SandboxBeadAccessDolt},
		{name: "unset bead access"},
	}
	for _, tc := range cases {
		// Not parallel: the subtests share one town and render the same
		// system prompt into it.
		t.Run(tc.name, func(t *testing.T) {
			spec := openshellSpawn(town, work)
			spec.Profile = Profile{BeadAccess: tc.beadAccess}
			spec.TaskFile = []byte(taskText)
			archive := openshellArchiveBytes(t, spec, sandboxTracker{})
			entries := untarRuntime(t, archive)

			marker, ok := entries[runtimeModeFile]
			if !ok {
				t.Fatalf("the archive stages no %s; a %q profile's seat would read dolt mode", runtimeModeFile, tc.beadAccess)
			}
			if marker.body != taskfile.ModeFiles {
				t.Errorf("%s = %q, want %q", runtimeModeFile, marker.body, taskfile.ModeFiles)
			}
			if marker.mode != 0o444 {
				t.Errorf("%s mode = %o, want 444", runtimeModeFile, marker.mode)
			}
			if _, dirOK := entries[runtimeTaskDir+"/"]; !dirOK {
				t.Errorf("the archive stages no %s/", runtimeTaskDir)
			}
			// The marker the archive stages is the one the seat's reader finds
			// where the archive extracts it.
			root := t.TempDir()
			extractRuntime(t, archive, root)
			if got := taskfile.FileMode(filepath.Join(root, runtimeTaskDir)); !got {
				t.Errorf("FileMode on the extracted %s = false, want true", runtimeTaskDir)
			}
		})
	}
}

// A sandbox spawn with no task text is refused, whatever its profile's bead
// access says: its seat reads its assignment from TASK.md alone, so it could
// neither read its work nor escalate. The refusal names the seat and its work
// bead, builds no archive, and comes before the prompt is rendered or stamped
// on the bead (gt-vcvu51, gt-9olxox).
func TestNoBeadAccessRuntimeArchiveRefusesASeatWithoutATaskFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		beadAccess string
		task       []byte
		bead       string
		wantWork   string
	}{
		{name: "files mode no task text", beadAccess: config.SandboxBeadAccessFiles, bead: "gt-vcvu51", wantWork: "work bead gt-vcvu51"},
		{name: "dolt mode no task text", beadAccess: config.SandboxBeadAccessDolt, bead: "gt-vcvu51", wantWork: "work bead gt-vcvu51"},
		{name: "unset bead access no task text", bead: "gt-vcvu51", wantWork: "work bead gt-vcvu51"},
		{name: "empty task text", beadAccess: config.SandboxBeadAccessFiles, task: []byte{}, bead: "gt-vcvu51", wantWork: "work bead gt-vcvu51"},
		{name: "no work bead", beadAccess: config.SandboxBeadAccessDolt, wantWork: "no work bead"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			spec := openshellSpawn(town, work)
			spec.Profile = Profile{BeadAccess: tc.beadAccess}
			spec.TaskFile = tc.task
			spec.WorkBeadID = tc.bead
			rendered := false
			render := func(_, _, _, _, _ string, _ config.SystemPromptTarget) error { rendered = true; return nil }
			comments := &fakePromptComments{}
			data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, render, comments, sandboxTracker{})
			if err == nil {
				t.Fatalf("buildRuntimeArchiveLogging with no task file = %d bytes and nil error; the seat would read no assignment", len(data))
			}
			if data != nil {
				t.Errorf("the refused build returned %d bytes, want no archive", len(data))
			}
			for _, want := range []string{openshellTestRig + "/" + openshellTestPolecat, tc.wantWork} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to name %q", err, want)
				}
			}
			if rendered {
				t.Error("the system prompt was rendered before the refusal")
			}
			if len(comments.calls) != 0 {
				t.Errorf("comments = %v, want none before the refusal", comments.calls)
			}
		})
	}
}

// Prepare stages the file-mode marker for every sandbox seat, whatever the
// profile the backend was built with says: every sandbox spawn is files mode
// (gt-3qkaws, gt-9olxox).
func TestNoBeadAccessPrepareStagesTheFileModeMarker(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		beadAccess string
	}{
		{name: "files profile", beadAccess: config.SandboxBeadAccessFiles},
		{name: "dolt profile", beadAccess: config.SandboxBeadAccessDolt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			town, work := openshellTown(t)
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			profile := openshellTestProfile
			profile.BeadAccess = tc.beadAccess
			b, _ := openshellTestBackend(town, profile, fake)

			// The staging directory is removed before Prepare returns, so the
			// test reads the archive while the upload runs.
			var uploaded []byte
			run := b.cli.Run
			b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
				if len(argv) > 2 && argv[2] == "upload" && filepath.Base(argv[len(argv)-2]) == runtimeArchiveName {
					data, err := os.ReadFile(argv[len(argv)-2])
					if err != nil {
						return nil, nil, fmt.Errorf("reading the staged runtime archive: %w", err)
					}
					uploaded = data
				}
				return run(ctx, argv, stdin, env)
			}
			spawn := openshellSpawn(town, work)
			spawn.TaskFile = []byte("## Goal\n\nFinish the hooked bead.\n")
			if _, err := b.Prepare(context.Background(), spawn); err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if uploaded == nil {
				t.Fatal("Prepare uploaded no runtime archive")
			}
			if _, ok := untarRuntime(t, uploaded)[runtimeModeFile]; !ok {
				t.Errorf("the archive Prepare uploaded stages no %s; a %q profile's seat would read dolt mode", runtimeModeFile, tc.beadAccess)
			}
		})
	}
}

// A file-mode spawn's uploaded settings follow the file-mode drop rule: the
// mail check and mail inbox are gone and the stop hook follows
// hooks.FileModeDropsCommand; a dolt-mode or unset spawn's are their unchanged
// render, which holds all three; every guard survives both (gt-1m0kb F6). The
// mode is the profile's.
func TestNoBeadAccessRuntimeArchiveSettingsFollowTheFileModeProfile(t *testing.T) {
	t.Parallel()
	const stopCommand = "gt tap polecat-stop-check"
	town, work := openshellTown(t)
	writeOpenshellFile(t, filepath.Join(town, openshellTestRig, "polecats", ".claude", "settings.json"), polecatHostSettings)
	const settingsPath = "gt/" + openshellTestRig + "/polecats/.claude/settings.json"
	cases := []struct {
		name         string
		beadAccess   string
		wantMailStop bool
		wantStop     bool
	}{
		{name: "files profile", beadAccess: config.SandboxBeadAccessFiles, wantStop: !hooks.FileModeDropsCommand(stopCommand)},
		{name: "dolt profile", beadAccess: config.SandboxBeadAccessDolt, wantMailStop: true, wantStop: true},
		{name: "unset profile", wantMailStop: true, wantStop: true},
	}
	for _, tc := range cases {
		// Not parallel: the subtests share one town and render the same
		// system prompt into it.
		t.Run(tc.name, func(t *testing.T) {
			spec := openshellSpawn(town, work)
			spec.Profile = Profile{BeadAccess: tc.beadAccess}
			// The files profile refuses a spawn with no task text (gt-vcvu51).
			spec.TaskFile = []byte("## Goal\n\nFinish the hooked bead.\n")
			data, err := buildRuntimeArchiveLogging(spec, openshellTestGitEmail, io.Discard, openshellPromptRender, nil, sandboxTracker{})
			if err != nil {
				t.Fatalf("buildRuntimeArchiveLogging: %v", err)
			}
			body := untarRuntime(t, data)[settingsPath].body
			for _, hook := range []string{"gt mail check --inject", "gt mail inbox"} {
				if got := strings.Contains(body, hook); got != tc.wantMailStop {
					t.Errorf("uploaded settings hold %q = %v, want %v:\n%s", hook, got, tc.wantMailStop, body)
				}
			}
			if got := strings.Contains(body, stopCommand); got != tc.wantStop {
				t.Errorf("uploaded settings hold %q = %v, want %v:\n%s", stopCommand, got, tc.wantStop, body)
			}
			for _, guard := range polecatGuardCommands {
				if !strings.Contains(body, guard) {
					t.Errorf("uploaded settings lost the guard %q:\n%s", guard, body)
				}
			}
		})
	}
}
