package presubmit

import (
	"strings"
	"testing"
)

// TestGoCommentOnly holds one row per rule for judging a comment-and-layout edit (gt-czabx4).
func TestGoCommentOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		base    string
		head    string
		want    bool
		wantErr string
	}{
		// Comments and layout only.
		{"an own-line comment", "package x\n\n// old\nvar A = 1\n", "package x\n\n// new\nvar A = 1\n", true, ""},
		{"a trailing comment", "package x\n\nvar A = 1 // old\n", "package x\n\nvar A = 1 // new\n", true, ""},
		{"a multi-line block comment after a statement", "package x\n\nvar A = 1 /* old\n more */\nvar B = 2\n", "package x\n\nvar A = 1 /* new\n more */\nvar B = 2\n", true, ""},
		{"blank lines", "package x\n\nvar A = 1\n", "package x\n\n\n\nvar A = 1\n\n\n", true, ""},
		{"indentation", "package x\n\nfunc f() {\n\tvar A = 1\n\t_ = A\n}\n", "package x\n\nfunc f() {\n    var A = 1\n    _ = A\n}\n", true, ""},
		{"a written semicolon and an inserted one", "package x\n\nvar A = 1\n", "package x\n\nvar A = 1;\n", true, ""},
		{"a changed identifier", "package x\n\nvar A = 1\n", "package x\n\nvar B = 1\n", false, ""},
		{"a changed string literal", "package x\n\nvar S = \"a\"\n", "package x\n\nvar S = \"b\"\n", false, ""},
		{"a removed statement", "package x\n\nfunc f() {\n\tg()\n\th()\n}\n", "package x\n\nfunc f() {\n\tg()\n}\n", false, ""},
		{"//go: added", "package x\n\nfunc f() {}\n", "//go:build linux\n\npackage x\n\nfunc f() {}\n", false, ""},
		{"//go: removed", "//go:build linux\n\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n", false, ""},
		{"//go: moved past a token", "//go:build linux\n\npackage x\n\nfunc f() {}\n", "package x\n\n//go:build linux\nfunc f() {}\n", false, ""},
		{"// +build added", "package x\n\nfunc f() {}\n", "// +build linux\n\npackage x\n\nfunc f() {}\n", false, ""},
		{"// +build removed", "// +build linux\n\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n", false, ""},
		{"// +build moved past a token", "// +build linux\n\npackage x\n\nfunc f() {}\n", "package x\n\n// +build linux\nfunc f() {}\n", false, ""},
		{"//export added", "package x\n\nfunc Foo() {}\n", "package x\n\n//export Foo\nfunc Foo() {}\n", false, ""},
		{"//export removed", "package x\n\n//export Foo\nfunc Foo() {}\n", "package x\n\nfunc Foo() {}\n", false, ""},
		{"//export moved past a token", "package x\n\n//export Foo\nfunc Foo() {}\n", "package x\n\nfunc Foo() {}\n//export Foo\n", false, ""},
		{"//line added", "package x\n\nfunc f() {}\n", "//line foo.go:1\npackage x\n\nfunc f() {}\n", false, ""},
		{"//line removed", "//line foo.go:1\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n", false, ""},
		{"//line moved past a token", "//line foo.go:1\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n//line foo.go:1\n", false, ""},
		{"/*line added", "package x\n\nfunc f() {}\n", "/*line foo.go:1*/\npackage x\n\nfunc f() {}\n", false, ""},
		{"/*line removed", "/*line foo.go:1*/\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n", false, ""},
		{"/*line moved past a token", "/*line foo.go:1*/\npackage x\n\nfunc f() {}\n", "package x\n\nfunc f() {}\n/*line foo.go:1*/\n", false, ""},
		{"an edited directive", "package x\n\n//export Foo\nfunc Foo() {}\n", "package x\n\n//export Bar\nfunc Foo() {}\n", false, ""},
		{"an unchanged directive beside a changed comment", "package x\n\n//export Foo\n// old note\nfunc Foo() {}\n", "package x\n\n//export Foo\n// new note\nfunc Foo() {}\n", true, ""},
		// A file importing "C" has comments that may be C code.
		{"a file importing C is false although only a comment changed", "package x\n\n/* old */\nimport \"C\"\n\nvar A = 1\n", "package x\n\n/* new */\nimport \"C\"\n\nvar A = 1\n", false, ""},
		{"a raw-string import of C is false although only a comment changed", "package x\n\n/* old */\nimport `C`\n\nvar A = 1\n", "package x\n\n/* new */\nimport `C`\n\nvar A = 1\n", false, ""},
		{"an escaped import of C is false although only a comment changed", "package x\n\n/* old */\nimport \"\\x43\"\n\nvar A = 1\n", "package x\n\n/* new */\nimport \"\\x43\"\n\nvar A = 1\n", false, ""},
		{"a C string that is not an import leaves a comment edit true", "package x\n\nvar S = \"C\" // old\n", "package x\n\nvar S = \"C\" // new\n", true, ""},
		// A source that cannot be read is an error, not a verdict.
		{"an unparsable package clause at the base", "package\n", "package x\n", false, "x.go: base"},
		{"an unparsable package clause at the head", "package x\n", "package\n", false, "x.go: head"},
		{"an unparsable import block at the base", "package x\n\nimport (\n", "package x\n", false, "x.go: base"},
		{"a scanner error at the base", "package x\n\nvar s = \"open\n", "package x\n", false, "x.go: base"},
		{"a scanner error at the head", "package x\n", "package x\n\nvar s = \"open\n", false, "x.go: head"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := GoCommentOnly("x.go", []byte(tt.base), []byte(tt.head))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("GoCommentOnly error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("GoCommentOnly: %v", err)
			}
			if got != tt.want {
				t.Errorf("GoCommentOnly = %v, want %v", got, tt.want)
			}
		})
	}
}
