package done

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
)

// resultFileIO is the outbox file a test hands WriteSubmittedResult: read
// returns raw or err, and written records the bytes write landed.
type resultFileIO struct {
	raw      []byte
	written  []byte
	err      error
	writeErr error
}

func (f *resultFileIO) read() ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.raw, nil
}

func (f *resultFileIO) write(data []byte) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = data
	return nil
}

// TestNoBeadAccessWriteSubmittedResult: a submission keeps every field of the
// result the seat wrote; an unreadable, invalid or unwritable result is an error.
func TestNoBeadAccessWriteSubmittedResult(t *testing.T) {
	t.Parallel()
	bead := "gt-write1"
	at := time.Date(2026, time.November, 30, 17, 0, 0, 0, time.UTC)
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-write1", Head: "0123abcd", Target: "main", SubmittedAt: at}
	title, acceptance := "the task", "- [x] one\n- [ ] two\n- [x] three"
	earlier := outbox.Result{Status: outbox.StatusDeferred, Title: &title, Acceptance: &acceptance, Ticked: []int{0, 2}, Findings: []string{"a defect"}}
	for name, tc := range map[string]struct {
		file    resultFileIO
		sub     outbox.Submission
		want    outbox.Result
		wantErr string
	}{
		"an earlier result's ticks survive": {file: resultFileIO{raw: outbox.Encode(bead, earlier)}, sub: sub,
			want: outbox.Result{Status: outbox.StatusDone, Title: &title, Acceptance: &acceptance, Ticked: []int{0, 2}, Findings: []string{"a defect"}, Submission: &sub}},
		"no result.json is an empty result": {file: resultFileIO{err: fs.ErrNotExist}, sub: sub,
			want: outbox.Result{Status: outbox.StatusDone, Submission: &sub}},
		"an unreadable result refuses": {file: resultFileIO{err: errors.New("input/output error")}, sub: sub, wantErr: "cannot be read"},
		"an invalid result refuses":    {file: resultFileIO{raw: []byte("{")}, sub: sub, wantErr: "does not validate"},
		"a submission git would refuse refuses": {
			sub: outbox.Submission{Branch: "bad branch", Head: "0123abcd", Target: "main"}, wantErr: "submitted result does not validate"},
		"an unwritable result refuses": {file: resultFileIO{err: fs.ErrNotExist, writeErr: errors.New("no space left on device")}, sub: sub, wantErr: "cannot be written"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := WriteSubmittedResult(tc.file.read, tc.file.write, bead, tc.sub)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || tc.file.written != nil {
					t.Fatalf("WriteSubmittedResult = %v, wrote %q; want an error naming %q and nothing written", err, tc.file.written, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteSubmittedResult = %v, want nil", err)
			}
			got, err := outbox.Validate(tc.file.written, nil, bead)
			if err != nil {
				t.Fatalf("the written result does not validate: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the written result = %+v, want %+v", got, tc.want)
			}
		})
	}
}
