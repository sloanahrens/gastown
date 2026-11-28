package presubmit

import (
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// tokenItem is a token with its literal, or a directive comment with its text.
type tokenItem struct {
	tok token.Token
	lit string
}

// GoCommentOnly reports whether base and head, two versions of the Go source at
// path, give the same tokens and directive comments in the same order, so a
// change of only comments and layout is true while any other edit is false; a
// file importing "C" on either side is false, since its comments may be C code;
// and a source whose package clause or imports do not parse or that the scanner
// reports an error in is an error naming path and whether it is base or head
// (gt-czabx4).
func GoCommentOnly(path string, base, head []byte) (bool, error) {
	baseSig, baseImportsC, err := sourceSignature(path, "base", base)
	if err != nil {
		return false, err
	}
	headSig, headImportsC, err := sourceSignature(path, "head", head)
	if err != nil {
		return false, err
	}
	if baseImportsC || headImportsC {
		return false, nil
	}
	return slices.Equal(baseSig, headSig), nil
}

// sourceSignature returns one source's signature and whether it imports "C".
func sourceSignature(path, side string, src []byte) ([]tokenItem, bool, error) {
	// ImportsOnly stops after the imports, so a syntax error in a body is not
	// detected here, and the scanner below reports lexical errors only.
	parsed, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %s: %w", path, side, err)
	}
	for _, imp := range parsed.Imports {
		// Unquote as the go tool does, so a raw-string or escaped "C" is found;
		// a path that does not unquote is no import of C.
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err == nil && unquoted == "C" {
			return nil, true, nil
		}
	}

	fset := token.NewFileSet()
	var s scanner.Scanner
	var scanErr string
	s.Init(fset.AddFile(path, fset.Base(), len(src)), src, func(_ token.Position, msg string) {
		if scanErr == "" {
			scanErr = msg
		}
	}, scanner.ScanComments)

	sig := make([]tokenItem, 0, len(src)/4)
	for {
		_, tok, lit := s.Scan()
		if scanErr != "" {
			return nil, false, fmt.Errorf("%s: %s: %s", path, side, scanErr)
		}
		if tok == token.EOF {
			return sig, false, nil
		}
		switch tok {
		case token.COMMENT:
			// Keep a directive, which the go tool acts on; drop every other comment.
			if isDirectiveComment(lit) {
				sig = append(sig, tokenItem{tok: tok, lit: lit})
			}
		case token.SEMICOLON:
			// Compare an inserted semicolon's "\n" literal as the ";" one may have written.
			sig = append(sig, tokenItem{tok: tok, lit: ";"})
		default:
			sig = append(sig, tokenItem{tok: tok, lit: lit})
		}
	}
}

// isDirectiveComment reports whether the go tool acts on lit, rather than it
// being ordinary prose.
func isDirectiveComment(lit string) bool {
	for _, prefix := range [...]string{"//go:", "// +build ", "//export ", "//line ", "/*line "} {
		if strings.HasPrefix(lit, prefix) {
			return true
		}
	}
	return false
}
