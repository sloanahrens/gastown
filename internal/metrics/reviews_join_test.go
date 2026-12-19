package metrics

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestJoinReviews(t *testing.T) {
	t.Parallel()
	inHeader, inRows := []string{"bead"}, []Row{{"bead": "gt-two"}, {"bead": "gt-one"}, {"bead": "gt-none"}}
	two := []ReviewRound{{Attempt: 1, Verdict: "request_changes", Score: "0.62", Findings: 3}, {Attempt: 2, Verdict: "approve", Score: "1.00"}}
	reviews := map[string][]ReviewRound{"gt-two": two, "gt-one": two[:1]}
	header, rows := JoinReviews(inHeader, inRows, reviews)
	wantHeader := append([]string{"bead"}, reviewExplainOnly...)
	if !slices.Equal(header, wantHeader) || len(inHeader) != 1 || len(inRows[0]) != 1 {
		t.Fatalf("header %v inputs %v %v; want %v appended and inputs unchanged", header, inHeader, inRows[0], wantHeader)
	}
	want := []Row{
		{"bead": "gt-two", "rev1_verdict": "request_changes", "rev1_score": "0.62", "rev1_findings": "3", "revn_verdict": "approve", "revn_score": "1.00", "revn_findings": "0", "rev_rounds": "2"},
		{"bead": "gt-one", "rev1_verdict": "request_changes", "rev1_score": "0.62", "rev1_findings": "3", "revn_verdict": "request_changes", "revn_score": "0.62", "revn_findings": "3", "rev_rounds": "1"},
		{"bead": "gt-none", "rev1_verdict": "", "rev1_score": "", "rev1_findings": "", "revn_verdict": "", "revn_score": "", "revn_findings": "", "rev_rounds": ""},
	}
	if !slices.EqualFunc(rows, want, maps.Equal) {
		t.Errorf("rows = %v, want %v", rows, want)
	}
	if againHeader, againRows := JoinReviews(header, rows, reviews); !slices.Equal(againHeader, wantHeader) || againRows[0]["rev_rounds"] != "2" {
		t.Errorf("second call header %v row %v, want %v and rev_rounds 2", againHeader, againRows[0], wantHeader)
	}
	for _, name := range reviewExplainOnly {
		if got := joinExplainOnlyColumns(); !slices.Contains(got, name) {
			t.Errorf("joinExplainOnlyColumns() = %v, want %s", got, name)
		}
	}
}

func TestJoinReviewsInRunAnalysis(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "landings", "reviews.jsonl"), `{"bead":"gt-a000","attempt":1,"verdict":"approve","score":0.9,"findings":2}`+"\n")
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	data, err := os.ReadFile(filepath.Join(res.Dir, joinedName))
	if err != nil {
		t.Fatal(err)
	}
	_, rows, err := ReadLandings(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if rows[0]["rev1_verdict"] != "approve" || rows[0]["revn_findings"] != "2" || rows[0]["rev_rounds"] != "1" || rows[1]["rev_rounds"] != "" {
		t.Errorf("gt-a000 = %q / %q / %q, gt-a001 = %q; want approve, 2, 1 and empty", rows[0]["rev1_verdict"], rows[0]["revn_findings"], rows[0]["rev_rounds"], rows[1]["rev_rounds"])
	}
}

func TestJoinReviewsInRunAnalysisReadError(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "landings", "reviews.jsonl", "x"), "")
	env, _ := analysisEnv(t, town, dayDir, nil)
	if _, err := RunAnalysis(context.Background(), env, analysisOptions(town)); err == nil || !strings.Contains(err.Error(), "reviews.jsonl") {
		t.Fatalf("RunAnalysis error = %v, want the reviews.jsonl read error", err)
	}
}

func TestJoinReviewsCountColumns(t *testing.T) {
	t.Parallel()
	first, last := map[string]int{}, map[string]int{}
	for i, suffix := range reviewCountSuffixes {
		first[suffix], last[suffix] = i+1, (i+1)*10
	}
	reviews := map[string][]ReviewRound{"a": {{Attempt: 1, Counts: first}, {Attempt: 2, Counts: last}}, "b": {{Attempt: 1, Counts: first}}, "d": {{Attempt: 1, Counts: map[string]int{}}}}
	_, rows := JoinReviews([]string{"bead"}, []Row{{"bead": "a"}, {"bead": "b"}, {"bead": "c"}, {"bead": "d"}}, reviews)
	cols := joinExplainOnlyColumns()
	for _, suffix := range reviewCountSuffixes {
		for _, prefix := range reviewPrefixes {
			if !slices.Contains(cols, prefix+suffix) {
				t.Errorf("joinExplainOnlyColumns() lacks %s", prefix+suffix)
			}
		}
		got := []string{rows[0]["rev1_"+suffix], rows[0]["revn_"+suffix], rows[1]["rev1_"+suffix], rows[1]["revn_"+suffix], rows[2]["rev1_"+suffix], rows[2]["revn_"+suffix]}
		if want := []string{strconv.Itoa(first[suffix]), strconv.Itoa(last[suffix]), strconv.Itoa(first[suffix]), strconv.Itoa(first[suffix]), "", ""}; !slices.Equal(got, want) {
			t.Errorf("%s cells = %v, want %v", suffix, got, want)
		}
		for _, prefix := range reviewPrefixes {
			if _, present := rows[2][prefix+suffix]; present {
				t.Errorf("row with no rounds carries %s; want the cell absent, written blank", prefix+suffix)
			}
			if got := rows[3][prefix+suffix]; got != "0" {
				t.Errorf("round with no findings: %s = %q, want \"0\"", prefix+suffix, got)
			}
		}
	}
}
