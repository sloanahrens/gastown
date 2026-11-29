package docslint

import (
	"reflect"
	"testing"
)

// TestMermaidTable drives each refusal and the passing shapes over the fake FS.
func TestMermaidTable(t *testing.T) {
	t.Parallel()
	every := ""
	for _, typ := range []string{"graph TB", "flowchart LR", "sequenceDiagram", "classDiagram", "stateDiagram", "stateDiagram-v2", "erDiagram", "gantt", "pie", "journey", "mindmap", "timeline", "C4Context"} {
		every += fence + "mermaid\n" + typ + "\n  A --> B\n" + fence + "\n"
	}
	tests := []struct {
		name  string
		files memFS
		want  []string
	}{
		{"unknown type is reported on the type line", memFS{"docs/guide.md": "# Guide\n\n" + fence + "mermaid\nbogusDiagram\n  A --> B\n" + fence + "\n"}, []string{`docs/guide.md:4: mermaid: unknown mermaid diagram type "bogusDiagram"`}}, {"no closing fence is reported at the fence", memFS{"docs/guide.md": "# G\n\n" + fence + "mermaid\nflowchart LR\n  A --> B\n"}, []string{"docs/guide.md:3: mermaid: mermaid block has no closing fence"}}, {"a subgraph with no end is unbalanced", memFS{"docs/guide.md": fence + "mermaid\nflowchart LR\n  subgraph one\n    A --> B\n" + fence + "\n"}, []string{"docs/guide.md:1: mermaid: flowchart has 1 subgraph lines and 0 end lines"}},
		{"a blank first line names no type", memFS{"docs/guide.md": fence + "mermaid\n\nflowchart LR\n" + fence + "\n"}, []string{"docs/guide.md:2: mermaid: mermaid block names no diagram type"}}, {"an empty block names no type", memFS{"docs/guide.md": fence + "mermaid\n" + fence + "\n"}, []string{"docs/guide.md:1: mermaid: mermaid block names no diagram type"}}, {"a sequenceDiagram's end is not an imbalance", memFS{"docs/guide.md": fence + "mermaid\nsequenceDiagram\n  alt yes\n    A->>B: hi\n  end\n" + fence + "\n"}, nil},
		{"a node id starting with subgraph is not a subgraph", memFS{"docs/guide.md": fence + "mermaid\nflowchart LR\n  subgraphX --> B\n" + fence + "\n"}, nil}, {"a non-mermaid fence is skipped", memFS{"docs/guide.md": fence + "bash\necho hi\n" + fence + "\n"}, nil}, {"a well-formed chart of every known type passes", memFS{"docs/guide.md": every}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := CheckMermaid(tc.files)
			if err != nil {
				t.Fatalf("CheckMermaid(): %v", err)
			}
			if g := findingStrings(got); !reflect.DeepEqual(g, tc.want) {
				t.Errorf("CheckMermaid() = %q, want %q", g, tc.want)
			}
		})
	}
}

// TestMermaidErrorsAreReturned keeps an unreadable file and an unwalkable tier
// errors, never a chart-free pass.
func TestMermaidErrorsAreReturned(t *testing.T) {
	t.Parallel()
	files := memFS{"docs/guide.md": fence + "mermaid\nflowchart LR\n" + fence + "\n"}
	if _, err := CheckMermaid(oneUnreadableFS{memFS: files, unreadable: "docs/guide.md"}); err == nil {
		t.Error("CheckMermaid() with an unreadable file returned no error")
	}
	if _, err := CheckMermaid(walkErrorFS{memFS: files, failDir: "docs"}); err == nil {
		t.Error("CheckMermaid() with an unwalkable docs tier returned no error")
	}
}
