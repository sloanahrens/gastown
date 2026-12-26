package townstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/steveyegge/gastown/internal/config"
)

// redactedMarker replaces a credential value; a value that is already the
// marker is not a finding, so RedactJSON can check its own output.
const redactedMarker = "<redacted>"

// A name marks a credential when it contains key, token, secret or password in
// any case, or when one of its words, split on underscores, hyphens, dots and
// camel-case humps, equals passwd, pwd, authorization, credentials or dsn. The
// whole-word rule keeps author, authority, oauth_scope and pwdx out. An exempt
// suffix (a place or an indirection, not the secret) wins over both.
var (
	credentialWords      = []string{"key", "token", "secret", "password"}
	credentialWholeWords = []string{"passwd", "pwd", "authorization", "credentials", "dsn"}
	exemptSuffixes       = []string{"_file", "_path", "_env", "_name"}
)

var (
	// envLine: NAME=value at a line start, after an optional list marker (- ) and export (gt-slmjp2).
	envLine = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	// jsonMember scans text that is not valid JSON, so a truncated document is never skipped.
	jsonMember = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"[ \t\r\n]*:[ \t\r\n]*"((?:[^"\\]|\\.)*)"`)
	// yamlLine matches a mapping entry in text that is not valid JSON: an
	// optional list marker and a key, a colon and a space, then the rest of the
	// line as the value. The value is optional, so an entry whose value is on the
	// lines below it (gt-ffr5ej) matches too, with group 2 unset. The key starts
	// with a letter or underscore, so a JSON member, whose key is quoted, is left
	// to jsonMember.
	yamlLine = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?([A-Za-z_][A-Za-z0-9_.-]*)[ \t]*:(?:[ \t]+(.*))?\r?$`)
	// flowLine matches a line whose whole content, after an optional list marker,
	// opens a flow mapping. A mapping's value on the key's own line is yamlLine's
	// group 2 instead, so the two paths never read the same braces (gt-z2ecny).
	flowLine = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?(\{.*)$`)
	// tomlLine matches a TOML or INI assignment in text that is not valid JSON: a
	// quoted key beside = or :, or a bare key beside = with a space before it, and
	// the rest of the line as the value. A bare key needs the space so a NAME=value
	// line stays the env rule, and a bare key's colon is left to yamlLine. Group 1
	// is a double-quoted key, 2 a single-quoted one, 3 the separator and 4 its
	// value; 5 is a bare key and 6 its value (gt-ssxz66).
	tomlLine = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?(?:(?:"([^"]+)"|'([^']+)')[ \t]*([=:])[ \t]*(.*)|([A-Za-z_][A-Za-z0-9_.-]*)[ \t]+=[ \t]*(.*))$`)
	// blockScalarHeader matches the header of a literal (|) or folded (>) block
	// scalar: an indentation digit and a chomping sign in either order, and an
	// optional trailing comment. The value is the body below it, so the header
	// alone is never a verdict (gt-ultan3).
	blockScalarHeader = regexp.MustCompile(`^[|>](?:[1-9][+-]?|[+-][1-9]?)?(?:[ \t]+#.*)?$`)
	// tokensSegment: the plural word as a whole name segment; camelTokens: the camel-case
	// word Tokens after a lower-case letter or digit (inputTokens); countOrFlag: a number or a switch.
	tokensSegment = regexp.MustCompile(`(?i)(^|[^a-z0-9])tokens([^a-z0-9]|$)`)
	camelTokens   = regexp.MustCompile(`([a-z0-9])Tokens([^A-Za-z0-9]|$)`)
	countOrFlag   = regexp.MustCompile(`(?i)^(\d+|on|off|true|false)$`)
	// envRefOnly: the whole value is one environment reference, the form the town
	// config uses to name where a token lives instead of holding it. The name
	// follows config's env var rule, so a leading digit (a shell positional) is
	// not a reference (gt-t5pxk8).
	envRefOnly = regexp.MustCompile(`^\$(?:\{[A-Za-z_][A-Za-z0-9_]*\}|[A-Za-z_][A-Za-z0-9_]*)$`)
	// userinfoPasswordShape: scheme://user:password@ at the start of the value. It
	// is the fail-closed reading of a URL url.Parse REJECTS, so a literal password
	// in the text is still a finding: the user has no @, /, colon or space, and
	// the password is non-empty and may hold a slash or a space (the characters
	// that make url.Parse fail). It is never applied to a URL that parses.
	userinfoPasswordShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://[^@/\s:]+:[^@]+@`)
)

// lastSegment returns the last dotted segment of a YAML key. Only that segment
// decides whether the key is a credential, so dolt.password is a password while
// password.count is a count.
func lastSegment(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// yamlValue returns the value of a mapping entry: a quoted string without its
// quotes, or the text up to a trailing # comment. A line in a block scalar is
// read like any other, so a continuation line shaped like an entry is a finding
// on its own.
func yamlValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if q := v[0]; q == '"' || q == '\'' {
		for i := 1; i < len(v); i++ {
			if q == '"' && v[i] == '\\' {
				i++
				continue
			}
			if v[i] == q {
				return v[1:i]
			}
		}
		return v[1:]
	}
	for i := 0; i < len(v); i++ {
		if v[i] == '#' && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
			v = v[:i]
			break
		}
	}
	return strings.TrimSpace(v)
}

// blockScalarBody returns the trimmed, non-blank lines of the body of a block
// scalar whose header ends at data[headerEnd], under a key whose column is keyCol.
// The body is the lines indented deeper than the key. Blank lines do not end it
// and are left out. The first non-blank line at or below the key's indent ends
// it, so a sibling key is never read as body.
func blockScalarBody(data []byte, headerEnd, keyCol int) []string {
	var body []string
	// data[headerEnd] is the header line's end, so the first line read is empty.
	rest := data[headerEnd:]
	for len(rest) > 0 {
		var line []byte
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			line, rest = rest, nil
		}
		text := strings.TrimSpace(string(line))
		if text == "" {
			continue
		}
		if leadingIndent(line) <= keyCol {
			break
		}
		body = append(body, text)
	}
	return body
}

// leadingIndent counts the spaces and tabs that start a line.
func leadingIndent(line []byte) int {
	n := 0
	for n < len(line) && (line[n] == ' ' || line[n] == '\t') {
		n++
	}
	return n
}

// blockScalarSecret reports whether the value of a block scalar under key is a
// secret. The value is the body, its lines joined by a newline. An empty body, a
// body of only comment lines, and a body of only environment-reference lines name
// no secret, so they are clean. Any other body is judged by isSecret as written:
// inside a literal or folded block a '#' line is content, not a comment, so a
// '#'-prefixed line is left out only when every line is a comment (gt-ultan3).
func blockScalarSecret(key string, body []string) bool {
	if len(body) == 0 {
		return false
	}
	comments, refs := true, true
	for _, line := range body {
		if !strings.HasPrefix(line, "#") {
			comments = false
		}
		if !envRefOnly.MatchString(line) {
			refs = false
		}
	}
	if comments || refs {
		return false
	}
	return isSecret(key, strings.Join(body, "\n"))
}

// listItem returns the text of a block sequence item (- value) and whether line is
// one. A bare dash is an item with no text.
func listItem(line string) (string, bool) {
	if line == "-" {
		return "", true
	}
	if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "-\t") {
		return strings.TrimSpace(line[1:]), true
	}
	return "", false
}

// emptyEntrySecret reports whether a mapping entry under a credential name, whose
// value is not on its own line, holds a secret in the body below it (gt-ffr5ej). A
// list body is judged item by item, each item as a value, and an item that is itself
// a mapping entry is left to its own line. Any other body is a plain scalar, judged
// by its first non-comment line, and a first line that is a mapping entry is a nested
// mapping, left to its own lines. A body of comments, references or nothing is clean.
func emptyEntrySecret(key string, body []string) bool {
	first := ""
	for _, line := range body {
		if !strings.HasPrefix(line, "#") {
			first = line
			break
		}
	}
	if _, ok := listItem(first); ok {
		for _, line := range body {
			item, ok := listItem(line)
			if ok && !yamlLine.MatchString(line) && isSecret(key, yamlValue(item)) {
				return true
			}
		}
		return false
	}
	if first == "" || yamlLine.MatchString(first) {
		return false
	}
	return isSecret(key, yamlValue(first))
}

// flowMappingSecrets judges a single-line YAML flow mapping: the text between its
// opening { and matching }, split on commas into key: value pairs, each judged as
// a line entry is under the pair's key. ok is false when line is not a flow
// mapping (or holds no pair), so the caller reads it as a scalar. The closing
// brace is matched by depth, so an environment reference's braces do not end the
// value; nested mappings are out of scope, so a pair splits on its first colon
// (gt-z2ecny).
func flowMappingSecrets(line string) (rules []string, ok bool) {
	s := strings.TrimSpace(line)
	if !strings.HasPrefix(s, "{") {
		return nil, false
	}
	depth, end := 0, -1
	for i := 0; i < len(s) && end < 0; i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		return nil, false
	}
	for _, pair := range strings.Split(s[1:end], ",") {
		k, v, isPair := strings.Cut(pair, ":")
		if !isPair {
			continue
		}
		ok = true
		key := strings.TrimSpace(k)
		// Only a bare key is read here; a quoted one is a JSON member, which
		// jsonMember reads, and reading it twice would rename its rule.
		if key == "" {
			continue
		}
		if c := key[0]; c != '_' && !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') {
			continue
		}
		if name := lastSegment(key); credentialName(name) && isSecret(name, yamlValue(v)) {
			rules = append(rules, "yaml:"+key)
		}
	}
	return rules, ok
}

// splitNameWords splits a name into lower-case words at an underscore, a hyphen
// or a dot, at a lower-case or digit followed by an upper-case letter (apiKey is
// api and key), and before the last upper-case letter of an upper-case run that
// a lower-case letter follows (DBPasswd is db and passwd, HTTPSProxy is https and
// proxy). X-Authorization is x and authorization.
func splitNameWords(name string) []string {
	runes := []rune(name)
	var (
		words []string
		cur   []rune
	)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	for i, r := range runes {
		if r == '_' || r == '-' || r == '.' {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			lowerToUpper := unicode.IsLower(prev) || unicode.IsDigit(prev)
			acronymBreak := unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if lowerToUpper || acronymBreak {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func credentialName(name string) bool {
	lower := strings.ToLower(name)
	for _, s := range exemptSuffixes {
		if strings.HasSuffix(lower, s) {
			return false
		}
	}
	for _, w := range credentialWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	for _, word := range splitNameWords(name) {
		for _, w := range credentialWholeWords {
			if word == w {
				return true
			}
		}
	}
	return false
}

// urlCarriesPassword reports whether a string value is a URL whose userinfo holds
// a password (scheme://user:password@host). It judges the value alone, so the
// finding holds under any key; a URL with a user and no password, or no userinfo,
// is not one. It fails closed: url.Parse rejects an invalid percent escape and
// ends the authority at an unescaped slash, so a value shaped like a userinfo
// password is a finding even when the parsed URL shows none (gt-vvuewi).
func urlCarriesPassword(s string) bool {
	if !strings.Contains(s, "://") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return userinfoPasswordShape.MatchString(s)
	}
	if u.User != nil {
		if password, ok := u.User.Password(); ok && password != "" {
			return true
		}
	}
	// A URL that parses is judged by what it parsed to: https://host:443/@scope/pkg
	// has a port and an @ in its path and no userinfo, so it is not a finding.
	return false
}

// isSecret reports whether value, held under a credential name, is reportable.
// Empty values and placeholders are not. A value that is only an environment
// reference names where the secret lives, so it is not one. A field named
// exactly keys lists names, not a credential, unless its value is token-shaped
// by config.LooksLikeSecret; a longer name (api_keys) gets no such exemption.
// The one shape exemption is a setting that counts or switches tokens: the
// plural word "tokens" as a whole name segment (MAX_OUTPUT_TOKENS) or camel-case (inputTokens) with a
// number or on/off/true/false, and no other credential word in the name
// (API_KEY_TOKENS is not exempt). Under key, secret, password or the singular
// token, no value is exempt by shape.
func isSecret(name, value string) bool {
	if value == "" || strings.EqualFold(value, redactedMarker) || strings.EqualFold(value, "redacted") {
		return false
	}
	if envRefOnly.MatchString(value) {
		return false
	}
	if strings.EqualFold(name, "keys") && !config.LooksLikeSecret("", value) {
		return false
	}
	rest, ok := tokenCountName(name)
	return !(ok && countOrFlag.MatchString(value) && !credentialName(rest))
}

// tokenCountName reports a token-count name, and the name with its Tokens word replaced by _, so apiKeyTokens is apiKey_.
func tokenCountName(name string) (string, bool) {
	if tokensSegment.MatchString(name) {
		return tokensSegment.ReplaceAllString(name, "_"), true
	}
	return camelTokens.ReplaceAllString(name, "${1}_${2}"), camelTokens.MatchString(name)
}

// nameRuleExempt reports whether the string value held under top's current key
// is a field whose name reads as a credential but is not one: a Kubernetes
// toleration's key under any parent, and the daemon's om_token_meta descriptor at
// the document root. The path is matched exactly, by the last three steps and the
// depth, never by walking from the root; no other key, depth or name shape is
// exempt. Only the name rule is skipped, so a token-shaped value in either field
// is still a value:shape finding. By design a real password that is not
// token-shaped, held in one of those two fields, passes the name rule.
func nameRuleExempt(top *jsonFrame) bool {
	if top.key == "om_token_meta" && top.depth == 1 && top.seg == (pathSeg{key: "daemon"}) {
		return true
	}
	return top.key == "key" && top.seg == (pathSeg{index: true}) && top.parent != nil && top.parent.seg == (pathSeg{key: "tolerations"})
}

// pathSeg is one step of a JSON path: an object member's key, or an array
// position. They are told apart by type, not by spelling: an object whose member
// is named "[*]" is a key, and no key equals an index.
type pathSeg struct {
	key   string
	index bool
}

// hit is one credential value in valid JSON: its rule and the byte span of its
// literal, a string or a number.
type hit struct {
	rule     string
	from, to int
}

// valueShapeRule names a token-shaped word in a string value, whatever its key.
// RedactJSON never rewrites it: the document is refused instead.
const valueShapeRule = "value:shape"

// isValueShapeSplit separates the words of a string value that a token can hide in.
// A token joined to its name by = or :, or set in brackets, is its own word.
func isValueShapeSplit(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(`,;"'()=:[]{}<>`, r)
}

// valueShapeSplits are tried in order: isValueShapeSplit, that plus the backtick,
// and that without = and :, so a token in backticks or with = or : in its first 16
// characters is found while the first split keeps counting as today.
var valueShapeSplits = []func(rune) bool{
	isValueShapeSplit,
	func(r rune) bool { return r == '`' || isValueShapeSplit(r) },
	func(r rune) bool { return r == '`' || (isValueShapeSplit(r) && r != '=' && r != ':') },
}

// valueShapeEscape matches a backslash escape or a percent-encoded byte.
var valueShapeEscape = regexp.MustCompile(`(?s)\\u[0-9a-fA-F]{4}|\\.|%[0-9a-fA-F]{2}`)

// valueWord is a word of the token-shape pass and its byte offset in the input.
type valueWord struct {
	start int
	text  string
}

const valueShapeTokenBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-" // letters, digits, _ . -

// valueShapeRuns cuts s at every byte outside valueShapeTokenBytes, drops
// leading _ . - from each run, and returns the words with their byte offsets.
func valueShapeRuns(s string) []valueWord {
	var out []valueWord
	start := -1
	for i := 0; i <= len(s); i++ {
		tok := i < len(s) && strings.IndexByte(valueShapeTokenBytes, s[i]) >= 0
		if tok && start < 0 {
			start = i
		}
		if !tok && start >= 0 {
			k := start
			for k < i && strings.IndexByte("_.-", s[k]) >= 0 {
				k++
			}
			if k < i {
				out = append(out, valueWord{start: k, text: s[k:i]})
			}
			start = -1
		}
	}
	return out
}

// valueShapeWords returns the words of two readings of s, ordered by offset,
// each (offset, text) pair once. Reading 1 replaces each backslash escape and
// percent-encoded byte with same-length spaces; reading 2 replaces nothing, so
// a backslash or percent only ends a word and keeps the byte after it. Both
// cut at non-token bytes and drop leading _ . -, so neither loses a byte that
// could start a token. The replacement keeps the length, so offsets index s.
func valueShapeWords(s string) []valueWord {
	rep := valueShapeEscape.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat(" ", len(m)) })
	out := append(valueShapeRuns(rep), valueShapeRuns(s)...)
	slices.SortFunc(out, func(a, b valueWord) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return strings.Compare(a.text, b.text)
	})
	return slices.Compact(out)
}

// valueShapeCount counts the token-shaped words of s across valueShapeSplits and
// valueShapeWords. Every pass fills counted: a later split's word is skipped
// when it contains a counted word, and a valueShapeWords word is skipped when it
// equals, contains or sits inside a counted word, so a token is counted once.
func valueShapeCount(s string) int {
	var counted []string
	n := 0
	for i, split := range valueShapeSplits {
		for _, word := range strings.FieldsFunc(s, split) {
			if !config.LooksLikeSecret("", word) || i > 0 && slices.ContainsFunc(counted, func(c string) bool { return strings.Contains(word, c) }) {
				continue
			}
			counted = append(counted, word)
			n++
		}
	}
	for _, w := range valueShapeWords(s) {
		if config.LooksLikeSecret("", w.text) && !slices.ContainsFunc(counted, func(c string) bool {
			return strings.Contains(w.text, c) || strings.Contains(c, w.text)
		}) {
			counted = append(counted, w.text)
			n++
		}
	}
	return n
}

// appendValueShape adds one hit per word of s that valueShapeCount counts. The span
// is the string literal that ends before end, and no word is kept, so no part of a
// token can reach a finding.
func appendValueShape(out []hit, data []byte, s string, end int) []hit {
	for n := valueShapeCount(s); n > 0; n-- {
		out = append(out, hit{rule: valueShapeRule, from: stringStart(data, end), to: end})
	}
	return out
}

// jsonFrame is one object or array the walk is inside. Its place in the document
// is a parent link, its depth and the step that led into it, not a copied path:
// opening a container is O(1), so a document nested to the decoder's limit is
// scanned in time proportional to its size.
type jsonFrame struct {
	object  bool
	wantKey bool
	key     string // the current key (object) or the member key that opened the array
	cred    bool   // the current key of an object names a credential
	owned   bool   // the value this container holds sits under a credential-named key
	owner   string // that credential key, when owned
	parent  *jsonFrame
	depth   int     // containers above this one
	seg     pathSeg // the step from the parent into this container
}

// ownerKey reports the credential-named key that owns the value f holds next, and
// whether there is one. That is the member key an object is positioned on, or, for
// a value inside a credential's value, the key that owns the whole value. A nil f
// (the top level) owns nothing.
func (f *jsonFrame) ownerKey() (string, bool) {
	if f == nil {
		return "", false
	}
	if f.owned {
		return f.owner, true
	}
	if f.object && f.cred && !nameRuleExempt(f) {
		return f.key, true
	}
	return "", false
}

// stepInto is the step a value held by f takes: its member key in an object, an
// index in an array.
func (f *jsonFrame) stepInto() pathSeg {
	if f.object {
		return pathSeg{key: f.key}
	}
	return pathSeg{index: true}
}

// jsonHits walks valid JSON token by token, so every occurrence of a key is seen
// (duplicates included). A string under a credential name is a key hit, and so is
// every string leaf of the value that key owns: each string in a nested object or
// array under it, at any depth, is a hit under that key, unless the name rule is
// exempt at the key's path. A number in either place is a key hit too, under the
// value rules isSecret applies; a boolean and a null are not. Every other string
// value, in an object, an array or at the top, is a key hit when it is a URL with a
// userinfo password, and is otherwise checked by shape. An object key is checked by
// shape too, so a token-shaped key is a value:shape finding (gt-eksa5j). The walk is
// linear in the document: opening a container costs O(1) and the path test reads three
// steps.
func jsonHits(data []byte) ([]hit, error) {
	var stack []*jsonFrame
	var out []hit
	dec := json.NewDecoder(bytes.NewReader(data))
	// UseNumber keeps a number literal outside float64's range (9e99999) as a token
	// instead of failing the decode, which would send FindCredentials to the text scan.
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		end := int(dec.InputOffset())
		var top *jsonFrame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				f := &jsonFrame{object: d == '{', wantKey: d == '{', parent: top}
				if top != nil {
					f.depth, f.seg = top.depth+1, top.stepInto()
				}
				// An array's elements name the member key that opened it, carried
				// through nested arrays, so a URL with a password in an element is
				// a finding under that key.
				if d == '[' && top != nil {
					f.key = top.key
				}
				// A credential-named key owns the whole value under it, so a nested
				// object or array inside that value is owned by the same key and its
				// leaves are findings like a direct value; without this the key list
				// was copied into the backup unredacted (gt-ourmlj, gt-pwfy1z). The
				// name exemption is applied by ownerKey at the key's position, so an
				// exempt key owns nothing and its nested values are not owned either.
				if owner, ok := top.ownerKey(); ok {
					f.owned, f.owner = true, owner
				}
				stack = append(stack, f)
			default:
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].object {
					stack[len(stack)-1].wantKey = true
				}
			}
			continue
		}
		s, isString := tok.(string)
		// The decoder is built with UseNumber, so a JSON number is a json.Number.
		_, isNumber := tok.(json.Number)
		switch {
		case top == nil || !top.object:
			owner, owned := top.ownerKey()
			if isString {
				switch {
				case owned && isSecret(owner, s):
					out = append(out, hit{rule: "json:" + owner, from: stringStart(data, end), to: end})
				case urlCarriesPassword(s):
					// A top-level string has no key, so its rule names an empty one.
					key := ""
					if top != nil {
						key = top.key
					}
					out = append(out, hit{rule: "json:" + key, from: stringStart(data, end), to: end})
				default:
					out = appendValueShape(out, data, s, end)
				}
			} else if isNumber && owned {
				if h, ok := numberHit(owner, data, end); ok {
					out = append(out, h)
				}
			}
		case top.wantKey:
			out = appendValueShape(out, data, s, end)
			top.key, top.cred, top.wantKey = s, credentialName(s), false
		default:
			owner, owned := top.ownerKey()
			if isString {
				switch {
				case owned && isSecret(owner, s):
					out = append(out, hit{rule: "json:" + owner, from: stringStart(data, end), to: end})
				case urlCarriesPassword(s):
					out = append(out, hit{rule: "json:" + top.key, from: stringStart(data, end), to: end})
				default:
					out = appendValueShape(out, data, s, end)
				}
			} else if isNumber && owned {
				if h, ok := numberHit(owner, data, end); ok {
					out = append(out, h)
				}
			}
			top.wantKey = true
		}
	}
}

// numberStart returns the offset of the first byte of the JSON number literal that
// ends at end. A number holds only digits, a sign, a decimal point and an exponent
// marker, so the scan stops at the delimiter before it (: , [ { or a space).
func numberStart(data []byte, end int) int {
	start := end
	for start > 0 {
		c := data[start-1]
		if !(c >= '0' && c <= '9' || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E') {
			break
		}
		start--
	}
	return start
}

// numberHit reports a number literal held under the credential key owner as a
// finding, unless isSecret refuses the value. It is judged on the literal text, so a
// number is exempt exactly where a string under the same key is (a token count, a
// field named keys). Booleans and null never reach it (gt-6seq32).
func numberHit(owner string, data []byte, end int) (hit, bool) {
	start := numberStart(data, end)
	if !isSecret(owner, string(data[start:end])) {
		return hit{}, false
	}
	return hit{rule: "json:" + owner, from: start, to: end}, true
}

// stringStart returns the offset of the opening quote of the string ending before end.
func stringStart(data []byte, end int) int {
	for i := end - 2; i >= 0; i-- {
		if data[i] != '"' {
			continue
		}
		slashes := 0
		for j := i - 1; j >= 0 && data[j] == '\\'; j-- {
			slashes++
		}
		if slashes%2 == 0 {
			return i
		}
	}
	return 0
}

// FindCredentials returns one rule name per credential in data, never a value.
// Valid JSON is walked: a string or a number under a credential-named key, or nested
// anywhere inside the value that key owns, is a json:key finding unless its path is
// exempt, a string value that is a URL with a userinfo password is a json:key finding
// under any key, and a token-shaped word in any other string value or object key is a
// value:shape finding. Anything else is scanned for
// NAME=value, "key": "value", a TOML or INI key = value entry, a YAML name: value
// entry and each pair of a single-line YAML flow mapping, whose last dotted segment
// decides the name; an env value or a quoted JSON
// member that is a URL with a userinfo password is a finding under env:name or
// json:key as well. Every word of that text, comment lines included, is also judged
// by shape, one value:shape finding per word.
func FindCredentials(data []byte) []string {
	var found []string
	if hits, err := jsonHits(data); err == nil {
		for _, h := range hits {
			found = append(found, h.rule)
		}
		return found
	}
	for _, m := range envLine.FindAllSubmatch(data, -1) {
		name := string(m[1])
		value := strings.Trim(strings.TrimSpace(string(m[2])), `"'`)
		if (credentialName(name) && isSecret(name, value)) || urlCarriesPassword(value) {
			found = append(found, "env:"+name)
		}
	}
	for _, m := range jsonMember.FindAllSubmatch(data, -1) {
		name, value := string(m[1]), string(m[2])
		if (credentialName(name) && isSecret(name, value)) || urlCarriesPassword(value) {
			found = append(found, "json:"+name)
		}
	}
	for _, loc := range yamlLine.FindAllSubmatchIndex(data, -1) {
		key := string(data[loc[2]:loc[3]])
		name := lastSegment(key)
		var raw string
		if loc[4] >= 0 {
			raw = string(data[loc[4]:loc[5]])
		}
		// An entry with no value on its own line, or only a comment, has its value in
		// the lines indented below it, as YAML reads it. That body is judged under a
		// credential name, from the end of the key's line (gt-ffr5ej).
		if v := strings.TrimSpace(raw); v == "" || v[0] == '#' {
			if credentialName(name) && emptyEntrySecret(name, blockScalarBody(data, loc[1], loc[2]-loc[0])) {
				found = append(found, "yaml:"+key)
			}
			continue
		}
		// A block scalar header (| or >) opens a value made of the lines below it,
		// indented deeper than the key. The header alone is not a verdict: that
		// body is judged as the value, so a clean block under a credential name
		// does not refuse the file (gt-ultan3).
		if blockScalarHeader.MatchString(strings.TrimSpace(raw)) {
			if credentialName(name) && blockScalarSecret(name, blockScalarBody(data, loc[5], loc[2]-loc[0])) {
				found = append(found, "yaml:"+key)
			}
			continue
		}
		// A value that is itself a flow mapping has its pairs judged too, so a
		// credential pair under a non-credential outer key is read. The outer key is
		// still judged below as a scalar, as before, so a credential key whose value
		// is a flow mapping stays a finding (gt-z2ecny).
		if rules, isFlow := flowMappingSecrets(raw); isFlow {
			found = append(found, rules...)
		}
		value := yamlValue(raw)
		if credentialName(name) && isSecret(name, value) {
			found = append(found, "yaml:"+key)
		}
	}
	// A line that is a whole flow mapping has no key for yamlLine, so its pairs
	// are read here (gt-z2ecny).
	for _, m := range flowLine.FindAllSubmatch(data, -1) {
		if rules, isFlow := flowMappingSecrets(string(m[1])); isFlow {
			found = append(found, rules...)
		}
	}
	for _, loc := range tomlLine.FindAllSubmatchIndex(data, -1) {
		var key string
		var sep byte
		var raw string
		switch {
		case loc[2] >= 0: // a double-quoted key
			key, sep, raw = string(data[loc[2]:loc[3]]), data[loc[6]], string(data[loc[8]:loc[9]])
		case loc[4] >= 0: // a single-quoted key
			key, sep, raw = string(data[loc[4]:loc[5]]), data[loc[6]], string(data[loc[8]:loc[9]])
		default: // a bare key, which only the = form matches
			key, sep, raw = string(data[loc[10]:loc[11]]), '=', string(data[loc[12]:loc[13]])
		}
		name := lastSegment(key)
		if !credentialName(name) {
			continue
		}
		value := yamlValue(raw)
		if !isSecret(name, value) {
			continue
		}
		rule := "toml:" + key
		if sep == ':' {
			rule = "yaml:" + key
		}
		found = append(found, rule)
	}
	// Every word of every line is judged by shape, comment lines included, so a
	// token is a finding wherever it sits in text that is not JSON (gt-xgijpb).
	// It uses the same splits a JSON string uses; a newline splits words too.
	for n := valueShapeCount(string(data)); n > 0; n-- {
		found = append(found, valueShapeRule)
	}
	return found
}

// RedactJSON replaces every credential value with the marker, leaving every other
// byte alone, and returns the count. That includes a number under a credential name,
// every string and number leaf nested inside the value of one, and a URL with a
// userinfo password, whatever its key. A token-shaped word in a value that is not
// under a credential name and is not such a URL is not rewritten,
// so it survives into the output and the check below refuses the document. It
// refuses input that is not valid JSON, and its own output if a finding or a syntax
// error survives.
func RedactJSON(data []byte) (out []byte, n int, err error) {
	if !json.Valid(data) {
		return nil, 0, errors.New("townstate: input is not valid JSON, refusing to redact it")
	}
	hits, err := jsonHits(data)
	if err != nil {
		return nil, 0, fmt.Errorf("townstate: reading JSON: %w", err)
	}
	var buf bytes.Buffer
	last := 0
	for _, h := range hits {
		if h.rule == valueShapeRule {
			continue
		}
		buf.Write(data[last:h.from])
		buf.WriteString(`"` + redactedMarker + `"`)
		last = h.to
		n++
	}
	buf.Write(data[last:])
	out = buf.Bytes()
	if !json.Valid(out) || len(FindCredentials(out)) > 0 {
		return nil, 0, errors.New("townstate: redaction left a credential or broke the document, refusing the output")
	}
	return out, n, nil
}
