package townstate

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/guard"
)

// maxFlaggedBytes bounds what FlaggedContent reads: a file larger than this,
// or a gzip member whose content is, is flagged rather than read.
const maxFlaggedBytes = 64 << 20

// MaxFlaggedBytes is the bound FlaggedContent reads under, exported so a caller
// that refuses a file by its declared size uses the rule's own number.
const MaxFlaggedBytes = maxFlaggedBytes

// gzipMagic opens every gzip member.
var gzipMagic = []byte{0x1f, 0x8b}

// FlaggedContent checks a file's content for a credential and returns a guard
// result, not a bool: Pass means the content was read to the end and holds none;
// Fail means it holds one, or cannot be shown to hold none (a stream that does not
// decompress, a truncated member, a member followed by garbage, a gzip member
// inside the member, content over maxFlaggedBytes); Unknown means r itself could
// not be read. Only Pass is clean: a caller that exports a file on anything else
// has reintroduced the bug guard.Result exists to close. No reason holds content.
// Only gzip is read: a credential inside a zip, bzip2, xz or zstd file is not
// found.
func FlaggedContent(r io.Reader) guard.Result {
	_, res, _ := checkedContent(r, 0)
	return res
}

// checkedContent is FlaggedContent that also returns the bytes it judged, as
// read from r and not decompressed: a caller that writes a file out writes
// these, so what is written is what was checked and no second read can differ.
// The bytes are meaningful only when the result is Pass. The reason is judgeWhy's:
// why a Fail failed, and empty for a Pass. size is the file's stat size, which
// sizes the read; zero or an unknown size keeps the growing read.
func checkedContent(r io.Reader, size int64) ([]byte, guard.Result, string) {
	var data []byte
	var err error
	if size > 0 && size <= maxFlaggedBytes {
		data, err = readSized(r, size)
	} else {
		data, err = io.ReadAll(io.LimitReader(r, maxFlaggedBytes+1))
	}
	if err != nil {
		return nil, guard.Unknown(fmt.Errorf("townstate: reading content: %w", err)), ""
	}
	res, why := judgeWhy(data)
	return data, res, why
}

// readSized reads r into one buffer of the stat's size plus one byte, so a large
// file is not copied through io.ReadAll's doubling. Only a file that grew past
// its stat reads again, and the bytes past the stat are appended.
func readSized(r io.Reader, size int64) ([]byte, error) {
	buf := make([]byte, size+1)
	n, err := io.ReadFull(r, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return buf[:n], nil
	}
	if err != nil {
		return nil, err
	}
	rest, err := io.ReadAll(io.LimitReader(r, maxFlaggedBytes-size))
	if err != nil {
		return nil, err
	}
	return append(buf, rest...), nil
}

// judgeWhy is the verdict on data already read, and the reason for a Fail: the
// bound, a gzip that does not decompress (to its end), a gzip inside a gzip, or up
// to three sorted rule classes from the FindCredentials call that decided. The
// reason is empty for a Pass and names rule classes and shapes, never a key or a
// value.
func judgeWhy(data []byte) (guard.Result, string) {
	if len(data) > maxFlaggedBytes {
		return guard.Fail("the content is over the bound"), "over the bound"
	}
	if !bytes.HasPrefix(data, gzipMagic) {
		return credentialWhy(data)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return guard.Fail("the gzip stream does not decompress"), "gzip does not decompress"
	}
	// Reading to the end checks the member's checksum, so a corrupt, truncated or
	// garbage-trailed member fails here; the reader is over memory and has nothing
	// to close.
	content, err := io.ReadAll(io.LimitReader(zr, maxFlaggedBytes+1))
	if err != nil {
		return guard.Fail("the gzip stream does not decompress to its end"), "gzip does not decompress to its end"
	}
	if len(content) > maxFlaggedBytes {
		return guard.Fail("the decompressed content is over the bound"), "over the bound"
	}
	// A gzip member inside the member is not read: a second layer is how a
	// credential would be hidden from the scan, and no real export nests one.
	if bytes.HasPrefix(content, gzipMagic) {
		return guard.Fail("the gzip stream holds another gzip stream"), "gzip inside gzip"
	}
	return credentialWhy(content)
}

// credentialWhy is Fail when FindCredentials finds anything in data, with the
// sorted distinct classes of up to three of its rules as the reason, and Pass
// otherwise. Every rule is reduced to RuleClass first, so no key or variable name
// from the file reaches the reason.
func credentialWhy(data []byte) (guard.Result, string) {
	rules := FindCredentials(data)
	if len(rules) == 0 {
		return guard.Pass(), ""
	}
	for i, rule := range rules {
		rules[i] = RuleClass(rule)
	}
	slices.Sort(rules)
	rules = slices.Compact(rules)
	return guard.FailErr(errors.New("the content holds a credential")), strings.Join(rules[:min(len(rules), 3)], ", ")
}

// writeJSONLMarker writes the marker a backup puts in place of a dropped .jsonl line.
// The rules are JSON-encoded, so no rule text can break the marker line.
func writeJSONLMarker(w io.Writer, num int, rules string) error {
	return json.NewEncoder(w).Encode(struct {
		Num   int    `json:"backup_omitted_line"`
		Rules string `json:"rules"`
	}{num, rules})
}

// readJSONLLine reads one line holding at most bound bytes; a longer line is
// consumed to its newline and reported over without holding it.
func readJSONLLine(br *bufio.Reader, bound int) (line []byte, over bool, err error) {
	for {
		frag, rerr := br.ReadSlice('\n')
		if !over {
			if len(line)+len(frag) > bound {
				line, over = nil, true
			} else {
				line = append(line, frag...)
			}
		}
		switch {
		case rerr == nil:
			return line, over, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF) && (over || len(line) > 0):
			return line, over, nil
		case errors.Is(rerr, io.EOF):
			return nil, false, io.EOF
		default:
			return nil, false, rerr
		}
	}
}

// filterJSONLLines filters a .jsonl stream into w one whole line at a time,
// holding at most bound bytes. A line is kept only when it is blank or one
// complete JSON object and jsonlLineRules finds nothing; a valid non-object
// line is left out as "not a JSON object", an invalid one as "not a JSON line",
// a line over bound as "over the bound", and any other left line names its rule
// classes. left and total count lines left out and read; rules are the sorted
// distinct classes; a read or write error is returned; bound must be positive.
func filterJSONLLines(r io.Reader, w io.Writer, bound int) (left, total int, rules []string, err error) {
	return filterJSONLLinesRewriting(r, w, bound, nil)
}

// filterJSONLLinesRewriting is filterJSONLLines that, when rewrite is not nil,
// rewrites a line jsonlLineRules flags and judges the rewritten line again: only
// the rewritten line's judgment decides whether it is kept.
func filterJSONLLinesRewriting(r io.Reader, w io.Writer, bound int, rewrite func([]byte) []byte) (left, total int, rules []string, err error) {
	if bound <= 0 {
		return 0, 0, nil, fmt.Errorf("townstate: jsonl filter bound %d is not positive", bound)
	}
	br := bufio.NewReaderSize(r, max(16, min(bound, 32<<10)))
	for {
		line, over, rerr := readJSONLLine(br, bound)
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return left, total, nil, rerr
		}
		total++
		reason := "over the bound"
		if !over {
			var flagged bool
			reason, flagged = jsonlLineReason(line)
			if flagged && rewrite != nil {
				line = rewrite(line)
				reason, _ = jsonlLineReason(line)
			}
		}
		if reason == "" {
			if _, err := w.Write(line); err != nil {
				return left, total, nil, err
			}
			continue
		}
		left++
		rules = append(rules, strings.Split(reason, ", ")...)
		if err := writeJSONLMarker(w, total, reason); err != nil {
			return left, total, nil, err
		}
	}
	slices.Sort(rules)
	return left, total, slices.Compact(rules), nil
}

// jsonlLineReason returns why line is left out, empty to keep it, and whether
// jsonlLineRules flagged it.
func jsonlLineReason(line []byte) (reason string, flagged bool) {
	if rs := jsonlLineRules(line); len(rs) > 0 {
		return strings.Join(rs, ", "), true
	}
	trimmed := bytes.TrimSpace(line)
	switch {
	case len(trimmed) == 0:
	case !json.Valid(line):
		return "not a JSON line", false
	case trimmed[0] != '{':
		return "not a JSON object", false
	}
	return "", false
}

// keptJSONLLines filters a .jsonl stream into memory for a backup: kept are the
// bytes to write, left and total count left out and read, and ok is false to
// omit the file whole (no drop, no clean line, or a filter error). The kept
// bytes are not judged again as a whole: a kept line is blank or one complete
// JSON object whose own judgement found nothing, and each rule of credentials.go
// that spans lines needs a first line that is not one complete JSON object.
func keptJSONLLines(r io.Reader, bound int) (kept []byte, left, total int, ok bool) {
	var buf bytes.Buffer
	left, total, _, err := filterJSONLLines(r, &buf, bound)
	if err != nil || left == 0 || left == total {
		return nil, 0, total, false
	}
	return buf.Bytes(), left, total, true
}

// CheckJSONL judges a .jsonl stream one line at a time under bound. It passes
// when the export's line filter leaves no line out, fails when one is left out,
// naming the rules that left lines out (rule names, never the line), and
// returns Unknown on a read error.
func CheckJSONL(r io.Reader, bound int) guard.Result {
	left, _, rules, err := filterJSONLLines(r, io.Discard, bound)
	if err != nil {
		return guard.Unknown(fmt.Errorf("townstate: reading the .jsonl content: %w", err))
	}
	if left > 0 {
		return guard.FailErr(fmt.Errorf("a .jsonl line is left out: %s", strings.Join(rules, ", ")))
	}
	return guard.Pass()
}

// RuleClass returns a rule's class: the prefix before the colon for json:, yaml:, env: or toml:, else rule.
func RuleClass(rule string) string {
	for _, p := range []string{"json", "yaml", "env", "toml"} {
		if strings.HasPrefix(rule, p+":") {
			return p
		}
	}
	return rule
}

// jsonlLineRules returns the sorted distinct classes of the rules that drop line:
// FindCredentials on line as it stands and on it scanned as text, with "\n}" appended
// so a stray close brace makes the decoder refuse it as JSON and judge its words for a
// token-shaped object key; "{}" would let a second object read. An empty result keeps line.
func jsonlLineRules(line []byte) []string {
	rules := FindCredentials(line)
	text := append(bytes.Clone(bytes.TrimSuffix(line, []byte("\n"))), "\n}"...)
	rules = append(rules, FindCredentials(text)...)
	for i, rule := range rules {
		rules[i] = RuleClass(rule)
	}
	slices.Sort(rules)
	return slices.Compact(rules)
}
