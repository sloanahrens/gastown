package daemon

import (
	"errors"
	"log"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

// TestYoungSeatEnded pins the answer for a young seat: a set ended marker is the
// only true, and a marker the gateway cannot answer is false, logged naming the
// record.
func TestYoungSeatEnded(t *testing.T) {
	t.Parallel()
	rec := session.SandboxRecord{Session: "gt-seat", Rig: "gastown", Polecat: "nux", Gateway: "gw-a"}
	tests := []struct {
		name    string
		marker  func(gateway, name string) (bool, error)
		want    bool
		wantLog bool
	}{
		{"a set marker answers true", func(string, string) (bool, error) { return true, nil }, true, false},
		{"an unset marker answers false", func(string, string) (bool, error) { return false, nil }, false, false},
		// The marker reports set alongside its error, so a reader that ignores the error fails this row.
		{"a marker error answers false and logs the record", func(string, string) (bool, error) {
			return true, errors.New("gateway did not answer")
		}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs strings.Builder
			var asked []string
			h := &patrolScanHost{
				d: &Daemon{logger: log.New(&logs, "", 0)},
				sandboxEndedMarker: func(gateway, name string) (bool, error) {
					asked = append(asked, gateway+"|"+name)
					return tt.marker(gateway, name)
				},
			}
			got := h.youngSeatEnded(rec.Session, rec)
			if got != tt.want {
				t.Errorf("youngSeatEnded() = %v, want %v", got, tt.want)
			}
			if want := []string{"gw-a|gt-seat"}; !reflect.DeepEqual(asked, want) {
				t.Errorf("gateway asked %v, want %v", asked, want)
			}
			logged := logs.String()
			if tt.wantLog {
				if strings.Count(logged, "\n") != 1 || !strings.Contains(logged, rec.Session) {
					t.Errorf("log %q is not one line naming the record %q", logged, rec.Session)
				}
			} else if logged != "" {
				t.Errorf("a non-error answer logged %q, want nothing", logged)
			}
		})
	}
}
