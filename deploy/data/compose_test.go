package data

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const composeFile = "docker-compose.yml"

// expectedUnit is the whole compose file as the contract reads it. The file must
// decode to exactly this document, so a key it does not name fails by
// construction: privileged, network_mode, a literal in command or environment,
// a service added, a bind in a top-level volume. Image values are compared as
// their variable text and never resolved.
func expectedUnit() map[string]any {
	return map[string]any{
		"name": "gt-data",
		"services": map[string]any{
			"dolt": map[string]any{
				"image":          "${GT_DOLT_IMAGE:?set GT_DOLT_IMAGE to the dolt-sql-server image pinned by digest}",
				"container_name": "gt-dolt",
				"restart":        "unless-stopped",
				"command": []any{
					"--config",
					"${GT_DOLT_CONFIG:?set GT_DOLT_CONFIG to the Dolt config file}",
				},
				"labels": map[string]any{"org.gastown.keep": "true"},
				"ports":  []any{"127.0.0.1:3307:3306"},
				"volumes": []any{
					"dolt-var:/var/lib/dolt",
					"${GT_DOLT_DATA:?set GT_DOLT_DATA to the .dolt-data directory}:${GT_DOLT_DATA}",
					"${GT_DOLT_BACKUPS:?set GT_DOLT_BACKUPS to the Dolt backups directory}:${GT_DOLT_BACKUPS}",
					"${GT_DOLT_CONFIG}:${GT_DOLT_CONFIG}:ro",
				},
				"mem_limit":     "8g",
				"memswap_limit": "8g",
				"environment": map[string]any{
					"GOMEMLIMIT": "6GiB",
				},
				"healthcheck": map[string]any{
					"test":     []any{"CMD", "dolt", "--host", "127.0.0.1", "--port", "3306", "-u", "root", "sql", "-q", "select 1"},
					"interval": "10s",
					"timeout":  "5s",
					"retries":  5,
				},
			},
		},
		"volumes": map[string]any{
			"dolt-var": nil,
		},
	}
}

// decodeUnit parses the compose file into a generic document. A file that does
// not parse is refused before any comparison runs.
func decodeUnit(raw []byte) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s is not valid YAML: %w", composeFile, err)
	}
	// The exact-document check compares one document; a second one in the file
	// would be read by nothing here and by compose as the file's own content, so
	// any further document, empty or not, is refused.
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return nil, fmt.Errorf("%s holds more than one YAML document", composeFile)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("%s is not valid YAML after its first document: %w", composeFile, err)
	}
	return doc, nil
}

// checkUnit returns every difference between the file and the expected document,
// or nil when the file matches it exactly.
func checkUnit(raw []byte) error {
	doc, err := decodeUnit(raw)
	if err != nil {
		return err
	}
	return checkDoc(doc)
}

func checkDoc(doc map[string]any) error {
	return diffError(diffDoc("", expectedUnit(), doc))
}

// checkSections compares each dotted path of the file with the same path of the
// expected document. A path absent from both is equal.
func checkSections(raw []byte, paths ...string) error {
	doc, err := decodeUnit(raw)
	if err != nil {
		return err
	}
	want := expectedUnit()
	var diffs []string
	for _, p := range paths {
		diffs = append(diffs, diffDoc(p, at(want, p), at(doc, p))...)
	}
	return diffError(diffs)
}

// at returns the value at a dotted path, or nil when the path is absent.
func at(doc any, path string) any {
	for _, k := range strings.Split(path, ".") {
		m, ok := doc.(map[string]any)
		if !ok {
			return nil
		}
		doc = m[k]
	}
	return doc
}

// diffDoc lists each place got differs from want, by dotted path. A key present
// in only one of the two is a difference, so an extra key fails by construction.
func diffDoc(path string, want, got any) []string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: want a mapping, got %v", path, got)}
		}
		keys := make([]string, 0, len(w)+len(g))
		for k := range w {
			keys = append(keys, k)
		}
		for k := range g {
			if _, dup := w[k]; !dup {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var diffs []string
		for _, k := range keys {
			wv, inWant := w[k]
			gv, inGot := g[k]
			p := joinPath(path, k)
			switch {
			case !inWant:
				diffs = append(diffs, fmt.Sprintf("%s: not in the expected document (got %v)", p, gv))
			case !inGot:
				diffs = append(diffs, fmt.Sprintf("%s: missing (want %v)", p, wv))
			default:
				diffs = append(diffs, diffDoc(p, wv, gv)...)
			}
		}
		return diffs
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return []string{fmt.Sprintf("%s: want %v, got %v", path, w, got)}
		}
		var diffs []string
		for i := range w {
			diffs = append(diffs, diffDoc(fmt.Sprintf("%s[%d]", path, i), w[i], g[i])...)
		}
		return diffs
	default:
		if reflect.DeepEqual(want, got) {
			return nil
		}
		return []string{fmt.Sprintf("%s: want %v, got %v", path, want, got)}
	}
}

func joinPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func diffError(diffs []string) error {
	if len(diffs) == 0 {
		return nil
	}
	return errors.New(strings.Join(diffs, "\n"))
}

// readCompose returns the real compose file.
func readCompose(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(composeFile)
	if err != nil {
		t.Fatalf("reading %s: %v", composeFile, err)
	}
	return raw
}

func TestComposeLimits(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t),
		"services.dolt.mem_limit", "services.dolt.memswap_limit")
	if err != nil {
		t.Errorf("%s limits:\n%v", composeFile, err)
	}
}

func TestComposeLoopbackPorts(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.ports")
	if err != nil {
		t.Errorf("%s ports:\n%v", composeFile, err)
	}
}

func TestComposeDoltEnvironment(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.environment")
	if err != nil {
		t.Errorf("%s environment:\n%v", composeFile, err)
	}
}

func TestComposeHealthChecks(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.healthcheck")
	if err != nil {
		t.Errorf("%s health checks:\n%v", composeFile, err)
	}
}

func TestComposeKeepLabel(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.labels")
	if err != nil {
		t.Errorf("%s keep label:\n%v", composeFile, err)
	}
}

// TestComposeNoSecrets compares the two places a literal secret can sit in the
// dolt service: its command array and its environment map, whose only entry is
// GOMEMLIMIT, so another variable fails.
func TestComposeNoSecrets(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t),
		"services.dolt.command", "services.dolt.environment")
	if err != nil {
		t.Errorf("%s carries a secret or an unexpected argument:\n%v", composeFile, err)
	}
}

func TestComposeVolumes(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.volumes", "volumes")
	if err != nil {
		t.Errorf("%s volumes:\n%v", composeFile, err)
	}
}

func TestComposeDoltImage(t *testing.T) {
	t.Parallel()
	err := checkSections(readCompose(t), "services.dolt.image")
	if err != nil {
		t.Errorf("%s dolt image:\n%v", composeFile, err)
	}
}

// TestComposeContract compares the whole file with the expected document.
func TestComposeContract(t *testing.T) {
	t.Parallel()
	if err := checkUnit(readCompose(t)); err != nil {
		t.Errorf("%s does not match the expected document:\n%v", composeFile, err)
	}
}

// service returns a named service of a decoded document. The caller has matched
// the document against the expected one first, so the shape holds.
func service(doc map[string]any, name string) map[string]any {
	return doc["services"].(map[string]any)[name].(map[string]any)
}

// holes are the ways a file could slip past a looser check. Each mutates a fresh
// decode of the real file; the comparison must reject it and name the path.
var holes = []struct {
	name   string
	path   string
	mutate func(doc map[string]any)
}{
	{
		name: "secret passed as a command flag",
		path: "services.dolt.command",
		mutate: func(d map[string]any) {
			cmd := service(d, "dolt")["command"].([]any)
			service(d, "dolt")["command"] = append(cmd, "--password=hunter2")
		},
	},
	{
		name: "bind-style top-level volume",
		path: "volumes.dolt-var",
		mutate: func(d map[string]any) {
			d["volumes"].(map[string]any)["dolt-var"] = map[string]any{
				"driver_opts": map[string]any{"type": "none", "o": "bind", "device": "/home/user/gt"},
			}
		},
	},
	{
		name: "service added",
		path: "services.extra",
		mutate: func(d map[string]any) {
			d["services"].(map[string]any)["extra"] = map[string]any{"image": "alpine"}
		},
	},
}

// TestComposeRefusals drives each hole through the comparison on a fresh decode
// of the real file. The unmutated file must match first.
func TestComposeRefusals(t *testing.T) {
	t.Parallel()
	raw := readCompose(t)
	if err := checkUnit(raw); err != nil {
		t.Fatalf("the file must match the expected document before any mutation: %v", err)
	}
	for _, tt := range holes {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc, err := decodeUnit(raw)
			if err != nil {
				t.Fatalf("decoding the real file: %v", err)
			}
			tt.mutate(doc)
			err = checkDoc(doc)
			if err == nil {
				t.Fatalf("mutated document matched the expected document; want a difference at %s", tt.path)
			}
			if !strings.Contains(err.Error(), tt.path+":") {
				t.Errorf("difference = %v; want it at %s", err, tt.path)
			}
		})
	}
}

// TestDecodeUnitRefusesASecondDocument: the whole file is the document, so a
// second YAML document after a separator, however small, is refused rather than
// left unread.
func TestDecodeUnitRefusesASecondDocument(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(composeFile)
	if err != nil {
		t.Fatalf("reading %s: %v", composeFile, err)
	}
	if _, err := decodeUnit(raw); err != nil {
		t.Fatalf("the committed file is refused: %v", err)
	}
	for _, tc := range []struct{ name, tail string }{
		{"a service document", "\n---\nservices:\n  evil:\n    privileged: true\n"},
		{"an empty trailing document", "\n---\n"},
	} {
		_, err := decodeUnit(append(append([]byte{}, raw...), tc.tail...))
		if err == nil {
			t.Errorf("%s after the first document was accepted", tc.name)
		} else if !strings.Contains(err.Error(), "more than one YAML document") {
			t.Errorf("%s was refused for the wrong reason: %v", tc.name, err)
		}
	}
	if err := checkUnit(append(append([]byte{}, raw...), "\n---\nservices: {}\n"...)); err == nil {
		t.Error("checkUnit accepted a file with a second document")
	}
}
