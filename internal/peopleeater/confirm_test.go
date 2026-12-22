package peopleeater

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// testPrompt is the prompt every ConfirmYes test writes.
const testPrompt = "Send the proposal?"

// maxTestReads stops a fake reader that would otherwise never end, so a regression fails its
// test instead of hanging the run. It is above both the line cap and the empty-read bound.
const maxTestReads = 1000

// recordingReader serves in and notes what out held when its first read began.
type recordingReader struct {
	in    io.Reader
	out   *bytes.Buffer
	reads int
	seen  string
}

func (r *recordingReader) Read(p []byte) (int, error) {
	if r.reads == 0 {
		r.seen = r.out.String()
	}
	r.reads++
	return r.in.Read(p)
}

// failingWriter fails every write with err.
type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// endlessLine yields 'a' with no newline, forever.
type endlessLine struct{ reads int }

func (e *endlessLine) Read(p []byte) (int, error) {
	e.reads++
	if e.reads > maxTestReads {
		return 0, errors.New("endless line was read past the test limit")
	}
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

// noProgressReader returns no bytes and no error, forever.
type noProgressReader struct{ reads int }

func (r *noProgressReader) Read([]byte) (int, error) {
	r.reads++
	if r.reads > maxTestReads {
		return 0, errors.New("no-progress reader was read past the test limit")
	}
	return 0, nil
}

func TestConfirmYesConfirmsTypedYes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, input string
	}{
		{"yes then newline", "yes\n"},
		{"yes padded with spaces", " yes \n"},
		{"yes with a CRLF ending", "yes\r\n"},
		{"yes then end of input", "yes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			ok, err := ConfirmYes(strings.NewReader(tc.input), &out, testPrompt)
			if err != nil || !ok {
				t.Errorf("ConfirmYes(%q) = %v, %v; want true, nil", tc.input, ok, err)
			}
		})
	}
}

func TestConfirmYesWritesPromptBeforeReading(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	in := &recordingReader{in: strings.NewReader("yes\n"), out: &out}
	if _, err := ConfirmYes(in, &out, testPrompt); err != nil {
		t.Fatalf("ConfirmYes error = %v; want nil", err)
	}
	if want := testPrompt + " "; in.seen != want {
		t.Errorf("out held %q when the first read began; want the prompt %q written first", in.seen, want)
	}
}

func TestConfirmYesRefusesOtherAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, input string
	}{
		{"capitalised Yes", "Yes\n"},
		{"single letter y", "y\n"},
		{"yes with a trailing word", "yes please\n"},
		{"empty line", "\n"},
		{"whitespace-only line", "   \n"},
		{"end of input before any byte", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			ok, err := ConfirmYes(strings.NewReader(tc.input), &out, testPrompt)
			if ok || err != nil {
				t.Errorf("ConfirmYes(%q) = %v, %v; want false, nil", tc.input, ok, err)
			}
		})
	}
}

func TestConfirmYesLineLimit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   io.Reader
		want bool
	}{
		{"a 256-byte line trimmed to yes confirms", strings.NewReader("yes" + strings.Repeat(" ", 253) + "\n"), true},
		{"a 257-byte line refuses", strings.NewReader("yes" + strings.Repeat(" ", 254) + "\n"), false},
		{"an endless line refuses without reading the rest", &endlessLine{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			ok, err := ConfirmYes(tc.in, &out, testPrompt)
			if err != nil || ok != tc.want {
				t.Errorf("ConfirmYes = %v, %v; want %v, nil", ok, err, tc.want)
			}
		})
	}
}

func TestConfirmYesWriteError(t *testing.T) {
	t.Parallel()
	boom := errors.New("write failed")
	ok, err := ConfirmYes(strings.NewReader("yes\n"), failingWriter{err: boom}, testPrompt)
	if ok || !errors.Is(err, boom) {
		t.Errorf("ConfirmYes with a failing writer = %v, %v; want false and %v", ok, err, boom)
	}
}

func TestConfirmYesReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("read failed")
	cases := []struct {
		name string
		in   io.Reader
		want error
	}{
		{"a read that fails before any byte", iotest.ErrReader(boom), boom},
		{"a read that fails after yes", io.MultiReader(strings.NewReader("yes"), iotest.ErrReader(boom)), boom},
		{"a reader that makes no progress", &noProgressReader{}, io.ErrNoProgress},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			ok, err := ConfirmYes(tc.in, &out, testPrompt)
			if ok || !errors.Is(err, tc.want) {
				t.Errorf("ConfirmYes = %v, %v; want false and %v", ok, err, tc.want)
			}
		})
	}
}
