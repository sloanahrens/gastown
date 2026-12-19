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
	// The landed rows gain the new Counts field only; their values are unchanged.
	want := map[string][]ReviewRound{
		"gt-a": {{Attempt: 1, Verdict: "request_changes", Score: "0.62", Findings: 3, Counts: map[string]int{}}, {Attempt: 2, Verdict: "approve", Score: "1.00", Counts: map[string]int{"sev_other": 1, "class_other": 1}}},
		"gt-b": {{Attempt: 1, Verdict: "approve", Score: "0.90", Findings: 1, Counts: map[string]int{}}},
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

func TestReadReviewsMalformedFindingText(t *testing.T) {
	t.Parallel()
	cases := []string{`"oops"`, `{"severity":"major"}`, `[1]`, `[null]`, `[{"severity":3,"class":"design"}]`, `[{"severity":null,"class":"design"}]`, `[{"severity":"major","class":false}]`, `null`, `[{"severity":"major","class":"design"},{"severity":3,"class":"design"}]`}
	var body strings.Builder
	for i, value := range cases {
		fmt.Fprintf(&body, `{"bead":"gt-a","attempt":%d,"verdict":"approve","score":0.9,"findings":2,"finding_text":%s}`+"\n", i+1, value)
	}
	env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return []byte(body.String()), nil }}
	var reports []string
	got, err := ReadReviews(env, func(f string, a ...any) { reports = append(reports, fmt.Sprintf(f, a...)) })
	rounds := got["gt-a"]
	if err != nil || len(rounds) != len(cases) {
		t.Fatalf("ReadReviews = %d rounds, %v; want %d and no error", len(rounds), err, len(cases))
	}
	for i, round := range rounds {
		for _, key := range append([]string{"sev_other", "class_other"}, reviewCountSuffixes...) {
			if round.Attempt != i+1 || round.Findings != 2 || round.Counts[key] != 0 {
				t.Errorf("round %d = attempt %d, findings %d, %s = %d; want attempt %d, findings 2, count 0", i, round.Attempt, round.Findings, key, round.Counts[key], i+1)
			}
		}
	}
	if want := "metrics: reviews.jsonl: skipped 9 unusable lines"; len(reports) != 1 || reports[0] != want {
		t.Fatalf("reports = %q, want %q", reports, want)
	}
}
