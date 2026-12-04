package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestRefuseBeadAccessChange: only an unpinned seat with cap above 0 on a changed
// profile refuses; every other row returns nil.
func TestRefuseBeadAccessChange(t *testing.T) {
	t.Parallel()
	access := func(value string) map[string]string { return map[string]string{"sbx-haiku": value} }
	haiku := config.Seat{Agent: "haiku", Cap: 2, Sandbox: "sbx-haiku"}
	refused := `sandbox profile "sbx-haiku": bead_access changes from "dolt" to "files" while seat "haiku" takes ordinary beads on it; set the seat's cap to 0 or make it pinned_only first`
	refusedToDolt := `sandbox profile "sbx-haiku": bead_access changes from "files" to "dolt" while seat "haiku" takes ordinary beads on it; set the seat's cap to 0 or make it pinned_only first`
	tests := []struct {
		name      string
		oldAccess map[string]string
		newAccess map[string]string
		seats     []config.Seat
		wantErr   string
	}{
		{"no change", access("files"), access("files"), []config.Seat{haiku}, ""},
		{"unpinned live seat refused", access("dolt"), access("files"), []config.Seat{haiku}, refused},
		{"pinned seat", access("dolt"), access("files"), []config.Seat{{Agent: "haiku", Cap: 2, Sandbox: "sbx-haiku", PinnedOnly: true}}, ""},
		{"cap 0 seat", access("dolt"), access("files"), []config.Seat{{Agent: "haiku", Sandbox: "sbx-haiku"}}, ""},
		{"seat on another profile", access("dolt"), access("files"), []config.Seat{{Agent: "haiku", Cap: 2, Sandbox: "sbx-other"}}, ""},
		{"profile in old map only", access("dolt"), map[string]string{}, []config.Seat{haiku}, ""},
		{"profile in new map only", map[string]string{}, access("files"), []config.Seat{haiku}, ""},
		{"first offending seat by sorted agent", access("dolt"), access("files"),
			[]config.Seat{{Agent: "zeta", Cap: 1, Sandbox: "sbx-haiku"}, {Agent: "alpha", Cap: 1, Sandbox: "sbx-haiku"}},
			`sandbox profile "sbx-haiku": bead_access changes from "dolt" to "files" while seat "alpha" takes ordinary beads on it; set the seat's cap to 0 or make it pinned_only first`},
		{"empty reads as files, to dolt", access(""), access("dolt"), []config.Seat{haiku}, refusedToDolt},
		{"empty reads as files, to files", access(""), access("files"), []config.Seat{haiku}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ""
			if err := refuseBeadAccessChange(tc.oldAccess, tc.newAccess, tc.seats); err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Fatalf("refuseBeadAccessChange() error = %q, want %q", got, tc.wantErr)
			}
		})
	}
}
