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
	body := `{"bead":"gt-a","attempt":2,"verdict":"approve","score":1.00,"findings":0,"finding_text":[{"claim":"secret"}]}
{"bead":"gt-a","attempt":1,"verdict":"request_changes","score":0.62,"findings":3,"head":"deadbeef"}
{"bead":"gt-b","attempt":1,"verdict":"approve","score":0.90,"findings":1}
{"followup_queue":{"bead":"gt-a"}}
not json
[1]
{"attempt":1,"verdict":"approve","score":0.5}
{"bead":"gt-c","attempt":1,"verdict":"approve","score":"0.5"}
{"bead":"gt-c","attempt":1,"verdict":"approve","score":{"x":1}}
{"bead":"gt-c","attempt":1,"verdict":"looks good","score":0.5}`
	env := Env{Town: "/town", ReadFile: func(p string) ([]byte, error) {
		if p == "/town/.runtime/landings/reviews.jsonl" {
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
	if len(reports) != 1 || reports[0] != "metrics: reviews.jsonl: skipped 7 unusable lines" {
		t.Fatalf("reports = %q, want one exact skip-count report", reports)
	}
	for _, text := range []string{"secret", "finding_text", "deadbeef", "looks good"} {
		if strings.Contains(fmt.Sprintf("%#v", got), text) {
			t.Fatalf("result keeps text %q: %#v", text, got)
		}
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
