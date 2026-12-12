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
			{Period: "before", Arm: "unchecked", Beads: 2, Small: true, Submissions: 3, Review: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
		}},
		{"a checked bead after with lint and test rejections before its green submission", []BeadFacts{
			{ID: "c", Events: []Event{gateRejection("lint"), gateRejection("test"), ready(gatePass)}, Landed: after},
		}, []Row{
			{Period: "after", Arm: "checked", Beads: 1, Small: true, Submissions: 1, GateRejections: map[string]int{"lint": 1, "test": 1}, GateRejectionsPerBead: map[string]float64{}, GateVisible: 2},
		}},
		{"both arms after, a bead landed at the switch counts as after", []BeadFacts{
			{ID: "d", Events: []Event{ready(gatePass)}, Landed: after},
			{ID: "e", Events: []Event{ready(Gate{})}, Landed: switchAt},
		}, []Row{
			{Period: "after", Arm: "unchecked", Beads: 1, Small: true, Submissions: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
			{Period: "after", Arm: "checked", Beads: 1, Small: true, Submissions: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
		}},
		{"a group with no beads has no row", []BeadFacts{
			{ID: "f", Events: []Event{ready(gatePass)}, Landed: before},
		}, []Row{
			{Period: "before", Arm: "checked", Beads: 1, Small: true, Submissions: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}},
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

func TestBuildVisibleAndSmall(t *testing.T) {
	t.Parallel()
	switchAt := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	before := switchAt.Add(-time.Hour)
	gate := func(stage string) Event { return Event{Kind: "reject", Class: string(land.RejectGate), Stage: stage} }
	review := Event{Kind: "reject", Class: string(land.RejectReview)}
	ready := Event{Kind: "ready"}
	bead := func(events ...Event) BeadFacts { return BeadFacts{Events: events, Landed: before} }
	four := []BeadFacts{bead(review, ready), bead(gate("lint"), ready), bead(ready), bead(ready)}
	tests := []struct {
		name  string
		beads []BeadFacts
		want  Row
	}{
		{"a review rejection counts in Review only", []BeadFacts{bead(review, ready)}, Row{Period: "before", Arm: "unchecked", Beads: 1, Small: true, Submissions: 1, Review: 1, GateRejections: map[string]int{}, GateRejectionsPerBead: map[string]float64{}}},
		{"lint, test and integration vet are visible, other and none are other", []BeadFacts{bead(gate("lint"), gate("test"), gate("integration vet"), gate("other"), gate("none"), ready)}, Row{Period: "before", Arm: "unchecked", Beads: 1, Small: true, Submissions: 1, GateRejections: map[string]int{"lint": 1, "test": 1, "integration vet": 1, "other": 1, "none": 1}, GateRejectionsPerBead: map[string]float64{}, GateVisible: 3, GateOther: 2}},
		{"a group of 4 is Small with counts and no rates", four, Row{Period: "before", Arm: "unchecked", Beads: 4, Small: true, Submissions: 4, Review: 1, GateRejections: map[string]int{"lint": 1}, GateRejectionsPerBead: map[string]float64{}, GateVisible: 1}},
		{"a group of 5 is not Small and has its rates", append(four, bead(ready)), Row{Period: "before", Arm: "unchecked", Beads: 5, Submissions: 5, SubmissionsPerBead: 1, Review: 1, ReviewPerBead: 0.2, GateRejections: map[string]int{"lint": 1}, GateRejectionsPerBead: map[string]float64{"lint": 0.2}, GateVisible: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Build(tt.beads, switchAt); !reflect.DeepEqual(got, []Row{tt.want}) {
				t.Errorf("Build() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
