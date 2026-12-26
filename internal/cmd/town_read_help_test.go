package cmd

import (
	"strings"
	"testing"
)

func TestTownReadHelpLogStemAndHead(t *testing.T) {
	t.Parallel()
	long := townReadCmd.Long
	const sentence = "<log-stem> is the gate log's file name without .log, as a rejection note's \"Gate log:\" path ends, and <sha> is the reviewed head, 12 or 40 characters."
	if !strings.Contains(long, "gate-log <rig> <log-stem>") || !strings.Contains(long, sentence) {
		t.Errorf("long help lacks the log-stem placeholder or the sentence:\n%s", long)
	}
}

func TestTownReadHelpBirdReport(t *testing.T) {
	t.Parallel()
	if !strings.Contains(townReadCmd.Long, "\nbird-report <bird>") {
		t.Errorf("long help lacks the bird-report placeholder line:\n%s", townReadCmd.Long)
	}
}
