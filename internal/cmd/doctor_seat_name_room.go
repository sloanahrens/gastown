package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doctor"
)

// seatNameRoomRooms counts each registered rig's seat names; any failure returns no rooms.
func seatNameRoomRooms(root string) ([]doctor.SeatNameRoom, error) {
	rigNames, err := knownRigNames(root)
	if err != nil {
		return nil, err
	}
	rooms := make([]doctor.SeatNameRoom, 0, len(rigNames))
	for _, rig := range rigNames {
		names, err := rigSeatNames(root, rig, nil)
		if err != nil {
			return nil, fmt.Errorf("rig %s: counting seat names: %w", rig, err)
		}
		rooms = append(rooms, doctor.SeatNameRoom{Rig: rig, Count: len(names)})
	}
	return rooms, nil
}

// seatNameRoomPerSeat reports whether any sandbox profile in the town settings
// at root asks for a seat of its own. A settings file that does not load, or is
// missing, is an error.
func seatNameRoomPerSeat(root string) (bool, error) {
	profiles, err := seatProviderProfiles[seatProviderRow](config.TownSettingsPath(root))()
	if err != nil {
		return false, err
	}
	for _, p := range profiles {
		if p.PerSeat {
			return true, nil
		}
	}
	return false, nil
}

// newSeatNameRoomCheck wires the seat-name-room check to the town the process
// runs in: whether any profile asks for per-seat accounts, the pool total, and
// each registered rig's seat-name room.
func newSeatNameRoomCheck(findTown func() (string, error)) *doctor.SeatNameRoomCheck {
	return doctor.NewSeatNameRoomCheck(
		townSeam(findTown, seatNameRoomPerSeat),
		townSeam(findTown, seatNameRoomPoolTotal),
		townSeam(findTown, seatNameRoomRooms),
	)
}

// seatNameRoomPoolTotal is how many seats the pool can run: the town's max_total
// when it sets one above zero, else the seat caps summed. A sum of 0 is returned
// as 0 with no error; the caller reports that as unverified.
func seatNameRoomPoolTotal(root string) (int, error) {
	path := config.TownSettingsPath(root)
	ts, err := config.LoadTownSettings(path)
	if err != nil {
		return 0, err
	}
	if ts == nil {
		return 0, fmt.Errorf("no town settings at %s", path)
	}
	if total := ts.PolecatPool.GetMaxTotal(); total > 0 {
		return total, nil
	}
	seats, err := config.Seats(ts, nil)
	if err != nil {
		return 0, err
	}
	sum := 0
	for _, s := range seats {
		sum += s.Cap
	}
	return sum, nil
}
