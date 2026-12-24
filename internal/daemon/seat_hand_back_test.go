package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestHandBackRecord (gt-txmk1c): first, same and later submissions are told
// apart after a reload; a failed read, parse or write is returned, never read as
// first; the notice logs one line, comments, and returns a failed comment.
func TestHandBackRecord(t *testing.T) {
	t.Parallel()
	boxes := []string{"- [ ] the gate is green"}
	at := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)

	t.Run("first, same and later submissions are told apart after a reload", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "hand-back.json")
		kind, err := newHandBackRecord(path).classify("gt-1", boxes, "abc", at)
		require.NoError(t, err)
		require.Equal(t, handBackFirst, kind)
		require.NoError(t, newHandBackRecord(path).record("gt-1", boxes, "abc", at))

		reloaded := newHandBackRecord(path)
		for _, tc := range []struct {
			name  string
			boxes []string
			head  string
			at    time.Time
			want  handBackKind
		}{
			{"same submission again", boxes, "abc", at, handBackSameSubmission},
			{"later head", boxes, "def", at, handBackLaterSubmission},
			{"later submitted_at", boxes, "abc", at.Add(time.Minute), handBackLaterSubmission},
			{"other box list is first", []string{"- [ ] other"}, "abc", at, handBackFirst},
		} {
			kind, err := reloaded.classify("gt-1", tc.boxes, tc.head, tc.at)
			require.NoError(t, err, tc.name)
			require.Equal(t, tc.want, kind, tc.name)
		}
	})

	for _, tc := range []struct {
		name, body string
		dir        bool
	}{
		{"unreadable record", "", true},
		{"record does not parse", "not json", false},
		{"record holds no object", "null", false},
	} {
		t.Run("a failed read is returned: "+tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "hand-back.json")
			if tc.dir {
				require.NoError(t, os.Mkdir(path, 0o700))
			} else {
				require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			}
			_, err := newHandBackRecord(path).classify("gt-1", boxes, "abc", at)
			require.Error(t, err)
			require.Error(t, newHandBackRecord(path).record("gt-1", boxes, "abc", at))
		})
	}

	t.Run("a failed write is returned", func(t *testing.T) {
		t.Parallel()
		rec := newHandBackRecord(filepath.Join(t.TempDir(), "hand-back.json"))
		rec.write = func(string, any) error { return errors.New("disk full") }
		require.ErrorContains(t, rec.record("gt-1", boxes, "abc", at), "disk full")
	})

	t.Run("the notice logs one line and comments on the bead", func(t *testing.T) {
		t.Parallel()
		var logged bytes.Buffer
		var bead, text string
		comment := func(b, s string) error { bead, text = b, s; return nil }
		require.NoError(t, handBackNotice(log.New(&logged, "", 0), comment, "gt-1", boxes))
		require.Equal(t, 1, strings.Count(logged.String(), "\n"))
		require.Equal(t, "gt-1", bead)
		require.Contains(t, text, "handed this bead back")
		require.Contains(t, text, boxes[0])
	})

	t.Run("a failed comment is returned", func(t *testing.T) {
		t.Parallel()
		commentErr := errors.New("bd comments add: database locked")
		err := handBackNotice(log.New(&bytes.Buffer{}, "", 0), func(string, string) error { return commentErr }, "gt-1", boxes)
		require.ErrorIs(t, err, commentErr)
	})
}
