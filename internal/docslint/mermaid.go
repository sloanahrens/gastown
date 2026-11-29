package docslint

import (
	"fmt"
	"strings"
)

// RuleMermaid is the rule the mermaid chart check reports under.
const RuleMermaid = "mermaid"

// mermaidTypes is the diagram types a block may open with, space delimited so a word matches whole.
const mermaidTypes = " graph flowchart sequenceDiagram classDiagram stateDiagram stateDiagram-v2 erDiagram gantt pie journey mindmap timeline C4Context "

// CheckMermaid reports each mermaid chart in the markdown the other checks read
// that cannot render: no known type, no closing fence, or a graph/flowchart whose
// subgraph and end lines differ. It is a shape check, not a parser. A block whose
// info word is not mermaid is skipped; one never closed runs to the file's end.
func CheckMermaid(fsys FS) ([]Finding, error) {
	files, err := linkedFiles(fsys)
	if err != nil {
		return nil, err
	}
	var out []Finding
	for _, f := range files {
		data, err := fsys.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("docs-lint: reading %s: %w", f, err)
		}
		lines := splitLines(string(data))
		for i := 0; i < len(lines); {
			if !strings.HasPrefix(lines[i], "```") {
				i++
				continue
			}
			info := strings.Fields(strings.TrimSpace(strings.TrimPrefix(lines[i], "```")))
			var body []Line
			closeAt, closed := -1, false
			for j := i + 1; j < len(lines); j++ {
				if strings.HasPrefix(lines[j], "```") {
					closeAt, closed = j, true
					break
				}
				body = append(body, Line{No: j + 1, Text: lines[j]})
			}
			if len(info) > 0 && info[0] == "mermaid" {
				if fd, bad := mermaidBlock(f, i+1, body, closed); bad {
					out = append(out, fd)
				}
			}
			if !closed {
				break
			}
			i = closeAt + 1
		}
	}
	return out, nil
}

// mermaidBlock is the reason one block cannot render, or ok false when it can.
func mermaidBlock(file string, fenceLine int, body []Line, closed bool) (Finding, bool) {
	fail := func(line int, msg string) (Finding, bool) {
		return Finding{File: file, Line: line, Rule: RuleMermaid, Message: msg}, true
	}
	if !closed {
		return fail(fenceLine, "mermaid block has no closing fence")
	}
	typ, typLine := "", fenceLine
	if len(body) > 0 {
		typLine = body[0].No
		if f := strings.Fields(body[0].Text); len(f) > 0 {
			typ = f[0]
		}
	}
	if typ == "" {
		return fail(typLine, "mermaid block names no diagram type")
	}
	if !strings.Contains(mermaidTypes, " "+typ+" ") {
		return fail(typLine, fmt.Sprintf("unknown mermaid diagram type %q", typ))
	}
	// Only graph and flowchart draw subgraphs; a sequenceDiagram's end closes alt/opt/loop.
	if typ != "graph" && typ != "flowchart" {
		return Finding{}, false
	}
	subgraphs, ends := 0, 0
	for _, l := range body {
		t := strings.TrimSpace(l.Text)
		if strings.HasPrefix(t, "subgraph") && (len(t) == len("subgraph") || t[len("subgraph")] == ' ' || t[len("subgraph")] == '\t') {
			subgraphs++
		}
		if t == "end" {
			ends++
		}
	}
	if subgraphs != ends {
		return fail(fenceLine, fmt.Sprintf("%s has %d subgraph lines and %d end lines", typ, subgraphs, ends))
	}
	return Finding{}, false
}
