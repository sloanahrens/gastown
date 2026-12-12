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

func TestBuildTimes(t *testing.T) {
	t.Parallel()
	switchAt := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	landed := switchAt.Add(time.Hour)
	walled := func(seconds float64) Gate { return Gate{Present: true, WallKnown: true, Seconds: seconds} }
	unknown := Gate{Present: true}
	// bead is one READY TO LAND event carrying gate, first submitted minutes before landing.
	bead := func(mins int, gate Gate) BeadFacts {
		return BeadFacts{Events: []Event{{Kind: "ready", Gate: gate}}, FirstSubmitted: landed.Add(-time.Duration(mins) * time.Minute), Landed: landed}
	}
	none := Gate{}
	tests := []struct {
		name  string
		beads []BeadFacts
		want  [3]float64 // mean, p90 and median
	}{
		{"p90 of five walls is the largest by nearest rank, the mean their average", []BeadFacts{bead(10, walled(60)), bead(10, walled(120)), bead(10, walled(180)), bead(10, walled(240)), bead(10, walled(600))}, [3]float64{4, 10, 10}},
		{"an unknown wall is left out of the mean and the p90", []BeadFacts{bead(10, walled(60)), bead(10, walled(120)), bead(10, walled(180)), bead(10, walled(240)), bead(10, unknown)}, [3]float64{2.5, 4, 10}},
		{"a checked group whose only wall is unknown has no wall figures", []BeadFacts{bead(10, unknown)}, [3]float64{0, 0, 10}},
		{"the median of an even count is the mean of the two middle values", []BeadFacts{bead(10, none), bead(20, none), bead(30, none), bead(40, none), bead(50, none), bead(60, none)}, [3]float64{0, 0, 35}},
		{"a bead with a zero FirstSubmitted is left out of the median", []BeadFacts{bead(10, none), bead(20, none), bead(60, none), {Events: []Event{{Kind: "ready"}}, Landed: landed}}, [3]float64{0, 0, 20}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rows := Build(tt.beads, switchAt)
			if len(rows) != 1 {
				t.Fatalf("Build() gave %d rows, want 1", len(rows))
			}
			if got := [3]float64{rows[0].WallMeanMin, rows[0].WallP90Min, rows[0].MedianToLandMin}; got != tt.want {
				t.Errorf("Build() times = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRender(t *testing.T) {
	t.Parallel()
	rows := []Row{
		{Period: "before", Arm: "unchecked", Beads: 5, Submissions: 5, Review: 1, GateVisible: 1, SubmissionsPerBead: 1, ReviewPerBead: 0.2, GateRejectionsPerBead: map[string]float64{"lint": 0.2}, MedianToLandMin: 12.34},
		{Period: "after", Arm: "checked", Beads: 3, Small: true, Submissions: 3, WallMeanMin: 2.5, WallP90Min: 4, MedianToLandMin: 9},
		{Period: "after", Arm: "checked", Beads: 1, Small: true, Submissions: 1},
	}
	want := "before unchecked beads=5 submissions=5 review=1 gate-visible=1 gate-other=0 submissions/bead=1.00 review/bead=0.20 gate-lint/bead=0.20 median-to-land=12.3m\n" +
		"after checked beads=3 submissions=3 review=0 gate-visible=0 gate-other=0 n<5 wall-mean=2.5m wall-p90=4.0m median-to-land=9.0m\n" +
		"after checked beads=1 submissions=1 review=0 gate-visible=0 gate-other=0 n<5 wall-mean=n/a wall-p90=n/a median-to-land=n/a\n"
	if got := Render(rows); got != want {
		t.Errorf("Render() = %q, want %q", got, want)
	}
	if got := Render(nil); got != "" {
		t.Errorf("Render(nil) = %q, want empty", got)
	}
}
