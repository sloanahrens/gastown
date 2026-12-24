package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SharedDirectiveName is the reserved directive filename that renders for every
// role. Policy that is not role-specific — host rules, testing norms — belongs
// here rather than duplicated into each role's file (R2). The leading
// underscore keeps it clear of every role name in AllRoles.
const SharedDirectiveName = "_common"

// IsKnownRole reports whether name is a role that directives can target.
func IsKnownRole(name string) bool {
	for _, r := range AllRoles() {
		if r == name {
			return true
		}
	}
	return false
}

// LoadRoleDirective returns the directive content that renders for role: every
// matching file's text minus its leading Changelog block, joined with newlines
// in the order directivePaths resolves them. A name that is no known role
// (IsKnownRole) renders nothing (gt-r3jbi), and invalid or unreadable paths
// count as absent, so the result is "" rather than an error.
func LoadRoleDirective(role, townRoot, rigName string) string {
	sources := RoleDirectiveSources(role, townRoot, rigName)
	parts := make([]string, 0, len(sources))
	for _, path := range sources {
		text, _ := readDirectiveFile(path)
		parts = append(parts, strings.TrimSpace(stripChangelog(text)))
	}
	return strings.Join(parts, "\n")
}

// RoleDirectiveSources returns the directive files that render for role and
// hold content, in resolution order. It is what lets a caller name the files
// it is actually showing rather than guessing from the layout.
func RoleDirectiveSources(role, townRoot, rigName string) []string {
	var sources []string
	for _, path := range directivePaths(role, townRoot, rigName) {
		if text, _ := readDirectiveFile(path); strings.TrimSpace(text) != "" {
			sources = append(sources, path)
		}
	}
	return sources
}

// RenderRoleDirective returns the exact bytes gt directive show prints for role,
// or ("", false) when no directive file renders for role.
func RenderRoleDirective(role, townRoot, rigName string) (string, bool) {
	sources := RoleDirectiveSources(role, townRoot, rigName)
	if len(sources) == 0 {
		return "", false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Directive: %s\n", role)
	for _, path := range sources {
		fmt.Fprintf(&b, "# Source: %s\n", path)
	}
	b.WriteString("\n")
	b.WriteString(LoadRoleDirective(role, townRoot, rigName))
	b.WriteString("\n")
	return b.String(), true
}

// RoleDirective is one directive file that renders for a role: its scope (the
// word "town", or the rig's name), its file stem ("_common" or the role), the
// file's path, and its full text, unchanged.
type RoleDirective struct {
	Scope string
	Name  string
	Path  string
	Text  string
}

// ReadRoleDirectives returns every directive file that renders for role, in
// resolution order, with its full text. A file that does not exist is absent,
// and so is one that holds only whitespace, as RoleDirectiveSources treats it.
// A file that exists and cannot be read is an error: a caller that renders a
// prompt from these must not silently drop a policy (fail closed).
func ReadRoleDirectives(role, townRoot, rigName string) ([]RoleDirective, error) {
	var out []RoleDirective
	for _, path := range directivePaths(role, townRoot, rigName) {
		text, err := readDirectiveFile(path)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, RoleDirective{
			Scope: directiveScope(path, townRoot),
			Name:  strings.TrimSuffix(filepath.Base(path), ".md"),
			Path:  path,
			Text:  stripChangelog(text),
		})
	}
	return out, nil
}

// directiveScope names the scope of a directive file: "town" for one under
// <townRoot>/directives, otherwise the rig directory it sits in.
func directiveScope(path, townRoot string) string {
	if IsTownDirective(path, townRoot) {
		return "town"
	}
	rel, err := filepath.Rel(townRoot, path)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) >= 3 {
		return parts[0]
	}
	return "town"
}

// stripChangelog removes a leading "## Changelog" block: the editors' record at
// the top of a content file, which is not directive text and so stays out of
// every polecat's prompt. The block runs from that heading to the next heading
// of any level, or to the end of the file: a shared directive's first content
// heading is often "# " rather than "## ", and the text from that heading on is
// returned. A file that does not open with the block is returned unchanged.
func stripChangelog(text string) string {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if !strings.HasPrefix(trimmed, "## Changelog") {
		return text
	}
	lines := strings.SplitAfter(trimmed, "\n")
	for i := 1; i < len(lines); i++ {
		if headingLine(lines[i]) {
			return strings.Join(lines[i:], "")
		}
	}
	return ""
}

// headingLine reports whether line opens a markdown heading of any level: a run
// of '#' followed by a space, a tab, or the end of the line. A '#' with text
// tight against it (a hashtag) is not a heading.
func headingLine(line string) bool {
	if !strings.HasPrefix(line, "#") {
		return false
	}
	rest := strings.TrimLeft(line, "#")
	return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r'
}

// readDirectiveFile is the one reader of a directive file: the system-prompt
// file, the hook and directive show all read through it, so they cannot drift.
// It returns the file's text as written. A file that does not exist is "" with
// no error. Any other read failure is returned, so a caller that renders a
// prompt fails closed; a caller that only displays (the hook, directive show)
// ignores the error and treats the file as absent, as it always did.
func readDirectiveFile(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is from trusted config
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("directive %s: %w", path, err)
	}
	return string(data), nil
}

// directivePaths returns the directive files that render for role, broadest
// first: for each name (_common, then the role), the central layer and then the
// rig layer. A layer's file is the new path when that file exists, and otherwise
// the legacy path when that exists, which is warned about once per process
// (gt-oz73l). Asking for the shared file yields it once rather than twice.
func directivePaths(role, townRoot, rigName string) []string {
	if rigName != "" {
		warnOldRigDirectory(townRoot, rigName)
	}
	var paths []string
	for _, name := range directiveFileNames(role) {
		paths = append(paths, layerDirectivePath(CentralDirectiveDir(townRoot), centralLegacyDirectiveDir(townRoot), name))
		if rigName != "" {
			paths = append(paths, layerDirectivePath(RigDirectiveDir(townRoot, rigName), rigLegacyDirectiveDir(townRoot, rigName), name))
		}
	}
	return paths
}

// directiveFileNames returns the names that render for role, broadest first:
// the shared file every role loads, then the role's own when it is a known one.
func directiveFileNames(role string) []string {
	names := []string{SharedDirectiveName}
	if role != SharedDirectiveName && IsKnownRole(role) {
		names = append(names, role)
	}
	return names
}

// ReadRoleDirectiveFrom returns the directive text LoadRoleDirective would
// render, reading the files through read instead of os: same names, same order,
// same Changelog strip and join. found is false when no directive file exists,
// so a caller can tell no directive from an empty one. A file that exists and
// cannot be read is an error, as ReadRoleDirectives returns it, where
// LoadRoleDirective treats it as absent: a caller that hashes the text must not
// name a directive whose policy it silently dropped. The metrics snapshot uses
// it to hash the polecat directive through its Env seam (gt-16efl).
func ReadRoleDirectiveFrom(role, townRoot, rigName string, read func(string) ([]byte, error)) (text string, found bool, err error) {
	parts := make([]string, 0, 2*len(directiveFileNames(role)))
	for _, name := range directiveFileNames(role) {
		texts, readErr := readDirectiveSources(read, name, townRoot, rigName)
		if readErr != nil {
			return "", false, readErr
		}
		for _, fileText := range texts {
			found = true
			// RoleDirectiveSources drops a file that holds only whitespace, so
			// the join is the same one LoadRoleDirective makes.
			if strings.TrimSpace(fileText) == "" {
				continue
			}
			parts = append(parts, strings.TrimSpace(stripChangelog(fileText)))
		}
	}
	return strings.Join(parts, "\n"), found, nil
}

// readDirectiveSources returns each layer's text for name in resolution order:
// a layer's new path when a file is there, else its legacy file, as
// layerDirectivePath resolves each layer with a stat. Reading is the test:
// absence moves on, and any other failure is returned.
func readDirectiveSources(read func(string) ([]byte, error), name, townRoot, rigName string) ([]string, error) {
	layers := [][2]string{{CentralDirectiveDir(townRoot), centralLegacyDirectiveDir(townRoot)}}
	if rigName != "" {
		warnOldRigDirectory(townRoot, rigName)
		layers = append(layers, [2]string{RigDirectiveDir(townRoot, rigName), rigLegacyDirectiveDir(townRoot, rigName)})
	}
	var texts []string
	for _, layer := range layers {
		for _, path := range []string{filepath.Join(layer[0], name+".md"), filepath.Join(layer[1], name+".md")} {
			data, readErr := read(path)
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			if readErr != nil {
				return nil, readErr
			}
			texts = append(texts, string(data))
			break // the layer answered; its legacy file is not read as well
		}
	}
	return texts, nil
}

// DirectivePaths returns the directive files that render for role, broadest
// first, as the reader resolves each layer: the new path when that file exists,
// the legacy path otherwise. Callers that name the files a prompt draws from use
// it, so none of them builds a path of its own (gt-80rnu).
func DirectivePaths(role, townRoot, rigName string) []string {
	return directivePaths(role, townRoot, rigName)
}

// DirectiveLayerPath is the new path of a role's file in one layer: the central
// layer (townLevel, or no rig) or the rig's own layer. It names the path whether
// or not the file exists, and whether or not gt directive edit may write it.
func DirectiveLayerPath(role, townRoot, rigName string, townLevel bool) string {
	if townLevel || rigName == "" {
		return filepath.Join(CentralDirectiveDir(townRoot), role+".md")
	}
	return filepath.Join(RigDirectiveDir(townRoot, rigName), role+".md")
}

// DirectiveEditPath is the file gt directive edit writes for a layer. The central
// layer is the deployed copy of the gastown repo's directives/, so it is never
// edited here: the town-level layer refuses, naming the repo file to edit and the
// install step that deploys it, and writes nothing (gt-3lvcjz.11). The rig's own
// layer is written at <rig>/.gastown/directives.
func DirectiveEditPath(role, townRoot, rigName string, townLevel bool) (string, error) {
	if townLevel || rigName == "" {
		return "", fmt.Errorf("the town-level %s directive is deployed from the gastown repo, not edited here: edit directives/%s.md in the gastown repo, then run 'gt install' to write %s", role, role, DirectiveLayerPath(role, townRoot, rigName, true))
	}
	return DirectiveLayerPath(role, townRoot, rigName, false), nil
}

// IsTownDirective reports whether path is a file of the town-level layer: the
// central directory or its legacy directory (gt-80rnu, gt-3lvcjz.11).
func IsTownDirective(path, townRoot string) bool {
	sep := string(filepath.Separator)
	return strings.HasPrefix(path, CentralDirectiveDir(townRoot)+sep) ||
		strings.HasPrefix(path, centralLegacyDirectiveDir(townRoot)+sep)
}

// DirectiveTreeRels lists, relative to the town root, the directive trees a
// sandbox copies for rig: the central and rig layers, and the legacy directories
// the reader still falls back to until they are removed (gt-80rnu, gt-3lvcjz.11).
func DirectiveTreeRels(rig string) []string {
	rels := []string{
		filepath.ToSlash(filepath.Join("gastown", "mayor", "rig", "directives")),
		filepath.ToSlash(filepath.Join(rig, ".gastown", "directives")),
		"directives",
	}
	if rig != "" {
		rels = append(rels, rig+"/directives")
	}
	return rels
}

// CentralDirectiveDir is the central directive layer: <town>/directives, the
// deployed copy of the gastown repo's directives/ that every rig reads. The repo
// file is the source; the install writes this copy (gt-3lvcjz.13).
func CentralDirectiveDir(townRoot string) string {
	return filepath.Join(townRoot, "directives")
}

// RigDirectiveDir is a rig's own directive layer, <rig>/.gastown/directives, in
// the rig's own repo (gt-3lvcjz.11).
func RigDirectiveDir(townRoot, rig string) string {
	return filepath.Join(townRoot, rig, ".gastown", "directives")
}

// centralLegacyDirectiveDir is the central layer's legacy directory: the gastown
// repo's old mayor/rig checkout, read where the new central file is not there
// (gt-3lvcjz.11).
func centralLegacyDirectiveDir(townRoot string) string {
	return filepath.Join(townRoot, "gastown", "mayor", "rig", "directives")
}

// rigLegacyDirectiveDir is a rig's legacy directory, <rig>/directives, read where
// the rig's new file is not there (gt-oz73l).
func rigLegacyDirectiveDir(townRoot, rig string) string {
	return filepath.Join(townRoot, rig, "directives")
}

// oldRigDirectiveDir is a rig's first directive home, inside its old mayor/rig
// checkout. No layer reads it any more, so its files are dropped (gt-3lvcjz.11).
func oldRigDirectiveDir(townRoot, rig string) string {
	return filepath.Join(townRoot, rig, "mayor", "rig", ".gastown", "directives")
}

// warnOldRigDirectory logs once per process when a rig's old directive directory
// is there and the rig's own directory is not. The old files are not read, so
// the line names both paths, and says where the files belong (gt-3lvcjz.11).
func warnOldRigDirectory(townRoot, rig string) {
	oldDir, newDir := oldRigDirectiveDir(townRoot, rig), RigDirectiveDir(townRoot, rig)
	if !directiveFileExists(oldDir) || directiveFileExists(newDir) {
		return
	}
	if _, done := legacyDirectiveWarned.LoadOrStore(oldDir, true); done {
		return
	}
	log.Printf("directive directory %s is no longer read; move its files to %s (gt-3lvcjz.11)", oldDir, newDir)
}

// layerDirectivePath is the file for name in one layer. The new directory's file
// wins whenever it exists. Otherwise the legacy file is read when it exists, and
// the new path (absent) is returned when neither does.
func layerDirectivePath(newDir, legacyDir, name string) string {
	newPath := filepath.Join(newDir, name+".md")
	if directiveFileExists(newPath) {
		return newPath
	}
	legacy := filepath.Join(legacyDir, name+".md")
	if directiveFileExists(legacy) {
		warnLegacyDirective(legacy, newPath)
		return legacy
	}
	return newPath
}

// directiveFileExists reports whether a directive path, file or directory, is
// there. Any stat failure other than absence counts as there, so the read reports
// it and a caller fails closed; the old-directory warning uses it for the same
// reason, so it does not call a directory it cannot stat absent.
func directiveFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// legacyDirectiveWarned is each legacy path already named this process.
var legacyDirectiveWarned sync.Map

// warnLegacyDirective names a legacy directive file once per process, so a
// prompt rendered on every spawn does not repeat the line. newPath is the file
// the layer reads once it is moved there.
func warnLegacyDirective(path, newPath string) {
	if _, done := legacyDirectiveWarned.LoadOrStore(path, true); done {
		return
	}
	log.Printf("directive %s is at a legacy path; move it to %s (gt-oz73l, gt-3lvcjz.11)", path, newPath)
}

// DirectiveFile is one <name>.md file under a directives/ directory.
type DirectiveFile struct {
	Scope string // "town", or the name of the rig it belongs to
	Role  string // file stem, e.g. "polecat" or "_common"
	Path  string // absolute path to the file
}

// Unused reports whether the file is never rendered: a name that is neither a
// known role nor the shared name reaches no agent at all.
func (f DirectiveFile) Unused() bool {
	return f.Role != SharedDirectiveName && !IsKnownRole(f.Role)
}

// ScanDirectiveFiles lists the *.md files in the town directives directory and
// in the named rig's. An empty rigName scans every rig directory: each town
// subdirectory that is not a town-level directory and either holds a
// config.json or has a directive layer (<dir>/.gastown/directives), which is
// what the town-wide callers want.
//
// A missing directives directory yields no files and no error; any other read
// failure is returned, so a caller that cannot inspect the layout can say so
// instead of reporting a clean scan.
func ScanDirectiveFiles(townRoot, rigName string) ([]DirectiveFile, error) {
	var files []DirectiveFile

	townFiles, err := scanDirectiveLayer(CentralDirectiveDir(townRoot), centralLegacyDirectiveDir(townRoot), "town")
	if err != nil {
		return nil, err
	}
	files = append(files, townFiles...)

	rigs, err := rigNamesToScan(townRoot, rigName)
	if err != nil {
		return nil, err
	}
	for _, rig := range rigs {
		rigFiles, err := scanDirectiveLayer(RigDirectiveDir(townRoot, rig), rigLegacyDirectiveDir(townRoot, rig), rig)
		if err != nil {
			return nil, err
		}
		files = append(files, rigFiles...)
	}

	return files, nil
}

// scanDirectiveLayer lists one layer the way the reader resolves it: the files in
// the new directory, and the legacy files whose name the new directory does not
// have (gt-80rnu).
func scanDirectiveLayer(newDir, legacyDir, scope string) ([]DirectiveFile, error) {
	newFiles, err := readDirectiveDir(newDir, scope)
	if err != nil {
		return nil, err
	}
	legacyFiles, err := readDirectiveDir(legacyDir, scope)
	if err != nil {
		return nil, err
	}
	have := make(map[string]bool, len(newFiles))
	for _, f := range newFiles {
		have[f.Role] = true
	}
	out := newFiles
	for _, f := range legacyFiles {
		if !have[f.Role] {
			out = append(out, f)
		}
	}
	return out, nil
}

// IsTownLevelDir reports whether a top-level town directory is town state
// rather than a rig: the mayor and deacon agent directories, plus the hidden
// and plugin directories. Rig detection and the directive scan both call it,
// so they agree on which directories are rigs.
func IsTownLevelDir(name string) bool {
	switch name {
	case "mayor", "deacon", ".beads", ".claude", ".git", "plugins":
		return true
	}
	return false
}

// rigNamesToScan returns the single named rig, or every rig directory under
// townRoot that is not a town-level directory and either carries a config.json
// or has a directive layer at RigDirectiveDir. A legacy <dir>/directives alone
// does not make a rig. A named town-level directory is not a rig, so it yields
// no rigs. A stat failure other than absence is returned, naming the path.
func rigNamesToScan(townRoot, rigName string) ([]string, error) {
	if rigName != "" {
		if IsTownLevelDir(rigName) {
			return nil, nil
		}
		return []string{rigName}, nil
	}

	entries, err := os.ReadDir(townRoot)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", townRoot, err)
	}
	var rigs []string
	for _, d := range entries {
		if !d.IsDir() || IsTownLevelDir(d.Name()) {
			continue
		}
		isRig := false
		for _, marker := range []string{filepath.Join(townRoot, d.Name(), "config.json"), RigDirectiveDir(townRoot, d.Name())} {
			if _, err := os.Stat(marker); err == nil {
				isRig = true
				break
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("stat %s: %w", marker, err)
			}
		}
		if isRig {
			rigs = append(rigs, d.Name())
		}
	}
	return rigs, nil
}

// readDirectiveDir returns the .md files in dir tagged with scope. A directory
// that does not exist is an empty result, not a failure.
func readDirectiveDir(dir, scope string) ([]DirectiveFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}

	var files []DirectiveFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		files = append(files, DirectiveFile{
			Scope: scope,
			Role:  strings.TrimSuffix(e.Name(), ".md"),
			Path:  filepath.Join(dir, e.Name()),
		})
	}
	return files, nil
}
