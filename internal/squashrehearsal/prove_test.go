package squashrehearsal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// scratchExec records every statement it receives and answers each with one fixed result.
type scratchExec struct {
	statements []string
	rows       doltsquash.Rows
	err        error
}

func (e *scratchExec) Exec(_ context.Context, statement string) (doltsquash.Rows, error) {
	e.statements = append(e.statements, statement)
	return e.rows, e.err
}

// TestSquashRehearseScratch holds ProveScratch to the proof and its refusals.
func TestSquashRehearseScratch(t *testing.T) {
	t.Parallel()
	const token = "abcdefgh12345678"
	cases := []struct {
		name    string
		rows    doltsquash.Rows
		err     error
		wantErr string
	}{
		{name: "marked", rows: doltsquash.Rows{Columns: []string{"Database"}, Data: [][]string{{"information_schema"}, {"squash_scratch_abcdefgh12345678"}}}},
		{name: "read fails", err: errors.New("dial tcp 127.0.0.1:3308: connection refused"), wantErr: "SHOW DATABASES: dial tcp"},
		{name: "marker missing with a valueless record", rows: doltsquash.Rows{Columns: []string{"Database"}, Data: [][]string{{}, {"information_schema"}}}, wantErr: `no database "squash_scratch_abcdefgh12345678"`},
		{name: "another token's marker", rows: doltsquash.Rows{Columns: []string{"Database"}, Data: [][]string{{"squash_scratch_zzzzzzzz99999999"}}}, wantErr: `no database "squash_scratch_abcdefgh12345678"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &scratchExec{rows: tc.rows, err: tc.err}
			err := ProveScratch(t.Context(), ex, token)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ProveScratch() = %v, want an error containing %q (empty means nil)", err, tc.wantErr)
			}
			if len(ex.statements) != 1 || ex.statements[0] != "SHOW DATABASES" {
				t.Fatalf("server saw statements %q, want exactly [\"SHOW DATABASES\"]", ex.statements)
			}
		})
	}
}
