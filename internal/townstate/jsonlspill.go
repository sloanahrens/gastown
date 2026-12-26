package townstate

import (
	"errors"
	"fmt"
	"io"
)

// spillFile is the temporary file spillJSONL filters a .jsonl stream into.
type spillFile interface {
	io.ReadWriteSeeker
	io.Closer
	Name() string
}

// jsonlSpill is a filtered .jsonl stream held in a temporary file: body reads
// the kept lines, size is their byte count, left and total count lines left out
// and read, and cleanup closes and removes the file.
type jsonlSpill struct {
	body        io.Reader
	size        int64
	left, total int
	rules       []string
	cleanup     func() error
}

// spillJSONL filters r once into a temporary file in dir, rewriting a flagged
// line with rewrite when it is not nil; an empty dir is refused, since
// os.CreateTemp would fall back to the system temp directory. Changing r after
// this returns leaves body and size as the bytes judged. On any error the file
// is closed and removed, joined with both failures.
func (o townOps) spillJSONL(dir string, r io.Reader, bound int, rewrite func([]byte) []byte) (jsonlSpill, error) {
	if dir == "" {
		return jsonlSpill{}, errors.New("townstate: jsonl spill directory is empty")
	}
	o = o.withDefaults()
	f, err := o.createTemp(dir)
	if err != nil {
		return jsonlSpill{}, fmt.Errorf("townstate: creating the jsonl spill file: %w", err)
	}
	out := &countWriter{w: f}
	var s jsonlSpill
	s.left, s.total, s.rules, err = filterJSONLLinesRewriting(r, out, bound, rewrite)
	if err == nil {
		if _, err = f.Seek(0, io.SeekStart); err == nil {
			s.body = f
			s.size = out.n
			s.cleanup = func() error { return errors.Join(f.Close(), o.remove(f.Name())) }
			return s, nil
		}
	}
	return jsonlSpill{}, errors.Join(fmt.Errorf("townstate: spilling the jsonl stream: %w", err), f.Close(), o.remove(f.Name()))
}

// countWriter counts the bytes written through to w.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
