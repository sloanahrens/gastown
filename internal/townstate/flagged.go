package townstate

import (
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

// keptJSONLLines returns the bytes a backup writes for a flagged .jsonl file: each
// clean line, and a marker naming the 1-based line and rule classes for each dropped
// line. left and total count dropped and all lines. ok is false to omit the file whole:
// gzip or over the bound, no drop or no clean line, or the kept bytes fail as a whole.
func keptJSONLLines(data []byte) (kept []byte, left, total int, ok bool) {
	if len(data) > maxFlaggedBytes || bytes.HasPrefix(data, gzipMagic) {
		return nil, 0, 0, false
	}
	for rest := data; len(rest) > 0; {
		end := len(rest)
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			end = i + 1
		}
		line := rest[:end]
		rest = rest[end:]
		total++
		rules := jsonlLineRules(line)
		if len(rules) == 0 {
			kept = append(kept, line...)
			continue
		}
		left++
		marker, err := json.Marshal(struct {
			Line  int    `json:"backup_omitted_line"`
			Rules string `json:"rules"`
		}{total, strings.Join(rules, ", ")})
		if err != nil {
			return nil, 0, total, false
		}
		kept = append(kept, marker...)
		kept = append(kept, '\n')
	}
	if left == 0 || left == total {
		return nil, 0, total, false
	}
	if res, _ := judgeWhy(kept); !res.IsPass() {
		return nil, 0, total, false
	}
	return kept, left, total, true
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
