package done

import (
	"errors"
	"io"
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

// TestNoBeadAccessWriteSubmittedResultWithFindings: new findings follow the
// ones held; empty and over-count findings are dropped with warnings, one over
// the byte cap is cut on a rune boundary, and every row writes the submission.
func TestNoBeadAccessWriteSubmittedResultWithFindings(t *testing.T) {
	t.Parallel()
	bead := "gt-write2"
	sub := outbox.Submission{Branch: "polecat/slit/gt-write2", Head: "0123abcd", Target: "main", SubmittedAt: time.Date(2026, time.November, 30, 18, 0, 0, 0, time.UTC)}
	for name, tc := range map[string]struct {
		earlier, findings, want, warn []string
	}{
		"new findings follow the earlier ones":                      {[]string{"a defect"}, []string{"second", "third"}, []string{"a defect", "second", "third"}, nil},
		"an empty finding is warned and not recorded":               {[]string{"a defect"}, []string{"", "kept"}, []string{"a defect", "kept"}, []string{"position 0 is empty"}},
		"findings past the count cap are warned and not recorded":   {[]string{"one", "two", "three", "four"}, []string{"five", "six", "seven"}, []string{"one", "two", "three", "four", "five"}, []string{"position 1 is past", "position 2 is past"}},
		"an over-long multi-byte finding is cut on a rune boundary": {nil, []string{strings.Repeat("€", maxFindingBytes/3+1)}, []string{strings.Repeat("€", maxFindingBytes/3)}, nil},
		"an invalid-UTF-8 finding is replaced before the cut":       {nil, []string{strings.Repeat("x\xff", maxFindingBytes/2)}, []string{strings.Repeat("x"+string(rune(0xFFFD)), maxFindingBytes/4)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := &resultFileIO{err: fs.ErrNotExist}
			if len(tc.earlier) > 0 {
				file = &resultFileIO{raw: outbox.Encode(bead, outbox.Result{Status: outbox.StatusDeferred, Findings: tc.earlier})}
			}
			var warnings strings.Builder
			if err := WriteSubmittedResultWithFindings(file.read, file.write, bead, sub, tc.findings, &warnings); err != nil {
				t.Fatalf("WriteSubmittedResultWithFindings = %v, want nil", err)
			}
			got, err := outbox.Validate(file.written, nil, bead)
			if err != nil {
				t.Fatalf("the written result does not validate: %v", err)
			}
			if got.Status != outbox.StatusDone || !reflect.DeepEqual(got.Submission, &sub) {
				t.Fatalf("the written result = %+v, want a done result submitting %+v", got, sub)
			}
			if !reflect.DeepEqual(got.Findings, tc.want) {
				t.Errorf("the written findings = %q, want %q", got.Findings, tc.want)
			}
			if n := strings.Count(warnings.String(), "\n"); n != len(tc.warn) {
				t.Fatalf("the warnings = %q, want %d", warnings.String(), len(tc.warn))
			}
			for i, want := range tc.warn {
				if !strings.Contains(warnings.String(), want) {
					t.Errorf("warning %d is missing from %q, want it to contain %q", i, warnings.String(), want)
				}
			}
		})
	}
}

// TestNoBeadAccessWriteSubmittedResultTicksFromTask: the boxes TASK.md shows
// ticked join the result's ticked boxes, and text with no boxes has no ticks.
func TestNoBeadAccessWriteSubmittedResultTicksFromTask(t *testing.T) {
	t.Parallel()
	bead := "gt-write3"
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-write3", Head: "0123abcd", Target: "main", SubmittedAt: time.Date(2026, time.December, 23, 14, 0, 0, 0, time.UTC)}
	task := "## Acceptance\n- [x] one\n- [x] two\n- [ ] three\n"
	file := &resultFileIO{err: fs.ErrNotExist}
	if err := WriteSubmittedResultWithTicks(file.read, file.write, bead, sub, nil, task, io.Discard); err != nil {
		t.Fatalf("WriteSubmittedResultWithTicks = %v, want nil", err)
	}
	got, err := outbox.Validate(file.written, nil, bead)
	if err != nil {
		t.Fatalf("the written result does not validate: %v", err)
	}
	if want := []int{0, 1}; !reflect.DeepEqual(got.Ticked, want) {
		t.Errorf("the written ticked boxes = %v, want %v", got.Ticked, want)
	}
	if ticks := TaskTicks(""); ticks != nil {
		t.Errorf("TaskTicks(\"\") = %v, want nil", ticks)
	}
}

// TestNoBeadAccessWriteSubmittedResultUnionsTicks: a tick the result already
// holds and a box TASK.md shows ticked by hand are written once each, as one
// sorted union.
func TestNoBeadAccessWriteSubmittedResultUnionsTicks(t *testing.T) {
	t.Parallel()
	bead := "gt-write4"
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-write4", Head: "0123abcd", Target: "main", SubmittedAt: time.Date(2026, time.December, 23, 15, 0, 0, 0, time.UTC)}
	task := "## Acceptance\n- [x] one\n- [x] two\n- [x] three\n- [ ] four\n"
	file := &resultFileIO{raw: outbox.Encode(bead, outbox.Result{Status: outbox.StatusDeferred, Ticked: []int{2}})}
	if err := WriteSubmittedResultWithTicks(file.read, file.write, bead, sub, nil, task, io.Discard); err != nil {
		t.Fatalf("WriteSubmittedResultWithTicks = %v, want nil", err)
	}
	got, err := outbox.Validate(file.written, nil, bead)
	if err != nil {
		t.Fatalf("the written result does not validate: %v", err)
	}
	if want := []int{0, 1, 2}; !reflect.DeepEqual(got.Ticked, want) {
		t.Errorf("the written ticked boxes = %v, want %v", got.Ticked, want)
	}
}
