package rig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"

	"gopkg.in/yaml.v3"
)

// externalProjectsKey is the top-level .beads/config.yaml key naming other projects.
const externalProjectsKey = "external_projects"

// adoptBeadsFile returns the bytes a rig adopts for one tracked beads file: a
// config.yaml without its top-level external_projects entry, whatever its YAML
// form (gt-7urflo). Its paths would climb above the town from a rig root. A
// source that names the key and cannot be cleanly removed from is an error.
func adoptBeadsFile(name string, data []byte) ([]byte, error) {
	if name != "config.yaml" || !bytes.Contains(data, []byte(externalProjectsKey)) {
		return data, nil
	}
	var doc, rest yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s names %s but does not parse: %w", name, externalProjectsKey, err)
	}
	if !errors.Is(dec.Decode(&rest), io.EOF) {
		return nil, fmt.Errorf("%s names %s and has text after its first YAML document", name, externalProjectsKey)
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	from, to, ok := externalProjectsSpan(&doc, len(lines)+1)
	if !ok {
		return data, nil
	}
	var kept []byte
	for i, line := range lines {
		if n := i + 1; n >= from && n < to && isValueLine(line) {
			continue
		}
		kept = append(kept, line...)
	}
	if err := checkAdopted(data, kept); err != nil {
		return nil, fmt.Errorf("%s: removing %s: %w", name, externalProjectsKey, err)
	}
	return kept, nil
}

// externalProjectsSpan returns the 1-based lines [from, to) of the top-level
// external_projects entry, up to the next top-level key or end; ok is false if none.
func externalProjectsSpan(doc *yaml.Node, end int) (from, to int, ok bool) {
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return 0, 0, false
	}
	pairs := doc.Content[0].Content
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i].Value != externalProjectsKey {
			continue
		}
		to = end
		if i+2 < len(pairs) {
			to = pairs[i+2].Line
		}
		return pairs[i].Line, to, true
	}
	return 0, 0, false
}

// isValueLine reports whether line is content rather than blank or a comment.
// Blank and comment lines inside the span stay in the copy.
func isValueLine(line []byte) bool {
	t := bytes.TrimSpace(line)
	return len(t) > 0 && t[0] != '#'
}

// checkAdopted returns an error unless kept parses and holds every top-level key
// of source with its value, except external_projects.
func checkAdopted(source, kept []byte) error {
	want, got := map[string]any{}, map[string]any{}
	if err := yaml.Unmarshal(source, &want); err != nil {
		return err
	}
	if err := yaml.Unmarshal(kept, &got); err != nil {
		return fmt.Errorf("the adopted copy does not parse: %w", err)
	}
	delete(want, externalProjectsKey)
	if _, ok := got[externalProjectsKey]; ok || !reflect.DeepEqual(got, want) {
		return errors.New("the adopted copy still names the key or changes another top-level key")
	}
	return nil
}
