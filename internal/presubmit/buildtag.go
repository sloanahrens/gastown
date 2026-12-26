package presubmit

import (
	"go/build/constraint"
	"slices"
	"strings"
)

// IntegrationTagged reports whether src is Go source that only compiles with
// the integration build tag set (gt-x8h50e).
//
// The integration vet compiles tagged tests without running them, so a check
// that lists those files must not count a file that builds without the tag
// (gt-9p2wh7). A //go:build line that does not parse counts as tagged, so the
// list errs toward listing a file.
//
// A source is tagged when its //go:build expression is false under every
// setting of the other tags while integration is off, and true under at least
// one setting with integration on (gt-qj4axh). It tries every setting of the
// tags the expression names, walking constraint.TagExpr, NotExpr, AndExpr and
// OrExpr.
func IntegrationTagged(src []byte) bool {
	for _, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "package ") {
			return false
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return true
		}
		tags := exprTags(expr, nil)
		return !anySetting(expr, tags, false) && anySetting(expr, tags, true)
	}
	return false
}

// exprTags appends to tags the tags named in expr, other than integration.
func exprTags(expr constraint.Expr, tags []string) []string {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		if e.Tag != "integration" && !slices.Contains(tags, e.Tag) {
			tags = append(tags, e.Tag)
		}
	case *constraint.NotExpr:
		return exprTags(e.X, tags)
	case *constraint.AndExpr:
		return exprTags(e.Y, exprTags(e.X, tags))
	case *constraint.OrExpr:
		return exprTags(e.Y, exprTags(e.X, tags))
	}
	return tags
}

// anySetting reports whether expr is true for some setting of tags when
// integration has the value integration.
func anySetting(expr constraint.Expr, tags []string, integration bool) bool {
	for mask := 0; mask < 1<<len(tags); mask++ {
		value := func(tag string) bool {
			if tag == "integration" {
				return integration
			}
			i := slices.Index(tags, tag)
			return i >= 0 && mask&(1<<i) != 0
		}
		if expr.Eval(value) {
			return true
		}
	}
	return false
}
