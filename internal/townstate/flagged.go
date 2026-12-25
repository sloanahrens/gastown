package townstate

import (
	"bufio"
	"bytes"
	"compress/gzip"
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

// jsonlChunkLine is one line of a chunk: its 1-based number and joined rule
// classes, or empty when the line itself passed.
type jsonlChunkLine struct {
	num    int
	reason string
}

// jsonlMarker is the marker line a backup writes in place of a dropped .jsonl
// line; rule classes and chunk reasons hold letters, spaces, commas and colons,
// so %q is valid JSON.
func jsonlMarker(num int, rules string) []byte {
	return fmt.Appendf(nil, "{\"backup_omitted_line\":%d,\"rules\":%q}\n", num, rules)
}

// readJSONLLine reads one line, holding at most bound bytes and dropping a line
// over bound's bytes as they arrive; io.EOF ends after any final line.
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
		if rerr == nil || (errors.Is(rerr, io.EOF) && (over || len(line) > 0)) {
			return line, over, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(rerr, io.EOF) {
			return nil, false, io.EOF
		}
		return nil, false, rerr
	}
}

// filterJSONLLines filters a .jsonl stream into w one chunk of at most bound
// bytes of whole lines at a time. A chunk failing judgeWhy, and a line over
// bound, are left out and counted, each line replaced by its marker. left and
// total count lines left out and read; rules are the sorted distinct classes
// left out; a read or write error is returned; bound must be positive.
func filterJSONLLines(r io.Reader, w io.Writer, bound int) (left, total int, rules []string, err error) {
	if bound <= 0 {
		return 0, 0, nil, fmt.Errorf("townstate: jsonl filter bound %d is not positive", bound)
	}
	br := bufio.NewReaderSize(r, max(16, min(bound, 32<<10)))
	var chunk []byte
	var lines []jsonlChunkLine
	var chunkIn int
	var werr error
	flush := func() {
		if werr != nil || len(lines) == 0 {
			return
		}
		res, why := judgeWhy(chunk)
		out := chunk
		if !res.IsPass() {
			out = out[:0]
			for _, cl := range lines {
				reason := cl.reason
				if reason == "" {
					reason = why
				}
				out = append(out, jsonlMarker(cl.num, reason)...)
			}
		}
		if _, err := w.Write(out); err != nil {
			werr = err
			return
		}
		for _, cl := range lines {
			if res.IsPass() && cl.reason == "" {
				continue
			}
			left++
			reason := cl.reason
			if reason == "" {
				reason = why
			}
			rules = append(rules, strings.Split(reason, ", ")...)
		}
		chunk, lines, chunkIn = chunk[:0], lines[:0], 0
	}
	for {
		if werr != nil {
			break
		}
		line, over, rerr := readJSONLLine(br, bound)
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return left, total, nil, rerr
		}
		total++
		if over {
			flush()
			lines = append(lines, jsonlChunkLine{num: total, reason: "over the bound"})
			chunk = append(chunk, jsonlMarker(total, "over the bound")...)
			chunkIn = bound
			continue
		}
		reason := strings.Join(jsonlLineRules(line), ", ")
		out := line
		if reason != "" {
			out = jsonlMarker(total, reason)
		}
		if chunkIn > 0 && chunkIn+len(line) > bound {
			flush()
		}
		lines = append(lines, jsonlChunkLine{num: total, reason: reason})
		chunk = append(chunk, out...)
		chunkIn += len(line)
	}
	flush()
	if werr != nil {
		return left, total, nil, werr
	}
	slices.Sort(rules)
	return left, total, slices.Compact(rules), nil
}

// keptJSONLLines filters a .jsonl stream into memory for a backup: kept are the
// bytes to write, left and total are the counts left out and read, and ok false
// omits the file whole (no drop, no clean line, or a filter error).
func keptJSONLLines(r io.Reader, bound int) (kept []byte, left, total int, ok bool) {
	var buf bytes.Buffer
	left, total, _, err := filterJSONLLines(r, &buf, bound)
	if err != nil || left == 0 || left == total {
		return nil, 0, total, false
	}
	return buf.Bytes(), left, total, true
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
