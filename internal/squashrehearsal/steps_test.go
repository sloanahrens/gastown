package squashrehearsal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseSteps: steps run in order until the first error, and the end record says clean only when every step passed.
func TestSquashRehearseSteps(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, fail, want, wantErr, endErr string }{
		{name: "clean", want: "a,b,c"},
		{name: "step failure stops the rest", fail: "b", want: "a,b", wantErr: "b failed"},
		{name: "end write failure", want: "a,b,c", wantErr: "end write failed", endErr: "end write failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran, end := []string{}, endRecord{}
			write := func(kind string, data any) error {
				if kind == "end" {
					end = data.(endRecord)
					if tc.endErr != "" {
						return errors.New(tc.endErr)
					}
				}
				return nil
			}
			mk := func(name string) Step {
				return Step{Name: name, Do: func(context.Context) (any, error) {
					ran = append(ran, name)
					if name == tc.fail {
						return nil, errors.New(name + " failed")
					}
					return nil, nil
				}}
			}
			err := RunSteps(t.Context(), []Step{mk("a"), mk("b"), mk("c")}, func() time.Time { return time.Time{} }, write)
			if got := strings.Join(ran, ","); got != tc.want {
				t.Fatalf("ran %q, want %q", got, tc.want)
			}
			if end.Clean != (tc.fail == "") || !strings.HasPrefix(end.Error, tc.fail) {
				t.Fatalf("end record = %+v, want clean=%v", end, tc.fail == "")
			}
			if err != nil && (tc.wantErr == "" || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("RunSteps() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}
