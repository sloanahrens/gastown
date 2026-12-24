package cmd

import "testing"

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
