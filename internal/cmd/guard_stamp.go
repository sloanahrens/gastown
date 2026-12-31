package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/printer"
	"go/token"
	"hash"
	"os"
	"path/filepath"
	"strings"
)

const (
	// guardParserDir holds the parser whose non-test sources are part of the
	// stamp.
	guardParserDir = "../shellparse"

	// corpusContainerSuite, corpusDangerous and corpusTestScope are the
	// guard column's vocabulary; each names one classifier.
	corpusContainerSuite = "container_suite"
	corpusDangerous      = "dangerous"
	corpusTestScope      = "test_scope"
)

// guardFreezeGuards are the guards each of which must carry a row with the
// current stamp.
var guardFreezeGuards = []string{corpusContainerSuite, corpusDangerous, corpusTestScope}

const (
	// The stamp check's corpus, guard dir and parser dir under the worktree root.
	guardWorktreeCorpus    = "internal/cmd/testdata/guard_corpus.tsv"
	guardWorktreeGuards    = "internal/cmd"
	guardWorktreeParser    = "internal/shellparse"
	guardCorpusColumnDoc   = "guard, context, command, verdict, reason_key, bead, stamp"
	guardCorpusStampColumn = 6 // index of the stamp column in a split corpus row
)

// refuseUnstampedGuardChange refuses a file-mode submission whose guard sources
// carry a stamp no corpus row has, before the push: the gate fails such a
// branch at TestGuardChangeAddsCorpusRow and a sandbox seat runs no gate. It
// reads the worktree, not the diff. Only a worktree without guard sources
// (another rig) skips the check; stat, read, stamp and missing-corpus errors
// refuse naming their cause.
func refuseUnstampedGuardChange(g doneSeatGit) error {
	workDir := g.WorkDir()
	corpusPath := filepath.Join(workDir, guardWorktreeCorpus)
	_, err := os.Stat(corpusPath)
	if errors.Is(err, os.ErrNotExist) {
		// Guard sources with no corpus lost it; deleting it must not skip the check.
		guards, gerr := freezeSources(filepath.Join(workDir, guardWorktreeGuards), isGuardSource)
		if gerr != nil && !errors.Is(gerr, os.ErrNotExist) {
			err = gerr
		} else if len(guards) == 0 {
			return nil
		} else {
			return fmt.Errorf("cannot submit: the worktree holds guard sources but not the guard corpus %s; restore it with a row for each guard at the current stamp", guardWorktreeCorpus)
		}
	}
	if err != nil {
		return fmt.Errorf("cannot submit: checking whether the guard stamp applies: %w", err)
	}
	data, err := os.ReadFile(corpusPath)
	if err != nil {
		return fmt.Errorf("cannot submit: reading the guard corpus %s: %w", guardWorktreeCorpus, err)
	}
	stamp, err := guardSourceHash(filepath.Join(workDir, guardWorktreeGuards), filepath.Join(workDir, guardWorktreeParser))
	if err != nil {
		return fmt.Errorf("cannot submit: computing the guard source stamp: %w", err)
	}
	stamped := make(map[string]bool, len(guardFreezeGuards))
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		fields := strings.Split(line, "\t")
		if !strings.HasPrefix(line, "#") && strings.TrimSpace(line) != "" && len(fields) > guardCorpusStampColumn && fields[guardCorpusStampColumn] == stamp {
			stamped[fields[0]] = true
		}
	}
	var missing []string
	for _, guard := range guardFreezeGuards {
		if !stamped[guard] {
			missing = append(missing, guard)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("cannot submit: the guard sources carry stamp %s, and no row in %s carries that stamp for any of: %s; the gate fails this at TestGuardChangeAddsCorpusRow\n"+
		"Add a row for each missing guard to %s with %s in the stamp column; columns are %s, tab-separated, with the command a Go-quoted string, and the command must be new for that guard and context",
		stamp, guardWorktreeCorpus, strings.Join(missing, ", "), guardWorktreeCorpus, stamp, guardCorpusColumnDoc)
}

// isGuardSource reports whether a file name is one of the guard files the stamp
// covers. Test files are excluded by the caller.
func isGuardSource(name string) bool {
	return name == "tap_guard.go" || strings.HasPrefix(name, "tap_guard_")
}

// freezeSources lists the non-test .go files in dir whose names match, sorted
// by name. A dir that cannot be read is an error.
func freezeSources(dir string, match func(name string) bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var paths []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || !match(name) {
			continue
		}
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths, nil
}

// guardSourceHash is the stamp of the command guards: the sha256 of the
// normalized source of every guard file in guardDir, then of every non-test
// .go file in parserDir. A comment or a change of layout leaves it alone; a
// changed identifier or literal, a new guard file, or a changed parser moves
// it. A source that cannot be read or parsed is an error, never a stamp.
func guardSourceHash(guardDir, parserDir string) (string, error) {
	guards, err := freezeSources(guardDir, isGuardSource)
	if err != nil {
		return "", err
	}
	if len(guards) == 0 {
		return "", fmt.Errorf("guard dir %s holds no tap_guard source", guardDir)
	}
	parser, err := freezeSources(parserDir, func(string) bool { return true })
	if err != nil {
		return "", fmt.Errorf("parser: %w", err)
	}
	if len(parser) == 0 {
		return "", fmt.Errorf("parser dir %s holds no non-test .go source", parserDir)
	}
	h := sha256.New()
	for _, path := range append(guards, parser...) {
		if err := hashNormalizedGo(h, path); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashNormalizedGo writes the base name of path and its normalized source to h.
// The source is parsed without comments and printed through an empty FileSet,
// which resolves no source lines: the printer lays the tree out from its
// structure, so the layout of the source (and the blank line a removed comment
// leaves) does not reach the stamp. Printing through the parse's own FileSet
// would bring that layout back.
func hashNormalizedGo(h hash.Hash, path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	fmt.Fprintf(h, "%s\x00", filepath.Base(path))
	cfg := printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 8}
	if err := cfg.Fprint(h, token.NewFileSet(), file); err != nil {
		return fmt.Errorf("print %s: %w", path, err)
	}
	return nil
}
