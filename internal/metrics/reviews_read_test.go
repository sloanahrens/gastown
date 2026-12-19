package metrics

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
)

func TestReadReviews(t *testing.T) {
	t.Parallel()
	const path = "/town/.runtime/landings/reviews.jsonl"
	body := `{"bead":"gt-a","attempt":2,"verdict":"approve","score":1.00,"findings":0,"finding_text":[{"claim":"secret"}]}` + "\n" +
		`{"bead":"gt-a","attempt":1,"verdict":"request_changes","score":0.62,"findings":3,"head":"deadbeef"}` + "\n" +
		`{"bead":"gt-b","attempt":1,"verdict":"approve","score":0.90,"findings":1}` + "\n" +
		`{"followup_queue":{"bead":"gt-a"}}` + "\n" + `not json` + "\n" + `{"attempt":1,"verdict":"approve","score":0.5}`
	env := Env{Town: "/town", ReadFile: func(p string) ([]byte, error) {
		if p == path {
			return []byte(body), nil
		}
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}}
	var reports []string
	got, err := ReadReviews(env, func(f string, a ...any) { reports = append(reports, fmt.Sprintf(f, a...)) })
	want := map[string][]ReviewRound{
		"gt-a": {{Attempt: 1, Verdict: "request_changes", Score: "0.62", Findings: 3}, {Attempt: 2, Verdict: "approve", Score: "1.00"}},
		"gt-b": {{Attempt: 1, Verdict: "approve", Score: "0.90", Findings: 1}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadReviews = %#v, %v; want %#v", got, err, want)
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "3") {
		t.Fatalf("reports = %q, want one naming 3 skipped lines", reports)
	}
}

func TestReadReviewsMissingAndReadError(t *testing.T) {
	t.Parallel()
	env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return nil, &fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist} }}
	got, err := ReadReviews(env, t.Logf)
	if err != nil || len(got) != 0 {
		t.Fatalf("missing file: got %d rounds, %v; want none and no error", len(got), err)
	}
	boom := errors.New("read failed")
	env.ReadFile = func(string) ([]byte, error) { return nil, boom }
	got, err = ReadReviews(env, t.Logf)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "reviews.jsonl") || got != nil {
		t.Fatalf("read error: got %d rounds, %v; want nil and error naming reviews.jsonl", len(got), err)
	}
}
