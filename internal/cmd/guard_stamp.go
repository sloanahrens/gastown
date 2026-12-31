package cmd

import (
	"crypto/sha256"
	"encoding/hex"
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
