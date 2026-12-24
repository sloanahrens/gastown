package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doctor"
)

// TestDoctorRegistersSeatNameRoom drives the registered check over a temporary
// town with per-seat accounts on and one short rig: the default doctor set
// includes seat-name-room, and the registered check errors naming that rig.
//
//testpolicy:allow parallel — the cwd is the input under test: the registered check resolves its town from the working directory
func TestDoctorRegistersSeatNameRoom(t *testing.T) {
	var check *doctor.SeatNameRoomCheck
	for _, c := range newDoctorForCommand("").Checks() {
		if sc, ok := c.(*doctor.SeatNameRoomCheck); ok {
			check = sc
		}
	}
	if check == nil {
		t.Fatal("the seat-name-room check is not in the default doctor set")
	}
	town := townSeatNamesTown(t,
		`{"version":1,"rigs":{"alpha":{"git_url":"https://example.invalid/alpha.git"}}}`,
		`{"type":"town-settings","version":1,"sandboxes":{"polecat-on":{"gateway":"gw-on","forgejo_per_seat":true}},"polecat_pool":{"max_total":5}}`)
	writeTownRoot(t, town)
	//testpolicy:allow no-chdir — the registered check resolves its town from the working directory
	t.Chdir(town)
	r := check.Run(&doctor.CheckContext{TownRoot: town})
	if r.Status != doctor.StatusError {
		t.Fatalf("status = %v (%s), want Error from the registered check", r.Status, r.Message)
	}
	if !strings.Contains(strings.Join(r.Details, "\n"), "rig alpha") {
		t.Errorf("details %q must name the short rig alpha", r.Details)
	}
}

// TestSeatNameRoomUnverifiedWhenTownNotFound: a town that cannot be resolved is
// the seam's error, which the check reports as unverified, never ok.
func TestSeatNameRoomUnverifiedWhenTownNotFound(t *testing.T) {
	t.Parallel()
	findTown := func() (string, error) { return "", errors.New("no town") }
	if r := newSeatNameRoomCheck(findTown).Run(&doctor.CheckContext{}); r.Status != doctor.StatusWarning || !strings.Contains(r.Message, "unverified") {
		t.Errorf("failed town resolution: %v (%s), want unverified", r.Status, r.Message)
	}
}

func TestSeatNameRoomRooms(t *testing.T) {
	t.Parallel()
	const registry = `{"version":1,"rigs":{"alpha":{"git_url":"https://example.invalid/alpha.git"},"beta":{"git_url":"https://example.invalid/beta.git"}}}`
	for _, tt := range []struct {
		name     string
		registry string
		broken   string // a rig whose config.json is overwritten with unreadable JSON
		want     []doctor.SeatNameRoom
		wantErr  string
	}{
		{"each rig's room", registry, "", []doctor.SeatNameRoom{{Rig: "alpha", Count: 2}, {Rig: "beta", Count: 1}}, ""},
		{"no rigs is an empty list", `{"version":1,"rigs":{}}`, "", []doctor.SeatNameRoom{}, ""},
		{"a registry that does not load is an error", `{"version":1,`, "", nil, "loading the rig registry"},
		{"a rig whose names cannot be read is an error naming it", registry, "beta", nil, "rig beta"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := townSeatNamesTown(t, tt.registry, "")
			if tt.broken != "" {
				if err := os.WriteFile(filepath.Join(town, tt.broken, "config.json"), []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := seatNameRoomRooms(town)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || got != nil {
					t.Errorf("rooms = %v, error %v; want no rooms and an error containing %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("rooms = %v, error %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestSeatNameRoomPerSeat(t *testing.T) {
	t.Parallel()
	const onAndOff = `{"type":"town-settings","version":1,"sandboxes":{` +
		`"polecat-off":{"gateway":"gw-off"},` +
		`"polecat-on":{"gateway":"gw-on","forgejo_per_seat":true}}}`
	const allOff = `{"type":"town-settings","version":1,"sandboxes":{"polecat-off":{"gateway":"gw-off"}}}`
	for _, tt := range []struct {
		name     string
		settings string
		want     bool
		wantErr  bool
	}{
		{"one profile on", onAndOff, true, false},
		{"all profiles off", allOff, false, false},
		{"a settings file that does not load", `{"sandboxes":`, false, true},
		{"a missing settings file", "", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatNameRoomPerSeat(poolTestTown(t, tt.settings, ""))
			if (err != nil) != tt.wantErr {
				t.Fatalf("per-seat error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("per-seat = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSeatNameRoomPoolTotal(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		settings string
		want     int
		wantErr  bool
	}{
		{"max_total set", `{"type":"town-settings","version":1,"polecat_pool":{"max_total":5,"seats":{"claude":{"cap":2}}}}`, 5, false},
		{"max_total unset with seat caps summed", `{"type":"town-settings","version":1,"polecat_pool":{"seats":{"claude":{"cap":2},"codex":{"cap":3}}}}`, 5, false},
		{"neither max_total nor seats", `{"type":"town-settings","version":1}`, 0, false},
		{"a missing settings file", "", 0, true},
		{"a settings file that does not load", `{"polecat_pool":`, 0, true},
		{"seats that do not validate", `{"type":"town-settings","version":1,"polecat_pool":{"seats":{"claude":{"cap":1,"backend":"openshell","sandbox":"nope"}}}}`, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := seatNameRoomPoolTotal(poolTestTown(t, tt.settings, ""))
			if (err != nil) != tt.wantErr {
				t.Fatalf("pool total error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("pool total = %d, want %d", got, tt.want)
			}
		})
	}
}
