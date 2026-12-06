package session

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/promptstamp"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// runtimeArchiveName is the staged archive holding the polecat's Claude
// settings and system prompt, which the agent command names by path.
const runtimeArchiveName = "polecat-runtime.tgz"

// runtimeSegmentRe matches a rig or polecat name that is safe as one path
// component: never ".", "..", hidden, or carrying a separator.
var runtimeSegmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// requireRuntimeSegment refuses a rig or polecat name that is not a single
// path component, since both are joined into the host settings directory and
// into the archive's tar entry names.
func requireRuntimeSegment(what, name string) error {
	if !runtimeSegmentRe.MatchString(name) {
		return fmt.Errorf("polecat runtime: %s %q is not a single path segment", what, name)
	}
	return nil
}

// runtimeFile is one entry of the runtime archive: a path under /sandbox and
// its mode. dir makes it a directory entry, for a directory the archive is the
// first to create.
type runtimeFile struct {
	name string
	data []byte
	mode int64
	dir  bool
}

// runtimeTrackerToken is the token file's name in the runtime archive, which
// extracts under /sandbox: the path TRACKER_TOKEN_FILE names.
const runtimeTrackerToken = ".tracker/token"

// runtimeTaskDir is the task directory's name in the runtime archive, which
// extracts under /sandbox. It is outside the seat's worktree, so the seat's
// `git add -A` never sees what the archive stages there.
const runtimeTaskDir = ".gt/task"

// runtimeTaskFile is the task's name in runtimeTaskDir: the task a
// no-bead-access seat reads at spawn (gt-0ne2hw).
const runtimeTaskFile = runtimeTaskDir + "/TASK.md"

// runtimeModeFile is the file-mode marker's name in runtimeTaskDir: the file
// taskfile.FileMode reads to learn where the seat's task lives (gt-3qkaws).
const runtimeModeFile = runtimeTaskDir + "/" + taskfile.ModeFile

// runtimeWaiverFile is the waiver's name in runtimeTaskDir: the bead
// description taskfile.WaiverFile names (gt-btubsc).
const runtimeWaiverFile = runtimeTaskDir + "/" + taskfile.WaiverFile

// SandboxTrackerPlaceholder is the value a tracker-routed sandbox's token file
// holds when the spawn asks for a placeholder instead of the seat's real token;
// the client sends it as its bearer value and the supervisor swaps in the real
// token once the per-seat provider is attached (gt-874y8). It is not a secret.
const SandboxTrackerPlaceholder = "gt-seat-token-placeholder"

// promptCommentStore is the bd surface a spawn's prompt stamp writes through;
// *beads.Beads is the production store, a test passes a fake.
type promptCommentStore interface {
	AddCommentAs(id, author, comment string) error
}

// buildRuntimeArchiveLogging returns a gzipped tar that extracts under /sandbox
// to gt/<rig>/polecats/.claude/{settings.json,system-prompt-<polecat>.md}, the
// files `claude --settings … --append-system-prompt-file …` reads, and
// .claude.json, which tells Claude Code that onboarding is done and the
// worktree is trusted (a fresh sandbox otherwise stops at the theme picker).
// The settings are rendered for the sandbox; the system prompt has the host
// town root rewritten. The agent command names settings.json and the system
// prompt, so a missing one is an error. A rig or polecat name that is not one
// path segment is an error too. A tracker-routed seat's archive also carries
// its token file at .tracker/token (gt-p85pw.84), a spec with task text carries
// it at .gt/task/TASK.md (gt-0ne2hw), a files-mode spec carries the file-mode
// marker beside it (gt-3qkaws), and a spec with a waiver carries it at
// .gt/task/DELETES_BY_SPEC.md (gt-btubsc). A files-mode spec with no task text
// is an error: its seat would read no assignment (gt-vcvu51).
//
// The spawn log, the renderer and the comment store are seams: the production
// caller passes its own, and a test captures the uploaded prompt's hash line
// and the stamp the spawn posts (gt-uoo5j, gt-2lu00). A nil commenter posts
// nothing.
func buildRuntimeArchiveLogging(spec SpawnSpec, gitEmail string, promptLog io.Writer, render config.SystemPromptRender, comments promptCommentStore, tracker sandboxTracker) ([]byte, error) {
	if err := requireRuntimeSegment("rig", spec.Rig); err != nil {
		return nil, err
	}
	if err := requireRuntimeSegment("polecat", spec.Polecat); err != nil {
		return nil, err
	}
	// A file-mode seat reads its assignment from TASK.md alone, so a spawn with no
	// task text would leave it unable to work, finish or escalate. The refusal
	// comes before anything is written or posted (gt-vcvu51).
	if spec.Profile.BeadAccess == config.SandboxBeadAccessFiles && len(spec.TaskFile) == 0 {
		work := "no work bead"
		if spec.WorkBeadID != "" {
			work = "work bead " + spec.WorkBeadID
		}
		return nil, fmt.Errorf("polecat runtime: file-mode seat %s/%s has no task file for %s", spec.Rig, spec.Polecat, work)
	}
	rel, err := sandboxRel(spec)
	if err != nil {
		return nil, err
	}
	claudeJSON, err := sandboxClaudeJSON(path.Join(sandboxTownRoot, rel))
	if err != nil {
		return nil, err
	}
	// A file-mode seat reads no bead, so its settings drop the hooks that do:
	// the mail check and the bead-reading stop hook (gt-1m0kb, F6). Every
	// other profile renders the settings unchanged.
	filesMode := spec.Profile.BeadAccess == config.SandboxBeadAccessFiles
	dir := filepath.Join(spec.TownRoot, spec.Rig, "polecats", ".claude")
	rawSettings, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return nil, fmt.Errorf("polecat settings: %w", err)
	}
	settings, err := renderSandboxSettingsForSeat(rawSettings, spec.Profile.BeadAccess)
	if err != nil {
		return nil, err
	}
	claudeDir := path.Join("gt", spec.Rig, "polecats", ".claude")
	forgejoHost, err := SandboxRepoHost(spec.RepoURL)
	if err != nil {
		return nil, err
	}
	files := []runtimeFile{
		{".claude.json", claudeJSON, 0o600, false},
		{path.Join(claudeDir, "settings.json"), settings, 0o644, false},
		{gitHelperName, []byte(gitHelperScript(forgejoHost)), 0o755, false},
		{".gitconfig", []byte(sandboxGitConfig(spec.Polecat, gitEmail)), 0o644, false},
	}

	// The host renders the sandbox's final prompt bytes once, into a sandbox/ directory of its own, and
	// the upload copies that file verbatim. The town root and the sandbox note are fixed at render time,
	// so the logged hash, the stored hash and the in-pod hash are the same (gt-uvwi6). A polecat without
	// its system prompt would start with none of its policy, so a missing file fails the build and names
	// the file (gt-uoo5j).
	promptName := "system-prompt-" + spec.Polecat + ".md"
	if render == nil {
		return nil, fmt.Errorf("polecat system prompt %s: no system prompt renderer is installed", promptName)
	}
	renderDir := filepath.Join(dir, "sandbox")
	if err := os.MkdirAll(renderDir, 0o755); err != nil {
		return nil, fmt.Errorf("polecat system prompt %s: %w", promptName, err)
	}
	renderPath := filepath.Join(renderDir, promptName)
	target := config.SystemPromptTarget{Sandbox: true, SandboxTownRoot: sandboxTownRoot, Note: sandboxPromptNote}
	rigPath := filepath.Join(spec.TownRoot, spec.Rig)
	if err := render("polecat", spec.TownRoot, rigPath, spec.Polecat, renderPath, target); err != nil {
		return nil, fmt.Errorf("polecat system prompt %s: %w", promptName, err)
	}
	promptBytes, err := os.ReadFile(renderPath)
	if err != nil {
		return nil, fmt.Errorf("polecat system prompt %s: %w", promptName, err)
	}
	files = append(files, runtimeFile{path.Join(claudeDir, promptName), promptBytes, 0o644, false})
	logSystemPrompt(promptLog, spec.Polecat, promptBytes)

	// A tracker-routed seat's token travels as a file: the archive holds it at
	// 0400 in a 0700 directory, owner-read-only, and no other entry of the
	// archive, no environment value and no settings file holds it
	// (gt-p85pw.84). The sandbox only ever reads the file, so the owner has no
	// write bit and group and world have none (gt-rh8ak). A spawn that asks
	// for the placeholder stages it instead (gt-874y8).
	if tracker.on() {
		token := tracker.token
		if spec.TrackerTokenPlaceholder {
			token = []byte(SandboxTrackerPlaceholder)
		}
		files = append(files,
			runtimeFile{path.Dir(runtimeTrackerToken), nil, 0o700, true},
			runtimeFile{runtimeTrackerToken, token, 0o400, false},
		)
	}
	// A no-bead-access seat reads its task from a file instead of its bead
	// (gt-1m0kb). The archive stages it at 0444 in a 0755 directory: the mode
	// stops an accidental edit, not a deliberate one, since the seat owns both
	// and can chmod the file or replace it (gt-0ne2hw). A dolt-mode or unset
	// spawn with no task text stages none; files mode was refused above.
	//
	// A files-mode profile also gets the marker taskfile.FileMode reads, so the
	// seat learns its bead access from the archive alone (gt-3qkaws). Only
	// files mode stages it: a dolt-mode or unset profile stages none, and the
	// seat then reads dolt mode. A spawn that carries the bead's description as
	// a waiver stages it too (gt-btubsc). The directory entry is staged once,
	// for whichever of the three the spawn carries.
	if len(spec.TaskFile) > 0 || filesMode || len(spec.WaiverFile) > 0 {
		files = append(files, runtimeFile{runtimeTaskDir, nil, 0o755, true})
	}
	if len(spec.TaskFile) > 0 {
		files = append(files, runtimeFile{runtimeTaskFile, spec.TaskFile, 0o444, false})
	}
	if filesMode {
		files = append(files, runtimeFile{runtimeModeFile, []byte(taskfile.ModeFiles), 0o444, false})
	}
	if len(spec.WaiverFile) > 0 {
		files = append(files, runtimeFile{runtimeWaiverFile, spec.WaiverFile, 0o444, false})
	}
	// The bytes are kept by hash so a rejection can be joined to the prompt its
	// author had (gt-js6di). A store failure is logged and never fails the spawn.
	stored, _, storeErr := storePolecatPrompt(spec.TownRoot, promptBytes)
	if storeErr != nil {
		fmt.Fprintf(promptLog, "system prompt store %s: %v\n", spec.Polecat, storeErr)
	} else {
		if pruneErr := prunePolecatPrompts(spec.TownRoot, time.Now(), stored); pruneErr != nil {
			fmt.Fprintf(promptLog, "system prompt store prune %s: %v\n", spec.Polecat, pruneErr)
		}
		stampPromptOnWorkBead(spec, stored, len(promptBytes), promptLog, comments)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		hdr := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg}
		if f.dir {
			hdr.Name, hdr.Size, hdr.Typeflag = f.name+"/", 0, tar.TypeDir
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sandboxClaudeJSON is the sandbox's ~/.claude.json: onboarding complete, the
// sandbox's own fixed dark theme, and the worktree trusted. Nothing is copied
// from the host's file, which holds account and project history.
func sandboxClaudeJSON(workDir string) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"hasCompletedOnboarding": true,
		"theme":                  "dark",
		"projects": map[string]any{
			workDir: map[string]any{"hasTrustDialogAccepted": true},
		},
	}, "", "  ")
}

// gitHelperName is the credential helper's file name under /sandbox.
const gitHelperName = ".githelper"

// gitHelperScript is git's credential helper in the sandbox. It reads the
// Forgejo token from the environment each time git asks, so the token (a
// placeholder the provider proxy resolves in the Authorization header) is never
// written to a file that `git config --list` or `cat` can show. git sends it as
// the basic-auth password, and the proxy resolves it there too. It answers only
// for the Forgejo host (host:port as the clone URL names it): for any other host
// it prints nothing, so the placeholder never goes to another host's prompt.
func gitHelperScript(forgejoHost string) string {
	return `#!/bin/sh
[ "$1" = get ] || exit 0
host=
while IFS= read -r line; do
  [ -n "$line" ] || break
  case "$line" in host=*) host=${line#host=} ;; esac
done
[ "$host" = "` + forgejoHost + `" ] || exit 0
[ -n "$FORGEJO_TOKEN" ] || exit 0
echo "username=polecat"
echo "password=$FORGEJO_TOKEN"
`
}

// sandboxPortRe is a port a clone URL may name: the authority is interpolated
// into the helper shell script, so digits only and never more than five.
var sandboxPortRe = regexp.MustCompile(`^[0-9]{1,5}$`)

// gitEmailRe is an address safe to write into .gitconfig: no space, newline,
// quote or bracket.
var gitEmailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9][A-Za-z0-9.-]*$`)

// SandboxRepoHost is the host:port of a sandbox clone URL, the one host the
// git credential helper answers for; the host goes into the helper script
// unquoted, so it must pass config.ValidSandboxForgejoHost, the rule polecat's
// hostAuthority writes a profile's forgejo_host under. It is exported so
// polecat's TestForgejoHostAgrees can feed it the clone URLs polecat builds.
func SandboxRepoHost(repoURL string) (string, error) {
	u, err := url.Parse(repoURL)
	if err == nil {
		host, port, hasPort := strings.Cut(u.Host, ":")
		if config.ValidSandboxForgejoHost(host) && (!hasPort || sandboxPortRe.MatchString(port)) {
			return u.Host, nil
		}
	}
	return "", fmt.Errorf("sandbox git helper: cannot take a host from the repo URL %q", repoURL)
}

// sandboxGitConfig is the sandbox's global git config: the polecat's identity
// and the credential helper, so a plain git fetch or push (and gt done's) works
// with no secret in the file. The email is the host's global one, as on a host
// polecat; polecat@gastown.local stands in when the host has none.
func sandboxGitConfig(polecat, email string) string {
	if !gitEmailRe.MatchString(email) {
		email = polecat + "@gastown.local"
	}
	return "[user]\n\tname = " + polecat + "\n\temail = " + email + "\n" +
		"[credential]\n\thelper = " + path.Join(sandboxHome, gitHelperName) + "\n"
}

// sandboxPromptNote is appended to the polecat's system prompt in a sandbox.
// Its credentials are placeholders, and one that reaches the conversation (a
// printed environment) makes the provider proxy refuse every later request.
const sandboxPromptNote = `
## Sandbox

You run in a sandbox with placeholder credentials. Do not print the environment
or any token value, and do not go looking for a credential: the sandbox-secrets
guard blocks those commands, and a placeholder that reaches this conversation
ends your session.
`

// logSystemPrompt writes the one line that proves what a polecat receives: the
// size and sha256 of the exact bytes uploaded for its system prompt, after the
// town root rewrite and the sandbox note (gt-uoo5j). The line is the same whether
// the spawn log or a test reads it.
func logSystemPrompt(w io.Writer, polecat string, data []byte) {
	sum := sha256.Sum256(data)
	fmt.Fprintf(w, "system prompt %s: %d bytes sha256 %s\n", polecat, len(data), hex.EncodeToString(sum[:]))
}

// stampPromptOnWorkBead posts one comment on the bead the polecat was slung,
// naming the prompt stored for it, so a landing's rejection is joined to the
// prompt version its author had (gt-2lu00). The comment's text and author are
// promptstamp's rule, the same one the landing worker reads the record back
// with (gt-b9j3o.16). A spawn without a work bead, or with no commenter, posts
// nothing; a comment failure is logged and never fails the spawn.
func stampPromptOnWorkBead(spec SpawnSpec, stored string, size int, log io.Writer, comments promptCommentStore) {
	if spec.WorkBeadID == "" || comments == nil {
		return
	}
	author := promptstamp.Author(spec.Rig, spec.Polecat)
	if err := comments.AddCommentAs(spec.WorkBeadID, author, promptstamp.Format(stored, size)); err != nil {
		fmt.Fprintf(log, "system prompt comment %s: %v\n", spec.WorkBeadID, err)
	}
}
