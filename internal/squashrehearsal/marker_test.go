package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// markerExec records each statement and fails a scripted one or a done context.
type markerExec struct {
	sent []string
	fail map[string]error
}

func (f *markerExec) Exec(ctx context.Context, statement string) (doltsquash.Rows, error) {
	f.sent = append(f.sent, statement)
	if err := ctx.Err(); err != nil {
		return doltsquash.Rows{}, err
	}
	return doltsquash.Rows{}, f.fail[statement]
}

const holdStatement = "CREATE DATABASE " + lockDatabase
const dropStatement = "DROP DATABASE " + lockDatabase

func TestSquashRehearseMarker(t *testing.T) {
	t.Parallel()
	refused := errors.New("server said no")
	cases := []struct {
		name, holdErr, releaseErr string
		cancel                    bool
		want                      []string
	}{
		{"hold and release", "", "", false, []string{holdStatement, dropStatement}},
		{"failed hold sends nothing", "another run holds it", "", false, []string{holdStatement}},
		{"failed release", "", "dropping it", false, []string{holdStatement, dropStatement}},
		{"release after cancel", "", "", true, []string{holdStatement, dropStatement}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &markerExec{fail: map[string]error{}}
			if tc.holdErr != "" {
				f.fail[holdStatement] = refused
			}
			if tc.releaseErr != "" {
				f.fail[dropStatement] = refused
			}
			var m doltsquash.Marker = &ServerMarker{Ctx: ctx, Exec: f}
			if err := m.Hold(); (err == nil) != (tc.holdErr == "") || err != nil && !strings.Contains(err.Error(), tc.holdErr) {
				t.Fatalf("Hold = %v, want error containing %q", err, tc.holdErr)
			}
			if tc.cancel {
				cancel()
			}
			if err := m.Release(); (err == nil) != (tc.releaseErr == "") || err != nil && !strings.Contains(err.Error(), tc.releaseErr) {
				t.Fatalf("Release = %v, want error containing %q", err, tc.releaseErr)
			}
			if !slices.Equal(f.sent, tc.want) {
				t.Errorf("statements = %q, want %q", f.sent, tc.want)
			}
		})
	}
}
