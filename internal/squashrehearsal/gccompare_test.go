package squashrehearsal

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

func TestSquashRehearseGCCompare(t *testing.T) {
	t.Parallel()
	a := doltsquash.TableState{Table: "a", Rows: 1, Hash: "ha"}
	b := doltsquash.TableState{Table: "b", Rows: 2, Hash: "hb"}
	pre := doltsquash.Before{Tip: "t", Tables: []doltsquash.TableState{a, b}}
	at := func(tip string, tables ...doltsquash.TableState) doltsquash.Before {
		return doltsquash.Before{Tip: tip, Tables: tables}
	}
	cases := []struct {
		name     string
		post     doltsquash.Before
		compared bool
		want     string
	}{
		{"equal", pre, true, ""},
		{"changed hash", at("t", doltsquash.TableState{Table: "a", Rows: 1, Hash: "hx"}, b), true, `table "a"`},
		{"changed rows", at("t", doltsquash.TableState{Table: "a", Rows: 9, Hash: "ha"}, b), true, `table "a"`},
		{"missing", at("t", b), true, `table "a"`},
		{"new", at("t", a, b, doltsquash.TableState{Table: "c", Rows: 3, Hash: "hc"}), true, `table "c"`},
		{"moved tip", at("t1", a, b), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			compared, err := CompareAfterGC(pre, tc.post)
			if compared != tc.compared || (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CompareAfterGC() = %v, %v; want compared %v, error holding %q", compared, err, tc.compared, tc.want)
			}
		})
	}
}
