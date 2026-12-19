package metrics

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

func TestJoinReviews(t *testing.T) {
	t.Parallel()
	inHeader, inRows := []string{"bead"}, []Row{{"bead": "gt-two"}, {"bead": "gt-one"}, {"bead": "gt-none"}}
	firstCounts := map[string]int{"sev_info": 1, "sev_minor": 2, "sev_major": 3, "sev_critical": 15, "class_process": 1, "class_missing_test": 2, "class_comment": 3, "class_" + land.FindingClassBehaviour: 4, "class_test_style": 5, "class_design": 6}
	two := []ReviewRound{{Attempt: 1, Verdict: "request_changes", Score: "0.62", Findings: 21, Counts: firstCounts}, {Attempt: 2, Verdict: "approve", Score: "1.00", Counts: map[string]int{}}}
	reviews := map[string][]ReviewRound{"gt-two": two, "gt-one": two[:1]}
	header, rows := JoinReviews(inHeader, inRows, reviews)
	wantHeader := append([]string{"bead"}, reviewExplainOnly...)
	if !slices.Equal(header, wantHeader) || len(inHeader) != 1 || len(inRows[0]) != 1 {
		t.Fatalf("header %v inputs %v %v; want %v appended and inputs unchanged", header, inHeader, inRows[0], wantHeader)
	}
	want := []Row{
		{"bead": "gt-two", "rev1_verdict": "request_changes", "rev1_score": "0.62", "rev1_findings": "21", "revn_verdict": "approve", "revn_score": "1.00", "revn_findings": "0", "rev_rounds": "2", "rev1_sev_info": "1", "rev1_sev_minor": "2", "rev1_sev_major": "3", "rev1_sev_critical": "15", "rev1_class_process": "1", "rev1_class_missing_test": "2", "rev1_class_comment": "3", "rev1_class_" + land.FindingClassBehaviour: "4", "rev1_class_test_style": "5", "rev1_class_design": "6", "revn_sev_info": "0", "revn_sev_minor": "0", "revn_sev_major": "0", "revn_sev_critical": "0", "revn_class_process": "0", "revn_class_missing_test": "0", "revn_class_comment": "0", "revn_class_" + land.FindingClassBehaviour: "0", "revn_class_test_style": "0", "revn_class_design": "0"},
		{"bead": "gt-one", "rev1_verdict": "request_changes", "rev1_score": "0.62", "rev1_findings": "21", "revn_verdict": "request_changes", "revn_score": "0.62", "revn_findings": "21", "rev_rounds": "1", "rev1_sev_info": "1", "rev1_sev_minor": "2", "rev1_sev_major": "3", "rev1_sev_critical": "15", "rev1_class_process": "1", "rev1_class_missing_test": "2", "rev1_class_comment": "3", "rev1_class_" + land.FindingClassBehaviour: "4", "rev1_class_test_style": "5", "rev1_class_design": "6", "revn_sev_info": "1", "revn_sev_minor": "2", "revn_sev_major": "3", "revn_sev_critical": "15", "revn_class_process": "1", "revn_class_missing_test": "2", "revn_class_comment": "3", "revn_class_" + land.FindingClassBehaviour: "4", "revn_class_test_style": "5", "revn_class_design": "6"},
		{"bead": "gt-none", "rev1_verdict": "", "rev1_score": "", "rev1_findings": "", "revn_verdict": "", "revn_score": "", "revn_findings": "", "rev_rounds": "", "rev1_sev_info": "", "rev1_sev_minor": "", "rev1_sev_major": "", "rev1_sev_critical": "", "rev1_class_process": "", "rev1_class_missing_test": "", "rev1_class_comment": "", "rev1_class_" + land.FindingClassBehaviour: "", "rev1_class_test_style": "", "rev1_class_design": "", "revn_sev_info": "", "revn_sev_minor": "", "revn_sev_major": "", "revn_sev_critical": "", "revn_class_process": "", "revn_class_missing_test": "", "revn_class_comment": "", "revn_class_" + land.FindingClassBehaviour: "", "revn_class_test_style": "", "revn_class_design": ""},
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
	suffixes := []string{"sev_info", "sev_minor", "sev_major", "sev_critical", "class_process", "class_missing_test", "class_comment", "class_" + land.FindingClassBehaviour, "class_test_style", "class_design"}
	for _, prefix := range []string{"rev1_", "revn_"} {
		for _, suffix := range suffixes {
			if !slices.Contains(joinExplainOnlyColumns(), prefix+suffix) {
				t.Errorf("joinExplainOnlyColumns() = %v, want %s", joinExplainOnlyColumns(), prefix+suffix)
			}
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
