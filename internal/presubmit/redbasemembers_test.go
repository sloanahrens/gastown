package presubmit

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

type membersGit struct {
	mergeBase, log   string
	mergeErr, logErr error
	calls            [][]string
}

func (g *membersGit) run(args []string) ([]byte, error) {
	g.calls = append(g.calls, args)
	if args[0] == "merge-base" {
		return []byte(g.mergeBase + "\n"), g.mergeErr
	}
	return []byte(g.log), g.logErr
}
func TestRedBaseMembers(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name, base string
		git        membersGit
		want       []string
		wantErr    string
	}{
		{"oldest first", "main", membersGit{mergeBase: "mb", log: "a\tland: one\nb\tfix\n\nc\tland: two\n"}, []string{"a", "c"}, ""},
		{"no landing merges", "main", membersGit{mergeBase: "mb", log: "a\tfix\nb\trevert: land: x\n"}, nil, ""},
		{"empty base", "", membersGit{}, nil, "empty base"},
		{"merge-base error", "main", membersGit{mergeErr: boom}, nil, "boom"},
		{"log error", "main", membersGit{mergeBase: "mb", logErr: boom}, nil, "boom"},
		{"unreadable line", "main", membersGit{mergeBase: "mb", log: "no-tab\n"}, nil, "unreadable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := tt.git
			got, err := RedBaseMembers(g.run, tt.base)
			if (tt.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if tt.wantErr == "" && !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			if tt.wantErr == "" && (!slices.Contains(g.calls[len(g.calls)-1], "--first-parent") || !slices.Contains(g.calls[len(g.calls)-1], "--reverse")) {
				t.Errorf("log args = %v", g.calls[len(g.calls)-1])
			}
		})
	}
}
func TestRedBaseEachMember(t *testing.T) {
	t.Parallel()
	const m1, m2 = "aaaa0000aaaa0000", "bbbb1111bbbb1111"
	boom := errors.New("boom")
	tests := []struct {
		name, atFail, rmErr, checkErr, fail string
		badOut, wantOK                      bool
		wantErr, checked, removed           string
	}{
		{"both pass", "", "", "", "", false, true, "", "12", "12"},
		{"one fails", "", "", "", "2", false, false, "", "12", "12"},
		{"check and remove error", "", "1", "1", "", false, false, "removing the worktree", "12", "12"},
		{"at error", "2", "", "", "", false, false, "boom", "1", "1"},
		{"write error", "", "", "", "", true, false, "boom", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			out := io.Writer(&buf)
			wantOut := "redbase: landing aaaa0000:\nredbase: landing bbbb1111:\n"
			if tt.badOut {
				out, wantOut = &failNth{n: 1, err: boom}, ""
			}
			var checked, removed string
			kind := func(c string) string { return map[bool]string{true: "1", false: "2"}[c == m1] }
			at := func(commit string) (string, func() error, error) {
				rm := func() error {
					removed += kind(commit)
					if tt.rmErr == kind(commit) {
						return boom
					}
					return nil
				}
				if tt.atFail == kind(commit) {
					return "", nil, boom
				}
				return "dir-" + commit, rm, nil
			}
			check := func(dir, base string) (bool, error) {
				commit, ok := strings.CutSuffix(base, "^1")
				if !ok || dir != "dir-"+commit {
					t.Errorf("check(%q, %q), want dir-<commit> and commit^1", dir, base)
				}
				checked += kind(commit)
				if tt.checkErr == kind(commit) {
					return false, boom
				}
				return tt.fail != kind(commit), nil
			}
			ok, err := RedBaseEachMember([]string{m1, m2}, at, check, out)
			if ok != tt.wantOK || (tt.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tt.wantErr) || checked != tt.checked || removed != tt.removed || buf.String() != wantOut {
				t.Errorf("ok %v, error %v, checked %q, removed %q, out %q; want %v, %q, %q, %q, %q", ok, err, checked, removed, buf.String(), tt.wantOK, tt.wantErr, tt.checked, tt.removed, wantOut)
			}
		})
	}
}
