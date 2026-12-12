package seatcheck

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rehearsal"
)

func TestBuild(t *testing.T) {
	t.Parallel()
	switchAt := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	before := switchAt.Add(-time.Hour)
	after := switchAt.Add(time.Hour)
	ready := func(gate Gate) Event { return Event{Kind: "ready", Gate: gate} }
	gatePass := Gate{Present: true, Verdict: rehearsal.GatePass}
	gateRejection := func(stage string) Event {
		return Event{Kind: "reject", Attempt: 1, Class: string(land.RejectGate), Stage: stage}
	}
	review := Event{Kind: "reject", Attempt: 1, Class: string(land.RejectReview)}
	tests := []struct {
		name  string
		beads []BeadFacts
		want  []Row
	}{
		{"all unchecked before the switch", []BeadFacts{
			{ID: "a", Events: []Event{ready(Gate{}), review}, Landed: before},
			{ID: "b", Events: []Event{ready(Gate{}), ready(Gate{})}, Landed: before},
		}, []Row{
			{Period: "before", Arm: "unchecked", Beads: 2, Submissions: 3, SubmissionsPerBead: 1.5, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
		}},
		{"a checked bead after with lint and test rejections before its green submission", []BeadFacts{
			{ID: "c", Events: []Event{gateRejection("lint"), gateRejection("test"), ready(gatePass)}, Landed: after},
		}, []Row{
			{Period: "after", Arm: "checked", Beads: 1, Submissions: 1, SubmissionsPerBead: 1, GateRejections: map[string]int{"lint": 1, "test": 1}, GateRejectionsPerBead: map[string]float64{"lint": 1, "test": 1}},
		}},
		{"both arms after, a bead landed at the switch counts as after", []BeadFacts{
			{ID: "d", Events: []Event{ready(gatePass)}, Landed: after},
			{ID: "e", Events: []Event{ready(Gate{})}, Landed: switchAt},
		}, []Row{
			{Period: "after", Arm: "unchecked", Beads: 1, Submissions: 1, SubmissionsPerBead: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
			{Period: "after", Arm: "checked", Beads: 1, Submissions: 1, SubmissionsPerBead: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
		}},
		{"a group with no beads has no row", []BeadFacts{
			{ID: "f", Events: []Event{ready(gatePass)}, Landed: before},
		}, []Row{
			{Period: "before", Arm: "checked", Beads: 1, Submissions: 1, SubmissionsPerBead: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Build(tt.beads, switchAt); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Build() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
