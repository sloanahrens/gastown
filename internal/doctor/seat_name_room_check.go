package doctor

import "fmt"

const seatNameRoomCheckName = "seat-name-room"

// SeatNameRoom is one rig's count of the seat names it can hand out.
type SeatNameRoom struct {
	Rig   string
	Count int
}

func seatNameRoomUnverified(err error) *CheckResult {
	return &CheckResult{Name: seatNameRoomCheckName, Status: StatusWarning, Message: fmt.Sprintf("unverified: %v", err)}
}

// seatNameRoomVerdict errors naming each rig whose room is below the pool total,
// with both numbers; equal or above is OK.
func seatNameRoomVerdict(total int, rooms []SeatNameRoom) *CheckResult {
	var details []string
	for _, r := range rooms {
		if r.Count < total {
			details = append(details, fmt.Sprintf("rig %s: room %d, pool total %d", r.Rig, r.Count, total))
		}
	}
	if len(details) == 0 {
		return &CheckResult{Name: seatNameRoomCheckName, Status: StatusOK, Message: fmt.Sprintf("every rig has room for the pool total of %d seat name(s)", total)}
	}
	return &CheckResult{Name: seatNameRoomCheckName, Status: StatusError,
		Message: fmt.Sprintf("%d rig(s) have fewer seat names than the pool total of %d", len(details), total),
		Details: append(details, "raise namepool.max_before_numbering and provision the names, or lower the pool total")}
}

// SeatNameRoomCheck asks whether every rig has room for the pool total once some
// profile has per-seat Forgejo accounts on.
type SeatNameRoomCheck struct {
	BaseCheck
	perSeat   func() (bool, error)
	poolTotal func() (int, error)
	rooms     func() ([]SeatNameRoom, error)
}

// NewSeatNameRoomCheck creates the check over its per-seat, pool-total and room seams.
func NewSeatNameRoomCheck(perSeat func() (bool, error), poolTotal func() (int, error), rooms func() ([]SeatNameRoom, error)) *SeatNameRoomCheck {
	return &SeatNameRoomCheck{
		BaseCheck: BaseCheck{
			CheckName:        seatNameRoomCheckName,
			CheckDescription: "Report rigs with fewer seat names than the pool can seat, when per-seat accounts are on",
			CheckCategory:    CategoryInfrastructure,
		},
		perSeat: perSeat, poolTotal: poolTotal, rooms: rooms,
	}
}

// Run returns the verdict; a failed read, a pool total of zero or less, or an empty room list is unverified.
func (c *SeatNameRoomCheck) Run(_ *CheckContext) *CheckResult {
	on, err := c.perSeat()
	if err != nil {
		return seatNameRoomUnverified(fmt.Errorf("reading per-seat profiles: %w", err))
	}
	if !on {
		return &CheckResult{Name: seatNameRoomCheckName, Status: StatusSkipped, Message: "no profile has per-seat accounts on, so no rig's seat names were counted"}
	}
	total, err := c.poolTotal()
	if err != nil {
		return seatNameRoomUnverified(fmt.Errorf("reading pool total: %w", err))
	}
	if total <= 0 {
		return seatNameRoomUnverified(fmt.Errorf("pool total is %d", total))
	}
	rooms, err := c.rooms()
	if err != nil {
		return seatNameRoomUnverified(fmt.Errorf("reading rig rooms: %w", err))
	}
	if len(rooms) == 0 {
		return seatNameRoomUnverified(fmt.Errorf("no rig read"))
	}
	return seatNameRoomVerdict(total, rooms)
}
