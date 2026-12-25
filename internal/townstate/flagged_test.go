package townstate

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/steveyegge/gastown/internal/guard"
)

// flaggedToken is token-shaped and built from parts, so no credential literal
// sits in this file.
const flaggedToken = "sk-" + "abcdefghijklmnop1234"

// zeroReader yields zeros forever, so a bound is exercised without holding the
// input in the test.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// refuseReader fails every read.
type refuseReader struct{}

func (refuseReader) Read([]byte) (int, error) { return 0, errors.New("the host refused the read") }

// jsonlErrReader and jsonlErrWriter return err, so a test can tell its own error came back.
type jsonlErrReader struct{ err error }

func (r jsonlErrReader) Read([]byte) (int, error) { return 0, r.err }

type jsonlErrWriter struct{ err error }

func (w jsonlErrWriter) Write([]byte) (int, error) { return 0, w.err }

// jsonlPrefix returns a clean JSON line of n bytes ending in a newline.
func jsonlPrefix(n int) string {
	return `{"pad":"` + strings.Repeat("a", n-11) + `"}` + "\n"
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("writing the gzip member: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("closing the gzip member: %v", err)
	}
	return buf.Bytes()
}

func TestFlaggedContent(t *testing.T) {
	t.Parallel()
	truncated := gzipBytes(t, []byte("the build ran for twenty minutes\n"))
	truncated = truncated[:len(truncated)-4]
	var over bytes.Buffer
	zw := gzip.NewWriter(&over)
	if _, err := io.Copy(zw, io.LimitReader(zeroReader{}, maxFlaggedBytes+1)); err != nil {
		t.Fatalf("compressing over the bound: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("closing the gzip member: %v", err)
	}
	cases := []struct {
		label string
		in    io.Reader
		want  string // "pass", "fail" or "unknown"
	}{
		{"plain file naming a credential", bytes.NewReader([]byte("API_KEY=" + flaggedToken + "\n")), "fail"},
		{"plain file holding a token-shaped word", bytes.NewReader([]byte(`{"note":"run with ` + flaggedToken + ` please"}`)), "fail"},
		{"clean plain file", bytes.NewReader([]byte("the build ran for twenty minutes\n")), "pass"},
		{"gzip file naming a credential", bytes.NewReader(gzipBytes(t, []byte("API_KEY="+flaggedToken+"\n"))), "fail"},
		{"clean gzip file", bytes.NewReader(gzipBytes(t, []byte("the build ran for twenty minutes\n"))), "pass"},
		{"gzip magic that does not decompress", bytes.NewReader([]byte{0x1f, 0x8b, 0x00, 0x00}), "fail"},
		{"truncated gzip member", bytes.NewReader(truncated), "fail"},
		{"gzip inside gzip holding a credential", bytes.NewReader(gzipBytes(t, gzipBytes(t, []byte("API_KEY="+flaggedToken+"\n")))), "fail"},
		{"a second gzip member holding a credential", bytes.NewReader(append(gzipBytes(t, []byte("the build ran\n")), gzipBytes(t, []byte("API_KEY="+flaggedToken+"\n"))...)), "fail"},
		{"a gzip member followed by garbage", bytes.NewReader(append(gzipBytes(t, []byte("the build ran\n")), []byte("not a member")...)), "fail"},
		{"empty file", bytes.NewReader(nil), "pass"},
		{"file over the bound", io.LimitReader(zeroReader{}, maxFlaggedBytes+1), "fail"},
		{"gzip content over the bound", bytes.NewReader(over.Bytes()), "fail"},
		{"a failing reader", refuseReader{}, "unknown"},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			res := FlaggedContent(c.in)
			got := "unknown"
			switch {
			case res.IsPass():
				got = "pass"
			case res.IsFail():
				got = "fail"
			}
			if got != c.want {
				t.Fatalf("FlaggedContent(%s) = %v, want %s", c.label, res, c.want)
			}
			if !res.IsPass() && strings.Contains(res.Err().Error(), flaggedToken) {
				t.Errorf("FlaggedContent(%s) reason holds the credential: %v", c.label, res)
			}
		})
	}
}

// TestJudgeWhy: each failure path of judgeWhy names its reason and the guard's
// message; a credential names up to three of its sorted distinct rule classes, and
// its exact reason is the oracle that no key or value reached it; a clean file has
// no reason.
func TestJudgeWhy(t *testing.T) {
	t.Parallel()
	truncated := gzipBytes(t, []byte("the build ran for twenty minutes\n"))
	truncated = truncated[:len(truncated)-4]
	cases := []struct {
		label, msg string // msg is the guard's message when a row names it
		in         []byte
		pass       bool
		why        string
	}{
		{label: "file over the bound", in: make([]byte, maxFlaggedBytes+1), why: "over the bound"},
		{label: "gzip inflating past the bound", in: gzipBytes(t, make([]byte, maxFlaggedBytes+1)), why: "over the bound", msg: "the decompressed content is over the bound"},
		{label: "gzip that does not decompress", in: []byte{0x1f, 0x8b, 0x00, 0x00}, why: "gzip does not decompress"},
		{label: "truncated gzip", in: truncated, why: "gzip does not decompress to its end"},
		{label: "gzip inside gzip", in: gzipBytes(t, gzipBytes(t, []byte("API_KEY="+flaggedToken+"\n"))), why: "gzip inside gzip"},
		{label: "credential-name assignment", in: []byte("DEEPSEEK_API_KEY=abc\n"), why: "env"},
		{label: "token-shaped word", in: []byte(`{"note":"run with ` + flaggedToken + ` please"}`), why: "value:shape"},
		{label: "credential key holding a token-shaped part", in: []byte(`{"api_key":"` + flaggedToken + `"} trailing`), why: "json, value:shape"},
		{label: "four keys in one class", in: []byte(`{"password":"p","token":"on","api_key":"12345","secret":"s"}`), why: "json"},
		{label: "clean file", in: []byte("the build ran for twenty minutes\n"), pass: true},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			res, why := judgeWhy(c.in)
			if res.IsPass() != c.pass {
				t.Fatalf("judgeWhy(%s) = %v, want pass %v", c.label, res, c.pass)
			}
			if why != c.why {
				t.Errorf("judgeWhy(%s) reason = %q, want %q", c.label, why, c.why)
			}
			if c.msg != "" && (!res.IsFail() || res.Err().Error() != c.msg) {
				t.Errorf("judgeWhy(%s) = %v, want the guard message %q", c.label, res, c.msg)
			}
		})
	}
}

// TestFilterJSONLLinesLineByLine: whole lines keep in order with a marker in
// place of each flagged or non-JSON line, and a blank line is kept.
func TestFilterJSONLLinesLineByLine(t *testing.T) {
	t.Parallel()
	clean := `{"k":"a"}` + "\n"
	token := `{"note":"` + flaggedToken + `"}` + "\n"
	in := clean + token + `{"theme":"dark"}` + "\n" + "\n" + "api_key: hunter2\n" + "the build ran\n"
	want := clean + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" +
		`{"theme":"dark"}` + "\n" + "\n" +
		`{"backup_omitted_line":5,"rules":"yaml"}` + "\n" +
		`{"backup_omitted_line":6,"rules":"not a JSON line"}` + "\n"
	var out bytes.Buffer
	left, total, rules, err := filterJSONLLines(strings.NewReader(in), &out, 64)
	if err != nil {
		t.Fatalf("filterJSONLLines: %v", err)
	}
	wantRules := []string{"not a JSON line", "value:shape", "yaml"}
	if out.String() != want || left != 3 || total != 6 || !slices.Equal(rules, wantRules) {
		t.Errorf("output %q, left %d, total %d, rules %v; want %q, 3, 6, %v", out.String(), left, total, rules, want, wantRules)
	}
}

// TestFilterJSONLLinesLineEdge: a token line crossing the buffer edge at byte
// bound, or starting at bound-1, is judged whole and left out; the two lines of
// a YAML block scalar are both left out.
func TestFilterJSONLLinesLineEdge(t *testing.T) {
	t.Parallel()
	tokenLine := `{"note":"` + flaggedToken + `"}` + "\n"
	tokenMarker := `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n"
	notJSON1 := `{"backup_omitted_line":1,"rules":"not a JSON line"}` + "\n"
	notJSON2 := `{"backup_omitted_line":2,"rules":"not a JSON line"}` + "\n"
	cases := []struct {
		label, in, want    string
		bound, left, total int
		rules              []string
	}{
		{"token straddles bound", jsonlPrefix(21) + tokenLine, jsonlPrefix(21) + tokenMarker, 40, 1, 2, []string{"value:shape"}},
		{"token starts on bound minus 1", jsonlPrefix(30) + tokenLine, jsonlPrefix(30) + tokenMarker, 40, 1, 2, []string{"value:shape"}},
		{"yaml block scalar lines", "password: |\n  hunter2\n", notJSON1 + notJSON2, 64, 2, 2, []string{"not a JSON line"}},
		{"line of exactly the bound", jsonlPrefix(40), jsonlPrefix(40), 40, 0, 1, nil},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			left, total, rules, err := filterJSONLLines(strings.NewReader(c.in), &out, c.bound)
			if err != nil {
				t.Fatalf("filterJSONLLines: %v", err)
			}
			if out.String() != c.want || left != c.left || total != c.total || !slices.Equal(rules, c.rules) {
				t.Errorf("output %q, left %d, total %d, rules %v; want %q, %d, %d, %v", out.String(), left, total, rules, c.want, c.left, c.total, c.rules)
			}
		})
	}
}

// TestFilterJSONLLinesOverBound: a line over the bound gets its marker and count.
func TestFilterJSONLLinesOverBound(t *testing.T) {
	t.Parallel()
	clean := `{"k":"a"}` + "\n"
	long := `{"x":"` + strings.Repeat("a", 20) + `"}` + "\n"
	cases := []struct {
		label, in, want string
		left, total     int
	}{
		{"between clean lines", clean + long + clean, clean + `{"backup_omitted_line":2,"rules":"over the bound"}` + "\n" + clean, 1, 3},
		{"final line without newline", long[:len(long)-1], `{"backup_omitted_line":1,"rules":"over the bound"}` + "\n", 1, 1},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			left, total, rules, err := filterJSONLLines(strings.NewReader(c.in), &out, 16)
			if err != nil {
				t.Fatalf("filterJSONLLines: %v", err)
			}
			if out.String() != c.want || left != c.left || total != c.total || !slices.Equal(rules, []string{"over the bound"}) {
				t.Errorf("output %q, left %d, total %d, rules %v; want %q, %d, %d, [over the bound]", out.String(), left, total, rules, c.want, c.left, c.total)
			}
		})
	}
}

// TestFilterJSONLLinesErrors: read, write and bound errors come back; a filter
// error keeps no bytes in memory.
func TestFilterJSONLLinesErrors(t *testing.T) {
	t.Parallel()
	fail := errors.New("the jsonl side failed")
	var out bytes.Buffer
	if _, _, _, err := filterJSONLLines(jsonlErrReader{fail}, &out, 64); !errors.Is(err, fail) {
		t.Errorf("reader error = %v, want %v", err, fail)
	}
	if _, _, _, err := filterJSONLLines(strings.NewReader(`{"k":"a"}`+"\n"), jsonlErrWriter{fail}, 64); !errors.Is(err, fail) {
		t.Errorf("writer error = %v, want %v", err, fail)
	}
	if _, _, _, err := filterJSONLLines(strings.NewReader("the build ran\n"), jsonlErrWriter{fail}, 64); !errors.Is(err, fail) {
		t.Errorf("marker write error = %v, want %v", err, fail)
	}
	if _, _, _, err := filterJSONLLines(strings.NewReader(""), io.Discard, 0); err == nil || !strings.Contains(err.Error(), "bound") {
		t.Errorf("zero bound error = %v, want it to name the bound", err)
	}
	if kept, left, total, ok := keptJSONLLines(jsonlErrReader{fail}, 64, judgeWhy); ok || kept != nil || left != 0 || total != 0 {
		t.Errorf("keptJSONLLines on a failing reader = %q, %d, %d, %v; want omitted whole", kept, left, total, ok)
	}
	if kept, _, _, ok := keptJSONLLines(strings.NewReader(`{"k":"a"}`+"\n"), 0, judgeWhy); ok || kept != nil {
		t.Errorf("keptJSONLLines with a zero bound = %q, %v; want omitted whole", kept, ok)
	}
	if kept, left, total, ok := keptJSONLLines(strings.NewReader(`{"k":"a"}`+"\n"), 64, judgeWhy); ok || kept != nil || left != 0 || total != 1 {
		t.Errorf("keptJSONLLines with no drop = %q, %d, %d, %v; want omitted whole", kept, left, total, ok)
	}
}

// TestFilterJSONLLinesReadErrorAfterLines: a reader that gives two clean lines
// and then fails returns that error from filterJSONLLines, which kept the two
// lines before the error, and keptJSONLLines keeps no bytes.
func TestFilterJSONLLinesReadErrorAfterLines(t *testing.T) {
	t.Parallel()
	fail := errors.New("the jsonl stream failed after two lines")
	two := `{"k":"a"}` + "\n" + `{"k":"b"}` + "\n"
	stream := func() io.Reader {
		return io.MultiReader(strings.NewReader(two), iotest.ErrReader(fail))
	}
	var out bytes.Buffer
	left, total, _, err := filterJSONLLines(stream(), &out, 64)
	if !errors.Is(err, fail) || left != 0 || total != 2 || out.String() != two {
		t.Errorf("filterJSONLLines = %d, %d, %q, %v; want 0, 2, %q and %v", left, total, out.String(), err, two, fail)
	}
	if kept, left, total, ok := keptJSONLLines(stream(), 64, judgeWhy); ok || len(kept) != 0 || left != 0 || total != 2 {
		t.Errorf("keptJSONLLines = %q, %d, %d, %v; want no bytes kept after the error", kept, left, total, ok)
	}
}

// TestKeptJSONLLinesJudgesTheKeptBytesWhole: whole is called once on the kept
// bytes, the two clean lines around the marker. A failing whole omits the file
// with no bytes; judgeWhy keeps it. The failing judge is injected because no real
// input makes two kept lines fail together: each is one complete JSON value.
func TestKeptJSONLLinesJudgesTheKeptBytesWhole(t *testing.T) {
	t.Parallel()
	clean := `{"k":"a"}` + "\n"
	marker := `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n"
	in := clean + `{"note":"` + flaggedToken + `"}` + "\n" + clean
	var judged []byte
	calls := 0
	fail := func(b []byte) (guard.Result, string) {
		calls++
		judged = bytes.Clone(b)
		return guard.Fail("the kept bytes hold a credential"), "the kept bytes hold a credential"
	}
	kept, left, total, ok := keptJSONLLines(strings.NewReader(in), 64, fail)
	if ok || kept != nil || left != 0 || total != 3 {
		t.Errorf("failing whole: keptJSONLLines = %q, %d, %d, %v; want omitted whole", kept, left, total, ok)
	}
	if want := clean + marker + clean; calls != 1 || string(judged) != want {
		t.Errorf("whole was called %d times with %q; want once with %q", calls, judged, want)
	}
	kept, left, total, ok = keptJSONLLines(strings.NewReader(in), 64, judgeWhy)
	if want := clean + marker + clean; !ok || string(kept) != want || left != 1 || total != 3 {
		t.Errorf("judgeWhy: keptJSONLLines = %q, %d, %d, %v; want %q, 1, 3, true", kept, left, total, ok, want)
	}
}

// TestWriteJSONLMarkerDecodesBack: a quote, a control byte and a non-ASCII letter decode back.
func TestWriteJSONLMarkerDecodesBack(t *testing.T) {
	t.Parallel()
	const rules = "a\"b\x01é"
	var buf bytes.Buffer
	if err := writeJSONLMarker(&buf, 7, rules); err != nil {
		t.Fatalf("writeJSONLMarker: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("marker %q does not decode: %v", buf.String(), err)
	}
	if got["backup_omitted_line"] != float64(7) || got["rules"] != rules {
		t.Errorf("marker decoded to %v; want line 7, rules %q", got, rules)
	}
}
