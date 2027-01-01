// Package townread resolves a name from a fixed list to one town log or
// record file under a town root, refusing every other path.
package townread

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// maxTail is the most lines Read writes.
	maxTail = 5000
	// maxLine is the longest line kept; the rest of a longer line is read and dropped.
	maxLine = 64 << 10
)

// entry is one listed name: how many arguments it takes and the relative
// path under the town root, with one %s slot per argument.
type entry struct {
	name string
	args int
	path string
}

// entries is the whole list; Names returns the names in this order. Settings,
// env files, mayor/ and anything under .runtime/overseer stay off it. In
// particular mayor/daemon.json is left off on purpose because it can carry
// env values: do not add it later.
var entries = []entry{
	{"daemon-log", 0, "daemon/daemon.log"},
	{"daemon-log-rotated", 1, "daemon/daemon-%s.log.gz"},
	{"gate-log", 2, ".runtime/gate-logs/%s/%s.log"},
	{"verdict", 3, ".runtime/landings/verdicts/%s/%s/%s.json"},
	{"landings", 1, ".runtime/landings/%s.jsonl"},
	{"reviews", 0, ".runtime/landings/reviews.jsonl"},
	{"plugin-log", 1, "daemon/plugin-runs/%s.log"},
	{"gate-runs", 0, ".runtime/metrics/gate-runs.jsonl"},
	{"snapshots", 0, ".runtime/metrics/snapshots.jsonl"},
	{"resources", 1, ".runtime/metrics/resources/%s.jsonl"},
	{"routes", 0, ".beads/routes.jsonl"},
	{"respawn-counts", 0, ".runtime/bead-respawn-counts.json"},
	{"bird-report", 1, ".runtime/reports/%s/daily.html"},
	{"hm-eval", 0, ".runtime/hm-eval.jsonl"},
	{"attention-acks", 0, ".runtime/attention/acks-history.jsonl"},
	{"cloud-check-log", 0, ".runtime/cloud-check/last-run.log"},
}

// Names returns the listed names, in the order Path accepts them.
func Names() []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.name
	}
	return names
}

// Path returns the path under town of the one file that name and args list,
// or an error naming what was refused.
func Path(town, name string, args []string) (string, error) {
	e := find(name)
	if e == nil {
		return "", fmt.Errorf("townread: unknown name %q; known names: %s", name, strings.Join(Names(), ", "))
	}
	if len(args) != e.args {
		return "", fmt.Errorf("townread: %s takes %d args, got %d", name, e.args, len(args))
	}
	for _, a := range args {
		if err := checkArg(a); err != nil {
			return "", fmt.Errorf("townread: %s: %w", name, err)
		}
	}
	// The verdict store names its file by the head's first 12 chars (headPrefixLen in land), so a full 40-hex head resolves to it.
	if name == "verdict" && len(args) == 3 && len(args[2]) == 40 && strings.Trim(args[2], "0123456789abcdef") == "" {
		args = []string{args[0], args[1], args[2][:12]}
	}
	if town == "" {
		return "", errors.New("townread: empty town root")
	}
	rel := e.path
	for _, a := range args {
		rel = strings.Replace(rel, "%s", a, 1)
	}
	if err := checkTarget(town, rel); err != nil {
		full := filepath.Join(town, filepath.FromSlash(rel))
		var me *missingError
		if name == "daemon-log-rotated" && errors.As(err, &me) && me.path == full {
			return "", missingRotated(full, filepath.Dir(full))
		}
		return "", fmt.Errorf("townread: %w", err)
	}
	return filepath.Join(town, filepath.FromSlash(rel)), nil
}

func find(name string) *entry {
	for i := range entries {
		if entries[i].name == name {
			return &entries[i]
		}
	}
	return nil
}

func checkArg(a string) error {
	if a == "" {
		return errors.New("arg is empty")
	}
	if a[0] == '.' {
		return fmt.Errorf("arg %q starts with '.'", a)
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("arg %q has byte outside A-Za-z0-9._-", a)
		}
	}
	return nil
}

// checkTarget walks every component below town with Lstat, so a symlink at
// any level is refused rather than followed. It is a snapshot: Path returns
// before anything opens the file, so a swap after that is not seen here.
func checkTarget(town, rel string) error {
	parts := strings.Split(rel, "/")
	cur := town
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		last := i == len(parts)-1
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &missingError{cur}
			}
			return fmt.Errorf("stat %s: %w", cur, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if last {
				return fmt.Errorf("%s is a symlink", cur)
			}
			return fmt.Errorf("%s is a symlinked directory", cur)
		}
		if last {
			if !fi.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", cur)
			}
		} else if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", cur)
		}
	}
	return nil
}

// missingError marks which component checkTarget found missing.
type missingError struct{ path string }

func (e *missingError) Error() string { return "missing file " + e.path }

// missingRotated returns the missing-stamp error, naming dir's rotated logs or wrapping the listing error.
func missingRotated(path, dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("townread: missing file %s (list %s: %w)", path, dir, err)
	}
	var names []string
	for _, e := range ents {
		if n := e.Name(); strings.HasPrefix(n, "daemon-") && strings.HasSuffix(n, ".log.gz") {
			names = append(names, n)
		}
	}
	return fmt.Errorf("townread: missing file %s; rotated logs present: [%s]", path, strings.Join(names, " "))
}

// Read writes the last tail lines of the file that name and args resolve to,
// one per line, in file order; respawn-counts prints one sorted line per bead and hm-eval its newest run re-encoded. With match nil every line counts; otherwise only
// matching lines count, and match sees each line as kept (cut to maxLine). A
// refusal, an open error, a gzip error or a read error writes nothing; a .gz
// file is decompressed first.
func Read(w io.Writer, town, name string, args []string, tail int, match *regexp.Regexp) error {
	path, err := Path(town, name, args)
	if err != nil {
		return err
	}
	if name == "respawn-counts" {
		return writeRespawnCounts(w, path, tail, match)
	}
	if name == "hm-eval" {
		return writeHMEval(w, path, tail, match)
	}
	return writeTail(w, path, tail, match)
}

func writeRespawnCounts(w io.Writer, path string, tail int, match *regexp.Regexp) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("townread: read %s: %w", path, err)
	}
	var file struct {
		Beads map[string]*struct {
			Count       int       `json:"count"`
			LastRespawn time.Time `json:"last_respawn"`
		} `json:"beads"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("townread: decode %s: %w", path, err)
	}
	lines := make([]string, 0, len(file.Beads))
	for id, rec := range file.Beads {
		if rec == nil {
			return fmt.Errorf("townread: decode %s: bead %q is null", path, id)
		}
		lines = append(lines, fmt.Sprintf("%s %d %s", id, rec.Count, rec.LastRespawn.UTC().Format(time.RFC3339)))
	}
	sort.Strings(lines)
	kept, err := lastLines(strings.NewReader(strings.Join(lines, "\n")), tail, match)
	if err != nil {
		return err
	}
	for _, l := range kept {
		if _, err := io.WriteString(w, l+"\n"); err != nil {
			return fmt.Errorf("townread: write: %w", err)
		}
	}
	return nil
}

type hmEval struct {
	Date           string  `json:"date"`
	Cases          int     `json:"cases"`
	Set            string  `json:"set,omitempty"`
	K              int     `json:"k"`
	MeanRecall     float64 `json:"mean_recall"`
	Seconds        float64 `json:"seconds"`
	RerankPrimary  int     `json:"rerank_primary"`
	RerankFallback int     `json:"rerank_fallback"`
	Dropped        bool    `json:"dropped"`
}

// writeHMEval prints path's last non-blank line re-encoded to hmEval's fields; a failed run adds no line, so date is its age.
func writeHMEval(w io.Writer, path string, tail int, match *regexp.Regexp) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("townread: read %s: %w", path, err)
	}
	lines, err := lastLines(strings.NewReader(string(data)), tail, regexp.MustCompile(`\S`))
	if err != nil {
		return err
	}
	if len(lines) == 0 {
		return fmt.Errorf("townread: %s: no run is recorded", path)
	}
	var rec hmEval
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &rec); err != nil || rec.Date == "" {
		return fmt.Errorf("townread: %s: last line is not a dated run: decode %v, date %q", path, err, rec.Date)
	}
	if out, _ := json.Marshal(rec); match == nil || match.MatchString(string(out)) { // all fields are JSON scalars, so they always encode
		if _, err := io.WriteString(w, string(out)+"\n"); err != nil {
			return fmt.Errorf("townread: write: %w", err)
		}
	}
	return nil
}

// writeTail opens path, writes its last tail matching lines to w and closes
// it. It returns the open, gzip, tail, read or write error it meets; an open,
// gzip, tail or read error writes nothing.
func writeTail(w io.Writer, path string, tail int, match *regexp.Regexp) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("townread: open %s: %w", path, err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("townread: gzip %s: %w", path, err)
		}
		defer func() { _ = zr.Close() }() // read-only: a close error cannot change the lines read
		r = zr
	}
	lines, err := lastLines(r, tail, match)
	if err != nil {
		return err
	}
	for _, l := range lines {
		if _, err := io.WriteString(w, l+"\n"); err != nil {
			return fmt.Errorf("townread: write: %w", err)
		}
	}
	return nil
}

// lastLines returns the last tail lines of r that match, in order, without
// their newlines. It holds at most tail lines, each cut to maxLine bytes, so
// its worst case is tail × 64 KiB whatever the size of r. A tail outside
// 1 to maxTail and a read error both return no lines.
func lastLines(r io.Reader, tail int, match *regexp.Regexp) ([]string, error) {
	if tail < 1 || tail > maxTail {
		return nil, fmt.Errorf("townread: tail %d outside 1-%d", tail, maxTail)
	}
	br := bufio.NewReader(r)
	ring := make([]string, tail)
	seen := 0
	for {
		line, err := nextLine(br)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if match != nil && !match.MatchString(line) {
			continue
		}
		ring[seen%tail] = line
		seen++
	}
	n := min(seen, tail)
	out := make([]string, 0, n)
	for i := seen - n; i < seen; i++ {
		out = append(out, ring[i%tail])
	}
	return out, nil
}

// nextLine returns the next line of br without its newline, keeping at most
// maxLine bytes and discarding the rest of a longer line. It returns io.EOF
// once no bytes remain.
func nextLine(br *bufio.Reader) (string, error) {
	var line []byte
	got := false
	for {
		chunk, err := br.ReadSlice('\n')
		got = got || len(chunk) > 0
		body := chunk
		if err == nil {
			body = chunk[:len(chunk)-1]
		}
		if room := maxLine - len(line); len(body) > room {
			body = body[:room]
		}
		line = append(line, body...)
		switch {
		case err == nil:
			return string(line), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && got:
			return string(line), nil
		case errors.Is(err, io.EOF):
			return "", io.EOF
		default:
			return "", err
		}
	}
}
