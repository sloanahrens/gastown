package bdgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/townconfig"
)

// This file is the gt side of the gateway workspace: it builds the document
// PUT /v1/workspace takes from the town copy gt runs in, sends it with the
// caller's bearer token, and gives every writer of the town copy one
// nil-by-default pusher. The design is docs/design/bd-container.md, "The
// workspace" (option B).
//
// The tree is the layout the gateway's store validates: the gateway's /ws root
// mirrors the town root, so `.beads/routes.jsonl` and a rig's
// `<rig>/mayor/rig/.beads/` are the same relative paths on both sides. Only the
// two files that carry a host path are rewritten: the redirect, to the absolute
// `/ws/<rel>` form a real bd follows from inside the container, and a routes
// path, to its town-relative form when it was absolute.

const (
	// WorkspacePath is the endpoint the gateway's workspace store is mounted on.
	WorkspacePath = "/v1/workspace"
	// WorkspaceURLEnv names the gateway's base URL for `gt bd workspace push`,
	// the same name gt-wrap's bdgateway target reads.
	WorkspaceURLEnv = "BD_GATEWAY_URL"
	// WorkspacePushURLEnv names the base URL GatewayPusher.PushURL takes, for the
	// two routes the push listener serves.
	WorkspacePushURLEnv = "BD_GATEWAY_PUSH_URL"
	// WorkspaceTokenEnv names the file holding the pusher's bearer token, the
	// same name gt-wrap's bdgateway target reads.
	WorkspaceTokenEnv = "BD_GATEWAY_TOKEN_FILE"
	// workspaceRootPath is the tree's own root inside the bd container. A
	// redirect pushed by gt must name where bd will see the target, never where
	// gt saw it, so the rewrite uses this prefix.
	workspaceRootPath = "/ws"
	// routesFileName is beads.RoutesFileName. It is repeated rather than
	// imported because this package's document builder is what internal/beads'
	// routes writer calls back into, and an import would be a cycle.
	routesFileName = "routes.jsonl"

	// pushTimeout bounds one push, both as the client's timeout and as the
	// deadline around the request, so a gateway that accepts and never answers
	// cannot hold a writer open.
	pushTimeout = 30 * time.Second
	// pushResponseLimit bounds the gateway's answer read for its manifest hash,
	// its stats counters or its refusal: one small JSON object either way. The
	// stats body adds only the gateway's bounded verb and actor maps to the
	// counters.
	pushResponseLimit = 64 << 10
	// callsResponseLimit bounds the gateway's calls answer read. GET /v1/calls
	// answers at most maxCallsLimit entries, and one entry is bounded by the log
	// writer: class and caller maxFieldBytes (64) each, verb 32, up to
	// maxLoggedItems flags and bead ids, and an error of maxErrorBytes (512), so
	// about 8 KiB of JSON at the worst. 4 MiB is 500 such entries, and a page past
	// it is an error rather than a truncated body handed to the decoder.
	callsResponseLimit = 4 << 20
	// maxCallEntryBytes is the per-entry JSON size the calls bounds price: the
	// log writer's worst entry, about 8 KiB.
	maxCallEntryBytes = 8 << 10
	// newestCallsResponseLimit bounds the gateway's newest-calls answer read:
	// maxNewestCallsLimit entries of maxCallEntryBytes each, about 39 MiB, and
	// an answer over it is refused, never truncated.
	newestCallsResponseLimit = maxNewestCallsLimit * maxCallEntryBytes
	// tokenFileLimit bounds the token file read. A gateway token is one short
	// line; a file past this is not one, and reading it whole would spool a
	// mistaken path into memory.
	tokenFileLimit = 4 << 10
)

// The pusher's named refusals. Callers match on the error rather than on
// message text; none carries a token or part of one.
var (
	// ErrNoGatewayURL is GatewayPusher.Push's refusal of a pusher with no URL:
	// there is nowhere to send the workspace.
	ErrNoGatewayURL = errors.New("bdgateway: no gateway url")
	// ErrNoTokenFile is GatewayPusher.Push's refusal of a pusher with no token
	// file: the gateway would answer 401 for every push.
	ErrNoTokenFile = errors.New("bdgateway: no token file")
	// ErrGatewayRefused is a push the gateway answered with a status other than
	// 200. The error names the gateway's code and message.
	ErrGatewayRefused = errors.New("bdgateway: the gateway refused the workspace")
	// ErrNoReportedHash is a gateway answer with no WorkspaceHashHeader, so the
	// caller cannot tell which tree the gateway serves.
	ErrNoReportedHash = errors.New("bdgateway: the gateway's answer carries no workspace hash")
	// ErrReportedHashRefused is the gateway's 401 or 403 to the reported-hash read:
	// the token the caller presented is not one the gateway accepts for a read.
	ErrReportedHashRefused = errors.New("bdgateway: the gateway refused the doctor's token")
	// ErrNoManifest is a 200 answer that does not name the manifest hash it
	// stored, so the caller cannot tell which tree the gateway serves.
	ErrNoManifest = errors.New("bdgateway: the gateway's answer names no manifest")
	// ErrManifestDiffers is a 200 answer whose hash is not the one the caller
	// sent: the gateway stored a tree other than the one pushed.
	ErrManifestDiffers = errors.New("bdgateway: the gateway stored a different manifest")
	// ErrLinkOutsideTown is a file the builder would read through a symlink that
	// names nothing or resolves outside the town. The builder refuses it rather
	// than carry the file's content into the pushed tree, and a dangling link is
	// refused rather than read as an absent file.
	ErrLinkOutsideTown = errors.New("bdgateway: a symlink names nothing or resolves outside the town")
	// ErrProbeNoAnswer is Probe's refusal when the HTTP client returned an error
	// instead of an answer (connection refused, no endpoints, timeout). The cause
	// stays wrapped beside it. An answer of any status is not this error.
	ErrProbeNoAnswer = errors.New("bdgateway: the probe got no answer")
)

// HTTPDoer sends one request and returns its response. *http.Client is one; a
// test scripts one, so a unit test opens no socket (docs/testing.md,
// no-network).
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// workspaceRoute is one line of routes.jsonl. It is beads.Route's wire form;
// see routesFileName for why it is not that type here.
type workspaceRoute struct {
	Prefix  string `json:"prefix"`
	Path    string `json:"path"`
	Backend string `json:"backend,omitempty"`
}

// BuildWorkspaceDocument reads the town copy under townRoot and returns the
// document PUT /v1/workspace takes: the town's routes.jsonl and formulas, each
// registered rig's redirect and beads metadata files, the town's formulas under
// each registered rig's beads directory, and the beads metadata files of every
// folder the routes name, with every path that carries a host path rewritten
// into the gateway's workspace form. It runs the document through the gateway's
// own validation and hash, so a document it returns is one the gateway accepts
// and carries the manifest the gateway computes.
//
// A town that cannot be read whole is refused rather than pushed in part: bd
// would route prefixes to a workspace holding no database for them, and the
// refusal names the rig or file at fault.
func BuildWorkspaceDocument(townRoot string) (WorkspaceDocument, error) {
	return buildWorkspaceDocument(townRoot, os.Open)
}

// formulaOpener opens one formula file for reading. It is a parameter rather
// than a package variable so a caller can make a formula's read fail without a
// file-mode trick, which proves nothing as root.
type formulaOpener func(path string) (*os.File, error)

// buildWorkspaceDocument is BuildWorkspaceDocument with the formula opener
// given.
func buildWorkspaceDocument(townRoot string, openFormula formulaOpener) (WorkspaceDocument, error) {
	if townRoot == "" || !filepath.IsAbs(townRoot) {
		return WorkspaceDocument{}, fmt.Errorf("bdgateway: the town root %q must be an absolute path", townRoot)
	}
	// Every read below is checked against the town root with symlinks resolved:
	// a link the operator did not intend must not carry a read — or the file's
	// content into the pushed tree — out of the town.
	root, err := filepath.EvalSymlinks(townRoot)
	if err != nil {
		return WorkspaceDocument{}, fmt.Errorf("bdgateway: resolving the town root %s: %w", shown(townRoot), err)
	}
	// townconfig.Load reads the town's registry itself, so its two files are
	// checked first. A missing file is left to the load, which names it.
	for _, rel := range []string{townconfig.FileTown, townconfig.FileRigs} {
		if _, err := townFileLink(root, filepath.Join(root, filepath.FromSlash(rel))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return WorkspaceDocument{}, fmt.Errorf("bdgateway: %s: %w", rel, err)
		}
	}
	town, err := townconfig.Load(root)
	if err != nil {
		return WorkspaceDocument{}, fmt.Errorf("bdgateway: reading the town at %s: %w", shown(root), err)
	}
	files := map[string]string{}

	// The town's own beads directory: routes.jsonl and the hq metadata files.
	// bd's call with no rig reads exactly this tree.
	townBeads := filepath.Join(root, ".beads")
	if !insideTown(root, townBeads) {
		return WorkspaceDocument{}, fmt.Errorf("bdgateway: the town's .beads resolves outside the town")
	}
	if err := addBeadsFiles(files, root, townBeads, ".beads"); err != nil {
		return WorkspaceDocument{}, err
	}
	// The town's formulas: bd cooks a formula from `<beads>/formulas`, and a
	// sling through the gateway fails with "issue not found" without them. They
	// are carried once under the town's own beads directory and, below, under
	// each registered rig's, so a rig-scoped cook finds them too.
	formulas, err := readTownFormulas(root, townBeads, openFormula)
	if err != nil {
		return WorkspaceDocument{}, err
	}
	rigs := town.RigNames()
	// The copies share the workspace's total cap, so a town that grew past it
	// is refused here, before the copies are built, with the growth named.
	if err := checkFormulaCopiesFit(formulas, len(rigs)); err != nil {
		return WorkspaceDocument{}, err
	}
	for name, data := range formulas {
		files[path.Join(".beads", formulaDirName, name)] = data
	}
	// The route table: one line per route, with every path bd resolves inside
	// the container made relative to the workspace root.
	routes, targets, err := rewrittenRoutes(filepath.Join(townBeads, routesFileName), root)
	if err != nil {
		return WorkspaceDocument{}, err
	}
	files[path.Join(".beads", routesFileName)] = routes

	for _, rig := range rigs {
		if err := addRigFiles(files, root, rig); err != nil {
			return WorkspaceDocument{}, err
		}
		addRigFormulas(files, rig, formulas)
	}
	// Routes name folders that need not be registered rigs. bd resolves a
	// route's path to the .beads directory inside it, so the database a
	// non-rig route names is in the workspace only if its files are pushed.
	for _, target := range targets {
		if err := addRouteTargetFiles(files, root, target); err != nil {
			return WorkspaceDocument{}, err
		}
	}

	doc := WorkspaceDocument{ManifestSHA: WorkspaceManifest(files), Files: files}
	// The gateway's rules decide what it accepts, so they decide what is sent:
	// a document that fails here would be refused after a round trip.
	if _, err := validatedManifest(doc); err != nil {
		return WorkspaceDocument{}, err
	}
	return doc, nil
}

// addRigFiles adds one rig's redirect and beads metadata files. The rig's beads
// directory is the one gt itself reads: the redirect's target when the rig has
// a redirect, otherwise the rig's own .beads. The files keep the path they have
// in the town (the workspace mirrors the town), and the redirect is rewritten to
// the absolute path bd will resolve inside the container.
func addRigFiles(files map[string]string, townRoot, rig string) error {
	// The registry is the town's file, but its names reach the filesystem and
	// the document's paths: one path element, or the read and the key it makes
	// would land outside the town.
	if !filepath.IsLocal(rig) || strings.ContainsRune(rig, filepath.Separator) {
		return fmt.Errorf("bdgateway: rig %q is not one path element", shown(rig))
	}
	rigDir := filepath.Join(townRoot, rig)
	if !insideTown(townRoot, rigDir) {
		return fmt.Errorf("bdgateway: rig %q resolves outside the town", shown(rig))
	}
	redirectPath := filepath.Join(rigDir, ".beads", "redirect")
	data, err := readTownFile(townRoot, redirectPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		beadsDir := filepath.Join(rigDir, ".beads")
		if !insideTown(townRoot, beadsDir) {
			return fmt.Errorf("bdgateway: rig %q's %s resolves outside the town", shown(rig), filepath.Join(rig, ".beads"))
		}
		if !holdsBeadsMetadata(beadsDir) {
			return fmt.Errorf("bdgateway: rig %q has neither a redirect nor a beads metadata.json under %s", rig, filepath.Join(rig, ".beads"))
		}
		// Required here too: the stat above only picks the refusal's message,
		// and a metadata.json removed between the two calls must not turn the
		// rig's files into a silent no-op.
		return addBeadsFiles(files, townRoot, beadsDir, path.Join(rig, ".beads"))
	case err != nil:
		return fmt.Errorf("bdgateway: reading rig %q's redirect: %w", rig, err)
	}
	target, err := redirectTarget(townRoot, rig, string(data))
	if err != nil {
		return err
	}
	files[path.Join(rig, ".beads", "redirect")] = workspaceRootPath + "/" + target + "\n"
	// The target must hold the database metadata: a redirect to a tree with no
	// metadata.json names no database, and pushing it would send bd a rig that
	// cannot open.
	return addBeadsFiles(files, townRoot, filepath.Join(townRoot, filepath.FromSlash(target)), target)
}

// addRouteTargetFiles adds the beads metadata files of the folder a route's
// path names. bd resolves a route's path to the .beads directory inside that
// folder, so a folder that is not a registered rig — the town's claude- route is
// one — needs its database files in the workspace as much as a rig does.
//
// target is the path rewrittenRoutes wrote, so it is town-relative and its links
// are already resolved: a target that leaves the town was refused there. The
// town's own route is "." and its files are pushed as the town's .beads. A
// target whose files are already in the document — a registered rig that is
// also a route target — is skipped, so it is pushed once. A target that is
// missing on disk, is not a folder, or holds no metadata.json is skipped and the
// route stays in routes.jsonl: bd reports the missing database for that prefix
// as it does on the host, and a route written before its folder exists does not
// fail the whole push. A target that is a link naming nothing is refused, as
// every other dangling link is. What is read goes through addBeadsFiles, so the
// rig rules for links, regular files and the per-file cap apply unchanged.
func addRouteTargetFiles(files map[string]string, townRoot, target string) error {
	if target == "." {
		return nil
	}
	prefix := path.Join(target, ".beads")
	if _, pushed := files[path.Join(prefix, "metadata.json")]; pushed {
		return nil
	}
	dir := filepath.Join(townRoot, filepath.FromSlash(target))
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// An entry that is a link naming nothing is refused, as every other
		// dangling link is: it is a broken route, not a folder the town has not
		// made yet.
		if fi, lerr := os.Lstat(dir); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: route target %s names nothing", ErrLinkOutsideTown, shown(target))
		}
		return nil
	case err != nil:
		return fmt.Errorf("bdgateway: reading route target %s: %w", shown(target), err)
	}
	if !info.IsDir() {
		return nil
	}
	// metadata.json is the file that names the database. Its absence is a
	// target with no database yet, which is skipped like a missing target; a
	// stat that fails for another reason refuses the push here. A metadata file
	// that exists is read by addBeadsFiles, which refuses a link that names
	// nothing or leaves the town.
	if _, err := os.Lstat(filepath.Join(dir, ".beads", "metadata.json")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("bdgateway: reading route target %s: %w", shown(target), err)
	}
	return addBeadsFiles(files, townRoot, filepath.Join(dir, ".beads"), prefix)
}

// insideTown reports whether p, with symlinks resolved, is a path inside the
// town. A path that does not exist is checked as written: nothing is read
// there, and the read that follows refuses a missing file on its own.
func insideTown(townRoot, p string) bool {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		resolved = filepath.Clean(p)
	}
	_, err = townRelative(townRoot, resolved)
	return err == nil
}

// redirectTarget resolves a redirect file's content to the town-relative slash
// path it names, the form the document keys use. A relative redirect is
// resolved from the rig directory, as gt resolves it (internal/beads,
// ResolveBeadsDir); an absolute one must be inside the town. Anything that
// leaves the town, or does not name a .beads directory, is refused: the
// workspace holds no tree outside the town, and bd reads no other file name.
func redirectTarget(townRoot, rig, content string) (string, error) {
	raw := strings.TrimSpace(content)
	if raw == "" {
		return "", fmt.Errorf("bdgateway: rig %q's redirect is empty", rig)
	}
	var resolved string
	if filepath.IsAbs(raw) {
		resolved = filepath.Clean(raw)
	} else {
		resolved = filepath.Join(townRoot, rig, filepath.FromSlash(raw))
	}
	// Resolve links before the check: a redirect to a link that points outside
	// the town must be refused, and the rewrite must name the tree bd will
	// actually read. A target that does not exist keeps its written form; the
	// metadata read refuses it when the redirect is followed.
	if real, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = real
	}
	rel, err := townRelative(townRoot, resolved)
	if err != nil {
		return "", fmt.Errorf("bdgateway: rig %q's redirect %q: %w", rig, shown(raw), err)
	}
	if path.Base(rel) != ".beads" {
		return "", fmt.Errorf("bdgateway: rig %q's redirect %q does not name a .beads directory", rig, shown(raw))
	}
	return rel, nil
}

// addBeadsFiles adds the metadata files a beads directory holds, keyed under
// prefix. metadata.json is required: it is the file that names bd's database,
// and a tree without it is a rig bd cannot open, so it is refused rather than
// pushed without. config.yaml and dolt-server.port are optional: a rig may have
// no config, and a town with no Dolt endpoint on disk has no port file (the
// design removes it then).
func addBeadsFiles(files map[string]string, townRoot, beadsDir, prefix string) error {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	metadata, err := readTownFile(townRoot, metadataPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("bdgateway: %s holds no metadata.json, so bd has no database to open", beadsDir)
	case err != nil:
		return fmt.Errorf("bdgateway: reading %s: %w", metadataPath, err)
	}
	// bd's own bytes: the gateway hashes and writes them unchanged. gt writes
	// database settings into metadata.json, no path, so the paths the design
	// rewrites are the redirect's and the route's.
	files[path.Join(prefix, "metadata.json")] = string(metadata)
	for _, name := range []string{"config.yaml", "dolt-server.port"} {
		data, err := readTownFile(townRoot, filepath.Join(beadsDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("bdgateway: reading %s: %w", filepath.Join(beadsDir, name), err)
		}
		files[path.Join(prefix, name)] = string(data)
	}
	return nil
}

// readTownFormulas reads the town's formulas, each regular file
// `<beads>/formulas/<name>.formula.toml`, and returns them keyed by file name.
// bd cooks a formula from its beads directory's formulas/, so a sling through
// the gateway finds none without them. The caller carries the same bytes under
// the town's beads directory and under each registered rig's, because a cook
// names one of them.
//
// Only regular files are read: an entry named like a formula that is a link, a
// subdirectory or a device is refused rather than followed or descended, and a
// file over the per-file cap is refused as the fixed files are. A town with no
// formulas directory yields none; a formulas directory that is a link out of the
// town, or names nothing, is refused rather than read as absent.
func readTownFormulas(townRoot, beadsDir string, openFormula formulaOpener) (map[string]string, error) {
	dir := filepath.Join(beadsDir, formulaDirName)
	// Resolve before reading: a formulas directory that is a link out of the
	// town would carry files from outside it into the pushed tree.
	if !insideTown(townRoot, dir) {
		return nil, fmt.Errorf("bdgateway: the town's formulas directory %s resolves outside the town", shown(dir))
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		// A link that names nothing may have named the formulas, and a workspace
		// without them fails only when a sling cooks one, so it is refused here.
		// A path Lstat cannot describe is the absence ReadDir reported.
		if fi, lerr := os.Lstat(dir); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: the town's formulas directory %s names nothing", ErrLinkOutsideTown, shown(dir))
		}
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bdgateway: the town's formulas directory %s: %w", shown(dir), err)
	}
	formulas := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		// bd reads only formula files here: the installed record, a README and a
		// nested directory are not formulas and are not carried.
		if !isFormulaFileName(name) {
			continue
		}
		formulaPath := filepath.Join(dir, name)
		// Lstat rather than the directory entry's type: a filesystem that reports
		// no entry type presents a link as a regular file, and a link must be
		// refused whatever it names, never read through into the pushed tree. An
		// entry the stat cannot describe is refused with it: the builder cannot
		// show it to be one.
		info, statErr := os.Lstat(formulaPath)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s is not a regular file", ErrWorkspaceFileName, shown(formulaPath))
		}
		// The stat is not the cap. A formula that grows between it and the read
		// would be held whole by a plain read, so the bytes are read through
		// readAtMost, which stops one byte past the cap and refuses what it
		// finds there.
		data, err := readFormulaFile(openFormula, formulaPath)
		if err != nil {
			return nil, err
		}
		formulas[name] = string(data)
	}
	return formulas, nil
}

// readFormulaFile opens the regular file at p with open and returns its
// content, read through readAtMost. Its over-cap refusal names the formula
// path, which readAtMost does not know.
func readFormulaFile(open formulaOpener, p string) ([]byte, error) {
	f, err := open(p)
	if err != nil {
		return nil, fmt.Errorf("bdgateway: reading %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	data, err := readAtMost(f)
	switch {
	case errors.Is(err, ErrWorkspaceFileTooLarge):
		return nil, fmt.Errorf("%w: %s is over the %d-byte cap", ErrWorkspaceFileTooLarge, shown(p), MaxWorkspaceFileBytes)
	case err != nil:
		return nil, fmt.Errorf("bdgateway: reading %s: %w", p, err)
	}
	return data, nil
}

// readAtMost reads r to its end, up to MaxWorkspaceFileBytes, and returns
// ErrWorkspaceFileTooLarge rather than the bytes when r carries more. The cap is
// what the stream yields, not a size a caller stated: a file that grows after it
// was stat'd is refused by the read, never held whole.
func readAtMost(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxWorkspaceFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxWorkspaceFileBytes {
		return nil, ErrWorkspaceFileTooLarge
	}
	return data, nil
}

// checkFormulaCopiesFit refuses a formula set whose copies fill more than the
// workspace's total byte cap. bd reads a rig-scoped cook's formulas from that
// rig's beads directory, so the set is carried once under the town's beads
// directory and once under each registered rig's, and every copy counts toward
// MaxWorkspaceTotalBytes: a set whose copies fill the cap leaves no room for
// the metadata files beside them, and the push is refused whole. The refusal
// names the formula bytes, the copy count and the cap, so a town that grew past
// it — more formulas, or more rigs, or both — names the growth and not one
// formula path the total happened to reach. With no rigs there is one copy,
// which the total check on the whole document reports on its own.
func checkFormulaCopiesFit(formulas map[string]string, rigs int) error {
	copies := int64(rigs) + 1
	if copies <= 1 {
		return nil
	}
	var bytes int64
	for _, data := range formulas {
		bytes += int64(len(data))
	}
	// Divide rather than multiply: the set's size is not bounded here, and a
	// product of it and the copy count could overflow.
	if bytes <= int64(MaxWorkspaceTotalBytes)/copies {
		return nil
	}
	return fmt.Errorf("%w: the town's %d formulas are %d bytes and the workspace carries %d copies of them (the town's and one per rig), over the %d-byte cap",
		ErrWorkspaceTooLarge, len(formulas), bytes, copies, MaxWorkspaceTotalBytes)
}

// addRigFormulas carries the town's formulas under a registered rig's beads
// directory, at `<rig>/.beads/formulas/<name>.formula.toml`. A rig-scoped bd
// cook — one whose BEADS_DIR names that rig — reads formulas from that directory
// and nowhere else, so without this copy a sling to the rig fails "formula not
// found". The rig name was checked to be one path element by addRigFiles, which
// runs first.
func addRigFormulas(files map[string]string, rig string, formulas map[string]string) {
	for name, data := range formulas {
		files[path.Join(rig, ".beads", formulaDirName, name)] = data
	}
}

// readTownFile reads the file at p, a path under townRoot, and returns its
// content. The read follows symlinks, and the file it reaches must be inside the
// town: a link out of the town is refused, so its content never enters the
// pushed tree. A missing file wraps os.ErrNotExist, so an optional file reads as
// absent; a link that names nothing is ErrLinkOutsideTown, never absence.
func readTownFile(townRoot, p string) ([]byte, error) {
	resolved, err := townFileLink(townRoot, p)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrWorkspaceFileName, shown(p))
	}
	if info.Size() > MaxWorkspaceFileBytes {
		return nil, fmt.Errorf("%w: %s is %d bytes, cap %d", ErrWorkspaceFileTooLarge, shown(p), info.Size(), MaxWorkspaceFileBytes)
	}
	return os.ReadFile(resolved) //nolint:gosec // G304: resolved and checked inside the town
}

// townFileLink resolves p, a path under townRoot, through its symlinks and
// returns the real path, which must be inside the town. A path that does not
// exist wraps os.ErrNotExist. A link that names nothing, or names a path outside
// the town, wraps ErrLinkOutsideTown. The message names p, the path the build
// reads, and not the link's target.
func townFileLink(townRoot, p string) (string, error) {
	if _, err := os.Lstat(p); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrLinkOutsideTown, shown(p))
	}
	if _, err := townRelative(townRoot, resolved); err != nil {
		return "", fmt.Errorf("%w: %s", ErrLinkOutsideTown, shown(p))
	}
	return resolved, nil
}

// holdsBeadsMetadata reports whether dir holds the metadata.json that makes it
// bd's workspace for the rig.
func holdsBeadsMetadata(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "metadata.json"))
	return err == nil && info.Mode().IsRegular()
}

// rewrittenRoutes reads a town's routes.jsonl and returns it in the workspace
// form: one JSON object per route, in the file's order, with each path made
// town-relative, and the rewritten path of every route in that same order, so
// the caller can carry the files at each target. A path the town copy already
// expresses relative to the town root is unchanged, because the workspace
// mirrors the town root; an absolute path inside the town — which bd resolves
// but the container never sees at that location — is rewritten. Blank lines and
// comments are dropped, since bd reads only route lines; a line that is neither
// is refused rather than dropped, so a route gt cannot read does not silently
// vanish from the workspace.
func rewrittenRoutes(routesPath, townRoot string) (string, []string, error) {
	data, err := readTownFile(townRoot, routesPath)
	if err != nil {
		return "", nil, fmt.Errorf("bdgateway: reading %s: %w", routesPath, err)
	}
	var out strings.Builder
	var targets []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var route workspaceRoute
		if err := json.Unmarshal([]byte(line), &route); err != nil {
			return "", nil, fmt.Errorf("bdgateway: %s holds a line that is not a route: %s: %w", routesPath, shown(line), err)
		}
		if route.Prefix == "" || route.Path == "" {
			return "", nil, fmt.Errorf("bdgateway: %s holds a route with no prefix or path: %s", routesPath, shown(line))
		}
		route.Path, err = workspaceRoutePath(townRoot, route.Path)
		if err != nil {
			return "", nil, fmt.Errorf("bdgateway: route %q in %s: %w", shown(route.Prefix), routesPath, err)
		}
		targets = append(targets, route.Path)
		// A route is three strings, so marshaling it cannot fail.
		encoded, _ := json.Marshal(route)
		out.Write(encoded)
		out.WriteByte('\n')
	}
	return out.String(), targets, nil
}

// workspaceRoutePath rewrites one route path into the town-relative slash form
// the workspace uses. An absolute path must be inside the town; a relative one
// must not climb out of it. Links are resolved first, so a path that leaves the
// town through a symlink is refused rather than pushed as a tree the workspace
// does not hold. The town's own route is "." and stays so, because /ws/.beads
// is the town's beads directory.
func workspaceRoutePath(townRoot, routePath string) (string, error) {
	var joined string
	if filepath.IsAbs(routePath) {
		joined = filepath.Clean(routePath)
	} else {
		cleaned := path.Clean(filepath.ToSlash(routePath))
		if cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
			return "", fmt.Errorf("path %q leaves the town", shown(routePath))
		}
		joined = filepath.Join(townRoot, filepath.FromSlash(cleaned))
	}
	// A path the town has not created yet keeps its written form: nothing is
	// read through it, and bd resolves the same relative path in the workspace.
	if real, err := filepath.EvalSymlinks(joined); err == nil {
		joined = real
	}
	return townRelative(townRoot, joined)
}

// townRelative returns p relative to townRoot in slash form, or an error when p
// is not inside the town. A path naming the town root itself is "." — the form
// bd's own route for the town's beads uses.
func townRelative(townRoot, p string) (string, error) {
	root, clean := filepath.Clean(townRoot), filepath.Clean(p)
	if clean == root {
		return ".", nil
	}
	rel, inside := strings.CutPrefix(clean, root+string(filepath.Separator))
	if !inside || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside the town", shown(p))
	}
	return filepath.ToSlash(rel), nil
}

// WorkspacePusher is what a writer of the town copy calls after it changes the
// files the gateway serves (EnsureMetadata, WriteRoutes), so the bd container
// sees a route flip or a rig's new metadata at once. Push rebuilds the whole
// document from townRoot and returns the manifest hash the gateway stored.
// docs/design/bd-container.md, "The workspace".
type WorkspacePusher interface {
	Push(ctx context.Context, townRoot string) (string, error)
}

// pusherSlot holds the one pusher the writers share. mu guards the installed
// value, since the daemon installs it while other writers may be pushing; pushMu
// orders whole pushes, so the tree the gateway ends with was built from the
// newest files. Without that order two writers' pushes can interleave and the
// older document can be the last one stored, which its manifest check cannot
// see.
//
// The order holds within one process. A push from another process — the CLI's
// `gt bd workspace push` — is not ordered against the daemon's; the design's
// five-minute reconcile and doctor drift report cover that gap.
type pusherSlot struct {
	mu     sync.RWMutex
	pushMu sync.Mutex
	p      WorkspacePusher
}

// set installs p, or removes it when p is nil.
func (s *pusherSlot) set(p WorkspacePusher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p = p
}

// push sends the town through the installed pusher, one push at a time. With
// no pusher installed it is a no-op that succeeds with no hash: there is
// nothing to send the files to.
func (s *pusherSlot) push(ctx context.Context, townRoot string) (string, error) {
	s.mu.RLock()
	p := s.p
	s.mu.RUnlock()
	if p == nil {
		return "", nil
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	return p.Push(ctx, townRoot)
}

// installed is the slot the daemon's start fills with a GatewayPusher when the
// town names a gateway; nil until then, so every test and every Mac-only path
// runs exactly as before.
var installed pusherSlot

// SetWorkspacePusher installs p as the pusher every writer of the town copy
// pushes through, or removes it when p is nil.
func SetWorkspacePusher(p WorkspacePusher) {
	installed.set(p)
}

// PushWorkspace pushes the town's workspace through the installed pusher and
// returns the manifest hash the gateway stored. With no pusher installed it is
// a no-op that succeeds with no hash, which is the state of every test and of a
// town without a gateway: the files were written, and there is nothing to send
// them to.
func PushWorkspace(ctx context.Context, townRoot string) (string, error) {
	return installed.push(ctx, townRoot)
}

// WorkspaceAnswer is what one gateway answer says about the workspace the gateway
// serves now. The daemon's drift check compares it with the push that last stored.
type WorkspaceAnswer struct {
	// Hash is the X-Bd-Workspace header: the manifest hash of the live tree. It is
	// empty when the answer carries no header, and an empty hash says nothing.
	Hash string
	// Absent reports a refusal that says the workspace is not present.
	Absent bool
	// Own reports that the answer is to the reconcile loop's own push. That push
	// writes the tree the answer echoes, so the answer says nothing new.
	Own bool
}

// ownPushKey marks the context of a push the reconcile loop sends itself.
type ownPushKey struct{}

// AsOwnPush marks ctx as the reconcile loop's own push, so the answer to it is
// observed as Own.
func AsOwnPush(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownPushKey{}, true)
}

// IsOwnPush reports whether ctx was marked by AsOwnPush.
func IsOwnPush(ctx context.Context) bool {
	own, _ := ctx.Value(ownPushKey{}).(bool)
	return own
}

// GatewayPusher is the WorkspacePusher that sends the document to a running bd
// gateway with its bearer token.
type GatewayPusher struct {
	// URL is the gateway's base URL, such as http://host.docker.internal:7440.
	URL string
	// PushURL is the base URL Push goes to when it is non-empty. Probe,
	// ReportedHash, Calls and Stats go to URL, so an empty PushURL leaves Push
	// on URL and an empty URL leaves the reads on PushURL.
	PushURL string
	// TokenFile is the file holding the pusher's bearer token. It is read on
	// every push, so a rotated token needs no restart.
	TokenFile string
	// HTTP sends the request; nil uses an http.Client bounded by pushTimeout.
	HTTP HTTPDoer
	// Observe receives what each answer says about the workspace, whether the push
	// stored or was refused, and whether the push was the reconcile loop's own (see
	// AsOwnPush). Nil observes nothing.
	Observe func(WorkspaceAnswer)
}

// Push builds the town's document and sends it with PUT /v1/workspace. It
// returns the manifest hash the gateway answered with, which must be the one the
// document carried: a gateway that stored another tree says so rather than
// letting the caller believe its push landed.
func (g GatewayPusher) Push(ctx context.Context, townRoot string) (string, error) {
	doc, err := BuildWorkspaceDocument(townRoot)
	if err != nil {
		return "", err
	}
	endpoint, err := g.endpoint(WorkspacePath, purposePush)
	if err != nil {
		return "", err
	}
	token, err := readTokenFile(g.TokenFile)
	if err != nil {
		return "", err
	}
	// A document holds strings and a hash, so marshaling it cannot fail.
	body, _ := json.Marshal(doc)
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	// endpoint parsed and checked the URL and the method is fixed, so building
	// the request cannot fail; a branch for an error that cannot happen would
	// be dead code (gtwrap's bdgateway target builds its request the same way).
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.doer().Do(req)
	if err != nil {
		return "", fmt.Errorf("bdgateway: the gateway at %s did not answer, so the workspace was not pushed: %w", shown(redactedURL(g.effectiveURL(purposePush))), err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, pushResponseLimit))
	if err != nil {
		return "", fmt.Errorf("bdgateway: reading the gateway's answer: %w", err)
	}
	if g.Observe != nil {
		g.Observe(WorkspaceAnswer{
			Hash:   resp.Header.Get(WorkspaceHashHeader),
			Absent: workspaceAbsent(resp.StatusCode, data),
			Own:    IsOwnPush(ctx),
		})
	}
	if resp.StatusCode != http.StatusOK {
		return "", g.refusal(resp.StatusCode, data)
	}
	var result workspacePushResult
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("%w: the body is not a workspace answer: %w", ErrNoManifest, err)
	}
	if result.ManifestSHA == "" {
		return "", fmt.Errorf("%w: the body carries no manifest_sha", ErrNoManifest)
	}
	if result.ManifestSHA != doc.ManifestSHA {
		return "", fmt.Errorf("%w: sent %s, the gateway stored %s", ErrManifestDiffers, doc.ManifestSHA, shown(result.ManifestSHA))
	}
	return result.ManifestSHA, nil
}

// Probe asks the gateway for its counters with GET /v1/stats, using the same
// endpoint, token and client as a push, and observes the answer. Every gateway
// response carries the live tree's hash, so a probe finds a gateway whose
// workspace drifted (an empty one, say) without sending a document. A probe that
// gets no answer returns an error and observes nothing.
func (g GatewayPusher) Probe(ctx context.Context) error {
	endpoint, err := g.endpoint(statsPath, purposeRead)
	if err != nil {
		return err
	}
	token, err := readTokenFile(g.TokenFile)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	// endpoint checked the URL and the method is fixed, so building the request
	// cannot fail, as in Push.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.doer().Do(req)
	if err != nil {
		return fmt.Errorf("%w: the gateway at %s did not answer the probe: %w", ErrProbeNoAnswer, shown(redactedURL(g.effectiveURL(purposeRead))), err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, pushResponseLimit))
	if err != nil {
		return fmt.Errorf("bdgateway: reading the gateway's probe answer: %w", err)
	}
	if g.Observe != nil {
		g.Observe(WorkspaceAnswer{
			Hash:   resp.Header.Get(WorkspaceHashHeader),
			Absent: workspaceAbsent(resp.StatusCode, data),
		})
	}
	if resp.StatusCode != http.StatusOK {
		return g.refusal(resp.StatusCode, data)
	}
	return nil
}

// Stats reads the gateway's counters with GET /v1/stats, through the same
// endpoint, token file, client and timeout as Probe, and returns them as the
// typed view decodeGatewayStats builds. A non-200 answer is the gateway's
// refusal, a gateway that does not answer is an error, and a body that is not
// the stats answer is an error: none of them is a result with zero counters.
//
// A stats read observes nothing. Probe is the reconcile's observer of the
// workspace hash, and a panel's poll of the counters must not wake it.
func (g GatewayPusher) Stats(ctx context.Context) (GatewayStats, error) {
	endpoint, err := g.endpoint(statsPath, purposeRead)
	if err != nil {
		return GatewayStats{}, err
	}
	token, err := readTokenFile(g.TokenFile)
	if err != nil {
		return GatewayStats{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	// endpoint checked the URL and the method is fixed, so building the request
	// cannot fail, as in Probe.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.doer().Do(req)
	if err != nil {
		return GatewayStats{}, fmt.Errorf("bdgateway: the gateway at %s did not answer the stats read: %w", shown(redactedURL(g.effectiveURL(purposeRead))), err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, pushResponseLimit))
	if err != nil {
		return GatewayStats{}, fmt.Errorf("bdgateway: reading the gateway's stats answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return GatewayStats{}, g.refusal(resp.StatusCode, data)
	}
	stats, err := decodeGatewayStats(data)
	if err != nil {
		return GatewayStats{}, fmt.Errorf("bdgateway: the gateway's stats answer is not the stats body: %w", err)
	}
	return stats, nil
}

// CallsPage is a calls read's answer: the log's recent entries, oldest first,
// and the number of lines the log writer dropped, so a caller can tell a quiet
// window from a log that lost entries.
type CallsPage struct {
	Entries []CallEntry
	Dropped uint64
	// Matched is true when the gateway applied the match MatchingCalls sent; an
	// older gateway ignores it, and its entries are unmatched.
	Matched bool
}

// callsReadRefusal is a non-200 answer to a calls read that carries no refusal
// payload. Its text names the read, not a stored workspace (the push path's
// refusal), and it unwraps to ErrGatewayRefused so a caller matching the
// gateway's refusals as a class still matches.
type callsReadRefusal struct{ status int }

func (e callsReadRefusal) Error() string {
	return fmt.Sprintf("bdgateway: the gateway refused the calls read with HTTP %d", e.status)
}

func (e callsReadRefusal) Unwrap() error { return ErrGatewayRefused }

// Calls reads the call log's recent entries with GET /v1/calls: the entries
// stamped after since, oldest first, at most limit. It uses the same endpoint,
// token file, client and timeout as a probe, and returns the answer's entries in
// order and its dropped counter. A non-200 answer is a refusal carrying no
// entries; an answer over callsResponseLimit, a body that is not the calls
// answer, and an answer with no calls field are errors. A calls read observes
// nothing: it says nothing about the workspace hash.
func (g GatewayPusher) Calls(ctx context.Context, since time.Time, limit int) (CallsPage, error) {
	return g.calls(ctx, since, limit, false, "", callsResponseLimit)
}

// NewestCalls reads the call log's newest entries after since with newest=true
// up to newestCallsResponseLimit, refusing a 200 answer not marked "newest": true
// (an older gateway ignores the parameter and would answer the oldest calls).
func (g GatewayPusher) NewestCalls(ctx context.Context, since time.Time, limit int) (CallsPage, error) {
	return g.calls(ctx, since, limit, true, "", newestCallsResponseLimit)
}

// MatchingCalls reads the newest entries after since whose JSON line match, a Go
// regexp, matches, up to limit, as NewestCalls does with match sent too. The
// answer's Matched says whether the gateway applied the match; when it did not,
// the entries are the newest unmatched calls and the caller filters them.
func (g GatewayPusher) MatchingCalls(ctx context.Context, since time.Time, limit int, match string) (CallsPage, error) {
	return g.calls(ctx, since, limit, true, match, newestCallsResponseLimit)
}

func (g GatewayPusher) calls(ctx context.Context, since time.Time, limit int, newest bool, match string, bound int) (CallsPage, error) {
	endpoint, err := g.endpoint(callsPath, purposeRead)
	if err != nil {
		return CallsPage{}, err
	}
	token, err := readTokenFile(g.TokenFile)
	if err != nil {
		return CallsPage{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	query := url.Values{}
	query.Set("since", since.Format(time.RFC3339))
	query.Set("limit", strconv.Itoa(limit))
	if newest {
		query.Set("newest", "true")
	}
	if match != "" {
		query.Set("match", match)
	}
	// endpoint checked the URL and the method is fixed, so building the request
	// cannot fail, as in Probe.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.doer().Do(req)
	if err != nil {
		return CallsPage{}, fmt.Errorf("bdgateway: the gateway at %s did not answer the calls read: %w", shown(redactedURL(g.effectiveURL(purposeRead))), err)
	}
	defer func() { _ = resp.Body.Close() }()
	// The extra byte is how an answer at the limit is told from one past it: a
	// truncated page must not reach the decoder as a short list.
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(bound)+1))
	if err != nil {
		return CallsPage{}, fmt.Errorf("bdgateway: reading the gateway's calls answer: %w", err)
	}
	if len(data) > bound {
		return CallsPage{}, fmt.Errorf("bdgateway: the gateway's calls answer is over %d MiB", bound>>20)
	}
	if resp.StatusCode != http.StatusOK {
		var payload ErrorPayload
		if json.Unmarshal(data, &payload) == nil && payload.Code != "" {
			return CallsPage{}, g.refusal(resp.StatusCode, data)
		}
		return CallsPage{}, callsReadRefusal{status: resp.StatusCode}
	}
	// The calls field is a pointer so an answer with no calls key (or a null one)
	// is told from an empty log.
	var body struct {
		Calls   *[]CallEntry `json:"calls"`
		Dropped uint64       `json:"dropped"`
		Newest  bool         `json:"newest"`
		Matched bool         `json:"matched"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return CallsPage{}, fmt.Errorf("bdgateway: the gateway's calls answer is not the call log: %w", err)
	}
	if newest && !body.Newest {
		return CallsPage{}, errors.New("bdgateway: the gateway's calls answer is not marked newest, so it cannot be trusted to hold the newest calls")
	}
	if body.Calls == nil {
		return CallsPage{}, errors.New("bdgateway: the gateway's calls answer has no calls field")
	}
	return CallsPage{Entries: *body.Calls, Dropped: body.Dropped, Matched: body.Matched}, nil
}

// ReportedHash is the manifest hash the gateway reports it serves. It sends GET
// /v1/stats with the pusher's bearer token and reads WorkspaceHashHeader from a 200
// answer. The route is authenticated, so an answer that is not from the gateway
// with this token cannot pass: a 401 or 403 is ErrReportedHashRefused, any other
// status that is not 200 is an error, and a 200 with no header is
// ErrNoReportedHash. A caller compares the hash with the manifest of the tree it
// believes current.
func (g GatewayPusher) ReportedHash(ctx context.Context) (string, error) {
	endpoint, err := g.endpoint(statsPath, purposeRead)
	if err != nil {
		return "", err
	}
	token, err := readTokenFile(g.TokenFile)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	// endpoint checked the URL and the method is fixed, so building the request
	// cannot fail, as in Push.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.doer().Do(req)
	if err != nil {
		return "", fmt.Errorf("bdgateway: the gateway at %s did not answer, so its workspace hash was not read: %w", shown(redactedURL(g.effectiveURL(purposeRead))), err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("%w: %s answered %d", ErrReportedHashRefused, shown(redactedURL(g.effectiveURL(purposeRead))), resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("bdgateway: the gateway at %s answered %d to the workspace hash read, so its hash was not read", shown(redactedURL(g.effectiveURL(purposeRead))), resp.StatusCode)
	}
	hash := resp.Header.Get(WorkspaceHashHeader)
	if hash == "" {
		return "", fmt.Errorf("%w: the answer from %s carries no %s header", ErrNoReportedHash, shown(redactedURL(g.effectiveURL(purposeRead))), WorkspaceHashHeader)
	}
	return hash, nil
}

// requestPurpose says what a request is for, which decides both the URL it goes
// to and the plain-http hosts it may name: Push writes the workspace, and every
// read goes to the gateway.
type requestPurpose int

const (
	// purposePush is Push: it may use PushURL and the push Service.
	purposePush requestPurpose = iota
	// purposeRead is Probe, ReportedHash, Calls, NewestCalls and Stats: they never
	// use the push Service over plain http, whichever field named it.
	purposeRead
)

// effectiveURL is the base URL a request for purpose goes to. Push goes to
// PushURL when set, else URL: the push Service exists for the write. Probe,
// ReportedHash, Calls, NewestCalls and Stats go to URL when set, else PushURL,
// so a pusher configured with only a PushURL still reads.
func (g GatewayPusher) effectiveURL(purpose requestPurpose) string {
	if purpose == purposePush {
		if g.PushURL != "" {
			return g.PushURL
		}
		return g.URL
	}
	if g.URL != "" {
		return g.URL
	}
	return g.PushURL
}

// endpoint is the URL a request to path goes to, refusing a URL that is not http(s)
// with a host, that carries credentials or a query or fragment the endpoint does
// not take, or that would send the bearer token in the clear to another machine.
// A plain-http URL may name the push Service only when purpose is purposePush.
func (g GatewayPusher) endpoint(path string, purpose requestPurpose) (string, error) {
	raw := g.effectiveURL(purpose)
	if raw == "" {
		if purpose == purposePush {
			return "", fmt.Errorf("%w: set --gateway-url or %s, or %s for the push service", ErrNoGatewayURL, WorkspaceURLEnv, WorkspacePushURLEnv)
		}
		return "", fmt.Errorf("%w: set --gateway-url or %s", ErrNoGatewayURL, WorkspaceURLEnv)
	}
	u, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error quotes the whole URL, which may carry credentials, so
		// it is dropped rather than wrapped.
		return "", errors.New("bdgateway: invalid gateway URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("bdgateway: the gateway url %s is not an http or https URL with a host", shown(redactedURL(raw)))
	}
	if u.User != nil {
		return "", fmt.Errorf("bdgateway: the gateway url %s carries credentials, which the workspace endpoint does not take; the bearer token comes from the token file", shown(redactedURL(raw)))
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("bdgateway: the gateway url %s carries a query or fragment, which the workspace endpoint does not take", shown(redactedURL(raw)))
	}
	if u.Scheme == "http" && !localGatewayHost(u.Hostname()) &&
		!(purpose == purposePush && pushGatewayHost(u.Hostname())) {
		if purpose == purposePush {
			return "", fmt.Errorf("bdgateway: the gateway url %s is plain http to a host that is not this machine, so the bearer token would travel in the clear; use https, a loopback address, the bd gateway's in-cluster Service name (bd-gateway.gt.svc) or the push Service's (bd-gateway-push.gt.svc)", shown(redactedURL(raw)))
		}
		return "", fmt.Errorf("bdgateway: the gateway url %s is plain http to a host that is not this machine, so the bearer token would travel in the clear; use https, a loopback address or the bd gateway's in-cluster Service name (bd-gateway.gt.svc)", shown(redactedURL(raw)))
	}
	return strings.TrimSuffix(raw, "/") + path, nil
}

// localGatewayHosts are the names a container uses for the machine its Docker
// daemon runs on. The design binds the gateway to the Mac's loopback, and a
// container reaches it by one of these names, so these are the hosts a plain
// http gateway URL may name.
var localGatewayHosts = map[string]bool{
	"localhost":                true,
	"host.docker.internal":     true,
	"host.containers.internal": true,
	"gateway.docker.internal":  true,
}

// gatewayServiceName and gatewayServiceNamespace are the name and namespace the
// cluster gives the bd gateway's Deployment, container and Service
// (docs/design/bd-container.md, "The in-cluster gateway"), so bd-gateway.gt.svc
// is the only in-cluster Service a plain-http gateway URL may name. The name
// alone is not enough: the Service admission guard
// (deploy/k8s/bd-gateway-service-admission.yaml) binds namespace gt only, and
// deploy/k8s/update-admission.yaml pins the daemon's URL to
// http://bd-gateway.gt.svc:7440, so a Service called bd-gateway in another
// namespace is not this gateway and would receive the bearer token over plain
// http. They are spelled here rather than imported so the gateway client carries
// no dependency on the render packages; a render that renames the gateway or
// moves the town out of gt makes every in-cluster push refuse, naming this host,
// rather than trust a different Service.
const (
	gatewayServiceName      = "bd-gateway"
	gatewayServiceNamespace = "gt"
)

// localGatewayHost reports whether host is this machine, or the gateway itself
// in the cluster the caller runs in: a loopback address, one of the Docker host
// aliases, or the gateway's in-cluster Service name in the namespace its Service
// guard binds. Another Service's name, or the gateway's name in another
// namespace, is not this gateway, and plain http to it would send the bearer
// token in the clear to something that is not the gateway.
func localGatewayHost(host string) bool {
	if localGatewayHosts[strings.ToLower(host)] {
		return true
	}
	if gatewayServiceHost(host) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// gatewayServiceHost reports whether host is the cluster DNS name of the
// gateway's Service: bd-gateway.gt.svc, or the same with .cluster.local after it
// (the cluster render's default is http://bd-gateway.gt.svc:7440). Exactly those
// two shapes, every label a plain DNS label, so a bare "svc", a name that only
// contains svc (a.svc.evil.com, bd-gateway.svcx.example), a name with an empty
// label, another Service's name (dolt.gt.svc) and the gateway's name in another
// namespace (bd-gateway.openshell.svc) are not the gateway.
func gatewayServiceHost(host string) bool {
	labels := strings.Split(strings.ToLower(host), ".")
	switch {
	case len(labels) == 3 && labels[2] == "svc":
	case len(labels) == 5 && labels[2] == "svc" && labels[3] == "cluster" && labels[4] == "local":
	default:
		return false
	}
	if labels[0] != gatewayServiceName || labels[1] != gatewayServiceNamespace {
		return false
	}
	for _, l := range labels {
		if !dnsLabel(l) {
			return false
		}
	}
	return true
}

// pushGatewayServiceName is the Service the cluster render gives the daemon's
// push listener. The admission guard binds both gateway names in namespace gt,
// so the client pins the namespace rather than trusting the name alone.
const pushGatewayServiceName = "bd-gateway-push"

// pushGatewayHost reports whether host is the cluster DNS name of the push
// Service: bd-gateway-push.gt.svc, or the same with .cluster.local after it,
// case-insensitive and with every label a plain DNS label. It is the same
// strictness as gatewayServiceHost, so another namespace, a bare svc name,
// another Service and a suffix after cluster.local are not the push Service.
func pushGatewayHost(host string) bool {
	labels := strings.Split(strings.ToLower(host), ".")
	switch {
	case len(labels) == 3 && labels[2] == "svc":
	case len(labels) == 5 && labels[2] == "svc" && labels[3] == "cluster" && labels[4] == "local":
	default:
		return false
	}
	if labels[0] != pushGatewayServiceName || labels[1] != gatewayServiceNamespace {
		return false
	}
	for _, l := range labels {
		if !dnsLabel(l) {
			return false
		}
	}
	return true
}

// dnsLabel reports whether s is a non-empty DNS label: lowercase letters,
// digits and hyphens, not starting or ending with a hyphen.
func dnsLabel(s string) bool {
	if s == "" || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// redactedURL is raw without the credentials a URL may carry, for an error
// message an operator may paste elsewhere. A URL that does not parse is only
// bounded: there is no userinfo to strip from text that is not a URL.
func redactedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return shown(raw)
	}
	u.User = nil
	return shown(u.String())
}

// doer is the HTTP client a push uses: the injected one, or the real client
// bounded by pushTimeout when a caller named none.
func (g GatewayPusher) doer() HTTPDoer {
	if g.HTTP != nil {
		return g.HTTP
	}
	return &http.Client{Timeout: pushTimeout}
}

// refusal turns a non-200 answer into the one-line error the caller sees. The
// gateway's JSON code and message are quoted so the operator learns why; a body
// that is not that shape is named by its status alone, since captured output can
// hold anything.
func (g GatewayPusher) refusal(status int, data []byte) error {
	var payload ErrorPayload
	if err := json.Unmarshal(data, &payload); err == nil && payload.Code != "" {
		return fmt.Errorf("%w with HTTP %d: %s: %s", ErrGatewayRefused, status, payload.Code, payload.Message)
	}
	return fmt.Errorf("%w with HTTP %d, so the workspace was not stored", ErrGatewayRefused, status)
}

// workspaceAbsent reports whether an answer refuses because the workspace is not
// present. The gateway sends ErrNoWorkspace as a bad_request, the same code as its
// other bad requests, so the answer tells it apart only by the message the
// sentinel formats. The match uses that sentinel's text, so a rename there
// cannot leave this check matching a stale literal.
func workspaceAbsent(status int, data []byte) bool {
	var payload ErrorPayload
	return status == http.StatusBadRequest &&
		json.Unmarshal(data, &payload) == nil &&
		payload.Code == codeBadRequest &&
		strings.Contains(payload.Message, ErrNoWorkspace.Error())
}

// readTokenFile reads the bearer token from path: the file's content without
// surrounding whitespace, refused when it is empty or is not one short line. The
// token never reaches an error or a log.
func readTokenFile(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%w: set --token-file or %s", ErrNoTokenFile, WorkspaceTokenEnv)
	}
	f, err := os.Open(path) //nolint:gosec // G304: the operator names the token file
	if err != nil {
		return "", fmt.Errorf("bdgateway: opening the token file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, tokenFileLimit+1))
	if err != nil {
		return "", fmt.Errorf("bdgateway: reading the token file %s: %w", path, err)
	}
	if len(data) > tokenFileLimit {
		return "", fmt.Errorf("bdgateway: the token file %s is over %d bytes, so it does not hold one token", path, tokenFileLimit)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%w: %s", ErrEmptyToken, path)
	}
	return token, nil
}
