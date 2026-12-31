package bdgateway

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The workspace is the small tree of bd's own files the gateway owns and gt
// pushes: the town's .beads/routes.jsonl, the town's
// .beads/formulas/<name>.formula.toml, a copy of those formulas at
// <rig>/.beads/formulas/<name>.formula.toml for each registered rig, each rig's
// .beads/redirect, and every .beads/{metadata.json,config.yaml,dolt-server.port}
// set the document carries — one per rig, and one per folder a route names that
// is not a rig. The design is docs/design/bd-container.md ("The workspace");
// the tree layout it pushes is the one the workspace proof
// (workspace_proof_integration_test.go) showed a real bd reading. The gateway
// serves PUT /v1/workspace from the store below; `gt bd workspace push` builds
// the document from the town copy.

const (
	// WorkspaceHashHeader carries the live tree's manifest hash on every gateway
	// response, so the forwarder can compare it with the files it believes
	// current and the doctor can report a mismatch as drift.
	WorkspaceHashHeader = "X-Bd-Workspace"

	// MaxWorkspaceFileBytes bounds one workspace file. Every file here is bd
	// configuration or a formula: a few lines, or for routes.jsonl one short line
	// per rig.
	MaxWorkspaceFileBytes = 256 << 10

	// MaxWorkspaceTotalBytes bounds the whole tree. The tree carries the town's
	// formulas under the town's beads directory and under each registered rig's,
	// one copy per rig: the town's 21 formulas are about 160 KiB, so a town with
	// ten rigs carries eleven copies, about 1.74 MB, and this cap leaves room
	// for more formulas and rigs. A document over it would mean a caller that is
	// not pushing bd's files and the town's formulas.
	MaxWorkspaceTotalBytes = 4 << 20

	// MaxWorkspaceDocumentBytes bounds the JSON body of a push. JSON escaping can
	// expand one byte to six ("\u00XX"), so a tree at the total cap can arrive as
	// a body six times the cap (24 MiB); this leaves room for that and the
	// manifest.
	MaxWorkspaceDocumentBytes = 28 << 20
)

// The workspace store's named refusals. Put and OpenWorkspaceStore wrap one of
// these, so a caller and the HTTP layer match on the error rather than on
// message text. Every refusal leaves the live tree as it was: validation
// happens before the store writes anything.
var (
	// ErrWorkspacePath is a file path that is not a clean relative path inside
	// the workspace: absolute, a backslash, an empty, "." or ".." component, or
	// a spelling path.Clean would change.
	ErrWorkspacePath = errors.New("bdgateway: workspace path refused")
	// ErrWorkspaceFileName is a file name outside the names the gateway serves:
	// the fixed names below, each directly under a .beads directory, or a town
	// formula. It is also a formula entry that is not a regular file.
	ErrWorkspaceFileName = errors.New("bdgateway: workspace file name refused")
	// ErrWorkspaceFileTooLarge is one file over MaxWorkspaceFileBytes.
	ErrWorkspaceFileTooLarge = errors.New("bdgateway: workspace file over the size cap")
	// ErrWorkspaceTooLarge is the whole document over MaxWorkspaceTotalBytes.
	ErrWorkspaceTooLarge = errors.New("bdgateway: workspace over the size cap")
	// ErrWorkspaceNoFiles is a document that pushes no file. bd reads no empty
	// workspace, and an empty push is a caller bug rather than a clean tree.
	ErrWorkspaceNoFiles = errors.New("bdgateway: workspace document has no files")
	// ErrWorkspaceManifestMismatch is a document whose manifest_sha is absent or
	// differs from the hash of the files it carries: the pusher sent content
	// other than what it hashed.
	ErrWorkspaceManifestMismatch = errors.New("bdgateway: workspace manifest does not match the files")
	// ErrWorkspaceExternalProject is a document whose rig config names an external
	// project that does not resolve to a .beads directory in the tree, so a
	// cross-rig wait on it could never end.
	ErrWorkspaceExternalProject = errors.New("bdgateway: workspace external project refused")
	// ErrWorkspacePathCollision is two paths of one document that a single tree
	// cannot hold, because one of them would be a directory of the other.
	ErrWorkspacePathCollision = errors.New("bdgateway: workspace paths collide")
	// ErrWorkspaceRoot is a store root the gateway will not own: empty, not a
	// directory, or a tree holding an entry the store did not write.
	ErrWorkspaceRoot = errors.New("bdgateway: bad workspace root")
	// ErrWorkspaceSwap is a push that failed while building or publishing the
	// temp tree. The previous tree is restored where the filesystem allows.
	ErrWorkspaceSwap = errors.New("bdgateway: workspace swap failed")
	// ErrWorkspaceLiveTreeLost is a swap that could neither publish its tree nor
	// restore the previous one: no tree is live at the root, so the store serves
	// the empty workspace, and a later Open or push recovers the tree the swap
	// moved aside.
	ErrWorkspaceLiveTreeLost = errors.New("bdgateway: workspace live tree lost")
	// ErrWorkspaceLock is a workspace lock that cannot be taken or released: the lock
	// file cannot be opened or locked, or its release fails.
	ErrWorkspaceLock = errors.New("bdgateway: workspace lock failed")
	// ErrWorkspaceLockTimeout is the workspace lock still held by another process
	// at the deadline. It maps to 503 workspace_lock_timeout.
	ErrWorkspaceLockTimeout = errors.New("bdgateway: workspace lock timeout")
)

// workspaceFileNames is every fixed file a pushed document may hold, by base
// name. The town builder reads no other file into the workspace, so a document
// naming another name is refused rather than written where nothing reads it.
// The files bd itself writes into a live workspace are not here: they are
// bdRuntimeFileNames, admitted by the readiness walk only, never by a push. The
// town's formulas are the one set of names that varies; townFormulaPath admits
// them.
var workspaceFileNames = map[string]bool{
	"metadata.json":    true,
	"config.yaml":      true,
	"redirect":         true,
	"dolt-server.port": true,
	"routes.jsonl":     true,
}

// bdRuntimeFileNames is the closed set of files bd writes into a live
// workspace while it runs: ".local_version" and "last-touched" inside a
// .beads directory, and ".beads.gate.lock" beside one. They are not part of a
// pushed document, so a push naming any of them is refused; the live tree's
// walk (readTreeDir) admits them so the readiness check and a restart read a
// workspace bd has been running in.
var bdRuntimeFileNames = map[string]bool{
	".beads.gate.lock": true,
	".local_version":   true,
	"last-touched":     true,
}

// isBDRuntimeFile reports whether name is one of bdRuntimeFileNames at a place
// bd writes it: directly inside a .beads directory, or, for ".beads.gate.lock",
// directly beside one. besideBeads says whether the directory holding name
// also holds a .beads directory. The base name alone is not enough: the same
// name anywhere else is not a file bd writes.
func isBDRuntimeFile(name string, besideBeads bool) bool {
	parts := strings.Split(name, "/")
	base := parts[len(parts)-1]
	if !bdRuntimeFileNames[base] {
		return false
	}
	if base == ".beads.gate.lock" {
		return besideBeads
	}
	return len(parts) >= 2 && parts[len(parts)-2] == ".beads"
}

// validateLiveTreePath checks one path of a live tree on disk: the push rules,
// or a file bd writes into the workspace while it runs. Only the live-tree walk
// uses it; a pushed document is held to validateWorkspacePath, so no runtime
// file name can reach the tree through a push.
func validateLiveTreePath(name string, besideBeads bool) error {
	if isBDRuntimeFile(name, besideBeads) {
		return nil
	}
	return validateWorkspacePath(name)
}

// formulaDirName and formulaSuffix name a formula's place in a beads
// directory: bd cooks `<beads>/formulas/<name>.formula.toml`. internal/formula
// keeps the same suffix unexported, so it is repeated here for both sides of the
// workspace to share.
const (
	formulaDirName = "formulas"
	formulaSuffix  = ".formula.toml"
)

// isFormulaFileName reports whether name is a formula's file name: a formula
// name followed by .formula.toml. The bare suffix names no formula.
func isFormulaFileName(name string) bool {
	return len(name) > len(formulaSuffix) && strings.HasSuffix(name, formulaSuffix)
}

// townFormulaPath reports whether a path's parts are the one shape a town
// formula takes: `.beads/formulas/<name>.formula.toml`, exactly one directory
// under the town's own beads directory, where bd looks for the formula a sling
// cooks.
func townFormulaPath(parts []string) bool {
	return len(parts) == 3 && parts[0] == ".beads" && parts[1] == formulaDirName && isFormulaFileName(parts[2])
}

// rigFormulaPath reports whether a path's parts are the one shape a town
// formula's copy under a rig takes: `<rig>/.beads/formulas/<name>.formula.toml`,
// the rig one path element, exactly one directory under the rig's beads
// directory. That is where a bd whose BEADS_DIR names the rig reads formulas, so
// the builder pushes a copy there. A deeper path and any other name are refused
// by validateWorkspacePath.
func rigFormulaPath(parts []string) bool {
	return len(parts) == 4 && parts[1] == ".beads" && parts[2] == formulaDirName && isFormulaFileName(parts[3])
}

// WorkspaceDocument is the body of PUT /v1/workspace: every file of the tree,
// keyed by its slash-separated path relative to the workspace root, and the
// hash the pusher computed for those files with WorkspaceManifest.
type WorkspaceDocument struct {
	ManifestSHA string            `json:"manifest_sha"`
	Files       map[string]string `json:"files"`
}

// WorkspaceManifest returns the manifest hash of a workspace's files: sha256
// over the sorted paths and their contents, domain-separated so it cannot equal
// a hash of the same bytes in another protocol. The path, its length and its
// content are each delimited, so no two different trees hash alike. It is
// independent of map order and of the tree's on-disk layout, which is what
// makes a restart recompute the same value. A push must call this function rather
// than its own hash: the gateway refuses a document whose manifest_sha differs.
func WorkspaceManifest(files map[string]string) string {
	h := sha256.New()
	h.Write([]byte("gt-workspace-v1\x00"))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name]
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write([]byte(strconv.Itoa(len(content))))
		h.Write([]byte{0})
		h.Write([]byte(content))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// validatedManifest checks a document against every rule the workspace has and
// returns the manifest hash of its files. Nothing here touches the live tree,
// so a refusal leaves it unchanged.
func validatedManifest(doc WorkspaceDocument) (string, error) {
	if len(doc.Files) == 0 {
		return "", ErrWorkspaceNoFiles
	}
	total := 0
	names := slices.Sorted(maps.Keys(doc.Files))
	for i, name := range names {
		if err := validateWorkspacePath(name); err != nil {
			return "", err
		}
		// A path that is also a directory of another path in the document cannot
		// exist in one tree: the write fails on the file that is already there,
		// which the store would report as a disk failure. In sorted order such a
		// pair is always adjacent, so one comparison finds it before any write.
		if i > 0 && strings.HasPrefix(name, names[i-1]+"/") {
			return "", fmt.Errorf("%w: %q would be a directory of %q", ErrWorkspacePathCollision, shown(names[i-1]), shown(name))
		}
		size := len(doc.Files[name])
		if size > MaxWorkspaceFileBytes {
			return "", fmt.Errorf("%w: %q is %d bytes, cap %d", ErrWorkspaceFileTooLarge, shown(name), size, MaxWorkspaceFileBytes)
		}
		total += size
		if total > MaxWorkspaceTotalBytes {
			return "", fmt.Errorf("%w: over %d bytes at %q", ErrWorkspaceTooLarge, MaxWorkspaceTotalBytes, shown(name))
		}
	}
	manifest := WorkspaceManifest(doc.Files)
	if doc.ManifestSHA != manifest {
		return "", fmt.Errorf("%w: sent %q, files hash to %s", ErrWorkspaceManifestMismatch, shown(doc.ManifestSHA), manifest)
	}
	if err := checkExternalProjects(doc.Files); err != nil {
		return "", fmt.Errorf("%w: %w", ErrWorkspaceExternalProject, err)
	}
	return manifest, nil
}

// validateWorkspacePath checks one relative path. The rules are the design's
// ("relative, no .., only the workspace file names above") plus the `.beads`
// parent every one of those files sits under, which keeps a path from landing in
// a directory bd does not read or beside the tree's root. The town's formulas
// are the one other kind of name, in the two shapes a cook reads them from:
// `.beads/formulas/<name>.formula.toml` for the town's own beads directory and
// `<rig>/.beads/formulas/<name>.formula.toml` for a registered rig's, each
// exactly one level under formulas. Every other depth and name is refused.
func validateWorkspacePath(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty path", ErrWorkspacePath)
	}
	if strings.Contains(name, `\`) {
		return fmt.Errorf("%w: %q has a backslash", ErrWorkspacePath, shown(name))
	}
	if strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: %q has a NUL byte", ErrWorkspacePath, shown(name))
	}
	if path.IsAbs(name) {
		return fmt.Errorf("%w: %q is absolute", ErrWorkspacePath, shown(name))
	}
	if path.Clean(name) != name {
		return fmt.Errorf("%w: %q is not a clean relative path", ErrWorkspacePath, shown(name))
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: %q has a %q component", ErrWorkspacePath, shown(name), part)
		}
	}
	if townFormulaPath(parts) || rigFormulaPath(parts) {
		return nil
	}
	if len(parts) < 2 || parts[len(parts)-2] != ".beads" {
		return fmt.Errorf("%w: %q is not directly in a .beads directory and is not a town formula", ErrWorkspaceFileName, shown(name))
	}
	if base := parts[len(parts)-1]; !workspaceFileNames[base] {
		return fmt.Errorf("%w: %q is not one of the workspace's files", ErrWorkspaceFileName, shown(base))
	}
	return nil
}

// shown bounds text the caller sent before it reaches an error message, so a
// path or hash of any length cannot bloat a response.
func shown(text string) string {
	const max = 128
	if len(text) <= max {
		return text
	}
	return text[:max] + "..."
}

// fsMsg is the text of a filesystem error without the path it names: the
// operation and the cause, bounded. An error from the disk echoes whatever name
// is on it, which can be any length, and the response must not.
func fsMsg(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return shown(pe.Op + ": " + pe.Err.Error())
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return shown(le.Op + ": " + le.Err.Error())
	}
	return shown(err.Error())
}

// workspaceFS is the store's filesystem seam. The real one is osWorkspaceFS;
// tests replace one call to drive an error branch that a healthy disk cannot.
// tryLock, now and pause are the workspace lock's seam: one non-blocking attempt
// at the lock file, and the clock the wait reads, so a test drives the timeout
// without a real second process or a real sleep.
type workspaceFS struct {
	lstat     func(path string) (os.FileInfo, error)
	readFile  func(path string) ([]byte, error)
	readDir   func(path string) ([]os.DirEntry, error)
	mkdirTemp func(dir, pattern string) (string, error)
	mkdirAll  func(path string, perm os.FileMode) error
	removeAll func(path string) error
	writeFile func(path string, data []byte, perm os.FileMode) error
	rename    func(oldpath, newpath string) error
	tryLock   func(path string) (release func() error, busy bool, err error)
	now       func() time.Time
	pause     func(d time.Duration)
}

// osWorkspaceFS is the seam's production value.
func osWorkspaceFS() workspaceFS {
	return workspaceFS{
		lstat:     os.Lstat,
		readFile:  os.ReadFile,
		readDir:   os.ReadDir,
		mkdirTemp: os.MkdirTemp,
		mkdirAll:  os.MkdirAll,
		removeAll: os.RemoveAll,
		writeFile: os.WriteFile,
		rename:    os.Rename,
		tryLock:   osTryLock,
		now:       time.Now,
		pause:     time.Sleep,
	}
}

// WorkspaceStore owns one workspace tree on disk and the manifest hash of the
// tree it last published. It is safe for concurrent use: every push runs under
// one mutex, so two pushes racing never interleave their temp trees. Across
// processes, a push and the open that recovers the tree take the workspace lock
// (workspace_lock.go), so a second gateway on the same volume waits its turn.
type WorkspaceStore struct {
	root     string
	mu       sync.Mutex
	manifest string
	fs       workspaceFS
}

// OpenWorkspaceStore takes ownership of the tree at root. It creates no tree: the
// only file it makes is the workspace lock beside root, taken for the recovery
// and read below. A missing root is an empty workspace; an existing one
// must hold only entries the store itself would write, so a foreign tree is
// refused rather than hashed and served. The store swaps
// the root directory itself, so root's parent must exist and be on the writable
// volume: a mount point cannot be renamed, and a push against one fails with the
// old tree still live.
func OpenWorkspaceStore(root string) (*WorkspaceStore, error) {
	return openWorkspaceStore(root, osWorkspaceFS())
}

// openWorkspaceStore is OpenWorkspaceStore with the filesystem seam exposed, so
// tests can drive the read failures a healthy disk does not produce.
func openWorkspaceStore(root string, fsys workspaceFS) (*WorkspaceStore, error) {
	if root == "" {
		return nil, fmt.Errorf("%w: empty path", ErrWorkspaceRoot)
	}
	s := &WorkspaceStore{root: root, fs: fsys}
	// Recovery and the read run under the workspace lock, so an open that finds
	// another process mid-swap waits for it to finish and never restores the tree
	// that process moved aside.
	release, err := s.acquireLock()
	if err != nil {
		return nil, err
	}
	files, restored, err := s.recoverSwapped()
	if err == nil && !restored {
		files, err = s.readTree()
	}
	if releaseErr := release(); releaseErr != nil {
		err = errors.Join(err, fmt.Errorf("%w: releasing the lock: %s", ErrWorkspaceLock, fsMsg(releaseErr)))
	}
	if err != nil {
		return nil, err
	}
	s.manifest = WorkspaceManifest(files)
	return s, nil
}

// recoverSwapped restores the previous tree when the process stopped between
// the two renames a replacement makes: the root is absent and the tree moved
// aside is still there. Recovering here is what keeps a crash from turning a
// pushed workspace into an empty one, and it runs on Open and before a push
// writes anything, so a later sweep never removes the only copy of the tree. The
// moved-aside tree is read and checked before it is renamed, so a tree the store
// cannot serve is refused in place rather than published. A root that exists is
// left alone; the tree beside it is then a leftover the next push sweeps. The
// returned files are the restored tree's, and restored reports whether there was
// one.
func (s *WorkspaceStore) recoverSwapped() (map[string]string, bool, error) {
	if _, err := s.fs.lstat(s.root); err == nil {
		return nil, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, fmt.Errorf("%w: reading the live tree: %s", ErrWorkspaceRoot, fsMsg(err))
	}
	info, err := s.fs.lstat(s.oldPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("%w: reading the tree a swap moved aside: %s", ErrWorkspaceRoot, fsMsg(err))
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("%w: %s is not a directory", ErrWorkspaceRoot, shown(s.oldPath()))
	}
	files, err := s.readTreeAt(s.oldPath())
	if err != nil {
		return nil, false, err
	}
	if err := s.fs.rename(s.oldPath(), s.root); err != nil {
		return nil, false, fmt.Errorf("%w: restoring the tree a swap moved aside: %s", ErrWorkspaceRoot, fsMsg(err))
	}
	return files, true, nil
}

// Manifest returns the manifest hash of the live tree. Every gateway response
// carries it in WorkspaceHashHeader (AddWorkspaceHeader).
func (s *WorkspaceStore) Manifest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manifest
}

// Loaded reports whether the store holds a workspace tree: a push it accepted
// or a tree it read at open. A fresh volume is an empty workspace, which is not
// a loaded one: bd cannot run without the files.
func (s *WorkspaceStore) Loaded() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manifest != WorkspaceManifest(nil)
}

// WorkspacePresent reports whether root holds a workspace tree a gateway would
// serve, for a health check in another process. It reads the tree the same way
// OpenWorkspaceStore does and never recovers or swaps it, so it can run while
// the gateway is pushing: a root briefly absent during the swap reads as no
// workspace, and no write is made. An absent root is not an error.
func WorkspacePresent(root string) (bool, error) {
	if root == "" {
		return false, fmt.Errorf("%w: empty path", ErrWorkspaceRoot)
	}
	s := &WorkspaceStore{root: root, fs: osWorkspaceFS()}
	files, err := s.readTree()
	if err != nil {
		return false, err
	}
	return len(files) > 0, nil
}

// readTree loads and checks the live tree. The checks are the push rules, so a
// tree the store would not accept from a pusher is not one it serves either.
func (s *WorkspaceStore) readTree() (map[string]string, error) {
	return s.readTreeAt(s.root)
}

// readTreeAt loads and checks the tree at root, which is the live tree or one a
// swap moved aside.
func (s *WorkspaceStore) readTreeAt(root string) (map[string]string, error) {
	info, err := s.fs.lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrWorkspaceRoot, fsMsg(err))
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrWorkspaceRoot, shown(root))
	}
	files := map[string]string{}
	total := 0
	if err := s.readTreeDir(root, "", files, &total); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrWorkspaceRoot, fsMsg(err))
	}
	return files, nil
}

// readTreeDir adds every file under dir to files, keyed by its path from the
// root, and checks it against the live-tree rules: the push rules plus the
// files bd writes into the workspace while it runs (validateLiveTreePath).
// prefix is that path so far, in slash form. Directories are walked through the
// filesystem seam rather than filepath.WalkDir, so every read failure is one a
// test can drive.
func (s *WorkspaceStore) readTreeDir(dir, prefix string, files map[string]string, total *int) error {
	entries, err := s.fs.readDir(dir)
	if err != nil {
		return err
	}
	// A nested directory with no entries is a directory bd or the executor made.
	// It holds no file, so the walk below adds nothing for it and it is ignored:
	// the files, the manifest and the drift hash are the same with or without it.
	// bd writes its lock file beside a .beads directory, so the lock is admitted
	// only in a directory that holds one.
	besideBeads := false
	for _, entry := range entries {
		if entry.Name() == ".beads" && entry.IsDir() {
			besideBeads = true
			break
		}
	}
	for _, entry := range entries {
		name := path.Join(prefix, entry.Name())
		if entry.IsDir() {
			// A directory named like a file bd writes is not one of them, and
			// descending into it would admit its files under a runtime name: a
			// ".beads.gate.lock" directory holding a ".beads" of its own passes
			// the push rules for the files beneath it. The name alone refuses it
			// wherever the directory stands, since no place makes it a file bd
			// writes.
			if bdRuntimeFileNames[entry.Name()] {
				return fmt.Errorf("%w: %q is a directory, not a file bd writes", ErrWorkspacePath, shown(name))
			}
			if err := s.readTreeDir(filepath.Join(dir, entry.Name()), name, files, total); err != nil {
				return err
			}
			continue
		}
		if err := validateLiveTreePath(name, besideBeads); err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: %q is not a regular file", ErrWorkspacePath, shown(name))
		}
		content, err := s.fs.readFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		if len(content) > MaxWorkspaceFileBytes {
			return fmt.Errorf("%w: %q is %d bytes, cap %d", ErrWorkspaceFileTooLarge, shown(name), len(content), MaxWorkspaceFileBytes)
		}
		*total += len(content)
		if *total > MaxWorkspaceTotalBytes {
			return fmt.Errorf("%w: over %d bytes at %q", ErrWorkspaceTooLarge, MaxWorkspaceTotalBytes, shown(name))
		}
		files[name] = string(content)
	}
	return nil
}

// Put validates a document, recovers a previous tree a failed swap left beside
// the root, builds the document's tree beside the live one, and publishes it,
// returning the manifest hash now served. A document refusal happens before the
// store writes anything; a failure while building or publishing leaves the
// previous tree live (see swap). The whole sequence runs under the workspace
// lock, so another gateway process cannot publish over a swap in flight.
func (s *WorkspaceStore) Put(doc WorkspaceDocument) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	release, err := s.acquireLock()
	if err != nil {
		return "", err
	}
	manifest, err := s.putLocked(doc)
	if releaseErr := release(); releaseErr != nil {
		// The publish, if it ran, already happened; the caller learns the lock
		// could not be released rather than being told a clean push.
		return "", errors.Join(err, fmt.Errorf("%w: releasing the lock: %s", ErrWorkspaceLock, fsMsg(releaseErr)))
	}
	return manifest, err
}

// putLocked is Put's body, run with the workspace lock held.
func (s *WorkspaceStore) putLocked(doc WorkspaceDocument) (string, error) {
	// A swap whose restore failed left the previous tree beside the root and no
	// tree live (ErrWorkspaceLiveTreeLost). Recovering it comes first, before the
	// document is looked at and before anything is swept, so a push that is then
	// refused still leaves the previous tree live, and the sweep removes only a
	// leftover copy.
	files, restored, err := s.recoverSwapped()
	if err != nil {
		return "", err
	}
	if !restored {
		// Another process may have published since this store last read the tree.
		// The manifest is read from the tree under the lock, so it reports that
		// process's push rather than this store's last one. A read failure is
		// refused here as a swap failure, before anything is written.
		if files, err = s.readTree(); err != nil {
			return "", fmt.Errorf("%w: reading the live tree under the lock: %w", ErrWorkspaceSwap, err)
		}
	}
	s.manifest = WorkspaceManifest(files)
	manifest, err := validatedManifest(doc)
	if err != nil {
		return "", err
	}
	// The sweep runs only once a live root exists: with none, a tree beside it
	// is a copy the store could not recover, and it is never removed.
	if _, err := s.fs.lstat(s.root); err == nil {
		if err := s.sweep(); err != nil {
			return "", err
		}
	}
	tmp, err := s.fs.mkdirTemp(s.parent(), s.base()+".new.")
	if err != nil {
		return "", fmt.Errorf("%w: creating the temp tree: %s", ErrWorkspaceSwap, fsMsg(err))
	}
	if err := s.writeTree(tmp, doc.Files); err != nil {
		return "", errors.Join(err, s.removeTempTree(tmp))
	}
	if err := s.swap(tmp); err != nil {
		// The restore failed too, so no tree is live at the root: the store now
		// serves the empty workspace, and the header must name that tree, not the
		// one a later Open or push recovers from beside the root.
		if errors.Is(err, ErrWorkspaceLiveTreeLost) {
			s.manifest = WorkspaceManifest(map[string]string{})
		}
		return "", err
	}
	s.manifest = manifest
	return manifest, nil
}

// writeTree writes every file of the document under root, in sorted path order
// so a failure is reproducible. Parent directories are created as needed; the
// paths were validated, so no write can leave the temp tree.
func (s *WorkspaceStore) writeTree(root string, files map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := s.fs.mkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("%w: creating %q: %s", ErrWorkspaceSwap, shown(name), fsMsg(err))
		}
		if err := s.fs.writeFile(target, []byte(files[name]), 0o600); err != nil {
			return fmt.Errorf("%w: writing %q: %s", ErrWorkspaceSwap, shown(name), fsMsg(err))
		}
	}
	return nil
}

// swap publishes the temp tree at the root. A first push is one rename, which
// is atomic. A replacement moves the live tree aside, publishes the new one and
// leaves the old for the next sweep: if the publish fails, the old tree is
// moved back. When even that rename fails, the error wraps
// ErrWorkspaceLiveTreeLost, which tells the caller no tree is live. Between the
// two renames the root is briefly absent, never half-written; a reader in that
// window sees a missing tree, not a mixed one, and a process that stops there
// is recovered by the next Open. A rename that cannot run at all (the root is a
// mount point, say) fails before the live tree moves.
func (s *WorkspaceStore) swap(tmp string) error {
	old := s.oldPath()
	_, err := s.fs.lstat(s.root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := s.fs.rename(tmp, s.root); err != nil {
			return errors.Join(fmt.Errorf("%w: publishing the first tree: %s", ErrWorkspaceSwap, fsMsg(err)), s.removeTempTree(tmp))
		}
		return nil
	case err != nil:
		return errors.Join(fmt.Errorf("%w: reading the live tree: %s", ErrWorkspaceSwap, fsMsg(err)), s.removeTempTree(tmp))
	}
	if err := s.fs.rename(s.root, old); err != nil {
		return errors.Join(fmt.Errorf("%w: moving the live tree aside: %s", ErrWorkspaceSwap, fsMsg(err)), s.removeTempTree(tmp))
	}
	if err := s.fs.rename(tmp, s.root); err != nil {
		joined := []error{fmt.Errorf("%w: publishing the new tree: %s", ErrWorkspaceSwap, fsMsg(err))}
		if restoreErr := s.fs.rename(old, s.root); restoreErr != nil {
			joined = append(joined, fmt.Errorf("%w: the previous tree could not be restored: %s", ErrWorkspaceLiveTreeLost, fsMsg(restoreErr)))
		}
		joined = append(joined, s.removeTempTree(tmp))
		return errors.Join(joined...)
	}
	return nil
}

// sweep removes the trees a finished or interrupted push left beside the live
// one. It runs before a push writes anything, so a sweep failure refuses the
// push with the live tree untouched; it never runs on Open, where a leftover
// from a crash must not keep the gateway from booting. A failed removal after a
// successful publish is the same leftover, cleaned by the next push.
func (s *WorkspaceStore) sweep() error {
	entries, err := s.fs.readDir(s.parent())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: reading the store directory: %s", ErrWorkspaceSwap, fsMsg(err))
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != s.base()+".old" && !strings.HasPrefix(name, s.base()+".new.") {
			continue
		}
		if err := s.fs.removeAll(filepath.Join(s.parent(), name)); err != nil {
			return fmt.Errorf("%w: removing the leftover tree %q: %s", ErrWorkspaceSwap, shown(name), fsMsg(err))
		}
	}
	return nil
}

// removeTempTree removes an abandoned temp tree. Callers join the error onto
// the one that already failed the push.
func (s *WorkspaceStore) removeTempTree(path string) error {
	if err := s.fs.removeAll(path); err != nil {
		return fmt.Errorf("removing the temp tree: %s", fsMsg(err))
	}
	return nil
}

// parent is the directory holding the live tree and its temp siblings: one
// filesystem, so a rename is atomic.
func (s *WorkspaceStore) parent() string { return filepath.Dir(s.root) }

// base is the live tree's name under parent, and the prefix its temp siblings
// share.
func (s *WorkspaceStore) base() string { return filepath.Base(s.root) }

// oldPath is where a replacement moves the live tree before publishing the new
// one. The fixed name is safe because Put holds the store's one mutex.
func (s *WorkspaceStore) oldPath() string {
	return filepath.Join(s.parent(), s.base()+".old")
}
