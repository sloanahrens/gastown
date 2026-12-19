package metrics

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
		"gt-a": {{Attempt: 1, Verdict: "request_changes", Score: "0.62", Findings: 3}, {Attempt: 2, Verdict: "approve", Score: "1.00", Counts: map[string]int{"sev_other": 1, "class_other": 1}}},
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

func TestReadReviewsFindingTextShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, text string
		counts     map[string]int
		skips      int
	}{
		{"string", `"oops"`, map[string]int{}, 1},
		{"object", `{"severity":"major"}`, map[string]int{}, 1},
		{"array non-object", `[1]`, map[string]int{}, 1},
		{"numeric severity", `[{"severity":3,"class":"design"}]`, map[string]int{}, 1},
		{"null", `null`, map[string]int{}, 1},
		{"empty list", `[]`, map[string]int{}, 0},
		{"neither field", `[{"note":"x"}]`, map[string]int{"sev_other": 1, "class_other": 1}, 0},
		{"null severity", `[{"severity":null,"class":"design"}]`, map[string]int{"sev_other": 1, "class_design": 1}, 0},
		{"null class", `[{"severity":"major","class":null}]`, map[string]int{"sev_major": 1, "class_other": 1}, 0},
		{"omitted class", `[{"severity":"major"}]`, map[string]int{"sev_major": 1, "class_other": 1}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := fmt.Sprintf(`{"bead":"gt-a","attempt":1,"verdict":"approve","score":0.9,"findings":2,"finding_text":%s}`+"\n", tc.text)
			env := Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return []byte(line), nil }}
			var reports []string
			got, err := ReadReviews(env, func(f string, a ...any) { reports = append(reports, fmt.Sprintf(f, a...)) })
			rounds := got["gt-a"]
			if err != nil || len(rounds) != 1 {
				t.Fatalf("ReadReviews = %d rounds, %v; want 1 and no error", len(rounds), err)
			}
			if round := rounds[0]; round.Attempt != 1 || round.Findings != 2 || !maps.Equal(round.Counts, tc.counts) || round.Counts == nil {
				t.Fatalf("round = attempt %d, findings %d, counts %v; want attempt 1, findings 2, counts %v", round.Attempt, round.Findings, round.Counts, tc.counts)
			}
			if tc.skips > 0 {
				if want := fmt.Sprintf("metrics: reviews.jsonl: skipped %d unusable lines", tc.skips); len(reports) != 1 || reports[0] != want {
					t.Fatalf("reports = %q, want %q", reports, want)
				}
			} else if len(reports) != 0 {
				t.Fatalf("reports = %q, want none", reports)
			}
		})
	}
}
