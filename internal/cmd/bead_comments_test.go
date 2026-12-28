package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// failCommentsStore fails every Comments read with err.
type failCommentsStore struct {
	beads.Client
	err error
}

func (s failCommentsStore) Comments(string) ([]beads.Comment, error) { return nil, s.err }

func TestBeadComments(t *testing.T) {
	t.Parallel()
	boom := errors.New("the store did not answer")
	rows := []struct {
		name      string
		json      bool
		unknownID bool
		comments  [][2]string
		fail      string // "comments" or "show": the read that errors
		wantErr   error
	}{
		{"text form", false, false, [][2]string{{"alice", "first"}, {"bob", "second\nline two"}}, "", nil},
		{"--json array", true, false, [][2]string{{"alice", "first"}, {"bob", "second\nline two"}}, "", nil},
		{"empty bead", false, false, nil, "", nil},
		{"empty bead with --json", true, false, nil, "", nil},
		{"unknown id", false, true, nil, "", beads.ErrNotFound},
		{"comments read fails", false, false, nil, "comments", boom},
		{"show read fails", false, false, nil, "show", boom},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := beadsfake.New()
			id := "gt-missing"
			if !row.unknownID {
				id = mustCreateBead(t, fake, beads.CreateOptions{Title: "commented"}).ID
				for _, c := range row.comments {
					if err := fake.AddCommentAs(id, c[0], c[1]); err != nil {
						t.Fatal(err)
					}
				}
			}
			var out bytes.Buffer
			v := &beadVerbs{client: fake, out: &out}
			if row.fail == "comments" {
				v.client = failCommentsStore{Client: fake, err: boom}
			}
			if row.fail == "show" {
				fake.FailWith("show", boom)
			}
			err := v.comments(id, row.json)
			if row.wantErr != nil {
				if !errors.Is(err, row.wantErr) || out.Len() != 0 {
					t.Fatalf("out %q err %v, want %v and no output", out.String(), err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stored, err := fake.Comments(id)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case row.json:
				var got []beads.Comment
				if err := json.Unmarshal(out.Bytes(), &got); err != nil {
					t.Fatalf("output %q: %v", out.String(), err)
				}
				if len(stored) == 0 {
					stored = []beads.Comment{}
				}
				if !reflect.DeepEqual(got, stored) {
					t.Errorf("decoded = %+v, want %+v", got, stored)
				}
			case len(row.comments) == 0:
				if want := "no comments on " + id + "\n"; out.String() != want {
					t.Errorf("out = %q, want %q", out.String(), want)
				}
			default:
				want := stored[0].Author + " at " + stored[0].CreatedAt + "\n" + stored[0].Text + "\n\n" +
					stored[1].Author + " at " + stored[1].CreatedAt + "\n" + stored[1].Text + "\n"
				if out.String() != want {
					t.Errorf("out = %q, want %q", out.String(), want)
				}
			}
		})
	}
}
