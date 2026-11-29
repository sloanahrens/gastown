package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beadsql"
)

type bdProveRecorder struct {
	out         []byte
	err         error
	env, args   []string
	dir         string
	hasDeadline bool
}

func (r *bdProveRecorder) run(ctx context.Context, env []string, dir string, args ...string) ([]byte, error) {
	r.env, r.dir, r.args = env, dir, slices.Clone(args)
	_, r.hasDeadline = ctx.Deadline()
	return r.out, r.err
}

// TestSquashRehearseBDProve holds Prove to bd reaching the scratch server and to its refusals.
func TestSquashRehearseBDProve(t *testing.T) {
	t.Parallel()
	const token, dir = "abcdefgh12345678", "/scratch/ws"
	env := []string{"BEADS_DOLT_SERVER_HOST=127.0.0.1", "BEADS_DOLT_SERVER_PORT=3308"}
	cases := []struct {
		name, out, wantErr string
		err                error
		unusable           bool
	}{
		{"marker in a row", `{"schema_version":1,"data":[{"Database":"information_schema"},{"Database":"gt","Marker":"` + scratchMarker + token + `"}]}`, "", nil, false},
		{"run error", "", "SHOW DATABASES call failed; bd's output is withheld", errors.New("bd: database not found"), false},
		{"output is not JSON", "bd: database not found", "is not bd's JSON envelope", nil, false},
		{"data is not a row list", `{"schema_version":1,"data":{"Database":"gt"}}`, "is not bd's JSON envelope", nil, false},
		{"no rows", `{"schema_version":1,"data":[]}`, "no SHOW DATABASES row holds", nil, false},
		{"another token's marker", `{"schema_version":1,"data":[{"Database":"squash_scratch_zzzzzzzz99999999"}]}`, "no SHOW DATABASES row holds", nil, false},
		{"unusable query", "", "invalid identifier", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &bdProveRecorder{out: []byte(tc.out), err: tc.err}
			bd := BD{Run: rec.run, Env: env, Dir: dir}
			prove := func(ctx context.Context, tok string) error { return bd.Prove(ctx, tok) }
			if tc.unusable {
				prove = func(ctx context.Context, tok string) error {
					return bd.prove(ctx, beadsql.TableProbe("not a table"), tok)
				}
			}
			err := prove(t.Context(), token)
			if (err == nil) != (tc.wantErr == "") || (err != nil && (!strings.Contains(err.Error(), tc.wantErr) || (tc.err != nil && strings.Contains(err.Error(), tc.err.Error())))) {
				t.Fatalf("prove() = %v, want an error containing %q and no echo of bd's output", err, tc.wantErr)
			}
			wantArgs := []string{"--sandbox", "sql", "SHOW DATABASES", "--json"}
			if tc.unusable != (rec.args == nil) || (!tc.unusable && (!slices.Equal(rec.env, env) || rec.dir != dir || !slices.Equal(rec.args, wantArgs) || !rec.hasDeadline)) {
				t.Fatalf("unusable=%t call env#%d dir %q argv %q deadline=%t, want a call only with a usable query, then env#%d dir %q argv %q and a deadline", tc.unusable, len(rec.env), rec.dir, rec.args, rec.hasDeadline, len(env), dir, wantArgs)
			}
		})
	}
}
