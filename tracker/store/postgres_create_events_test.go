package store

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
)

func TestCreateEventsOrdersCreatedThenDescriptionThenPriorityThenLabels(t *testing.T) {
	t.Parallel() // unit tier: pure function, no database
	title, desc, dfield, prio, pfield, label := "t", "body", "description", "2", "priority", "urgent"
	got := createEvents(api.CreateParams{Title: title, Description: desc, Priority: 2, Labels: []string{label}}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &desc, comment: &dfield},
		{op: "updated", issueID: "gt-1", newValue: &prio, comment: &pfield},
		{op: "label_added", issueID: "gt-1", newValue: &label},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}

func TestCreateEventsCarriesCreatedPriority(t *testing.T) {
	t.Parallel() // unit tier: pure function, no database
	for _, tc := range []struct {
		name     string
		priority int
		want     string
	}{
		{name: "priority 0 is still written", priority: 0, want: "0"},
		{name: "P2 is written in decimal", priority: 2, want: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			title, field, value := "t", "priority", tc.want
			got := createEvents(api.CreateParams{Title: title, Priority: tc.priority}, "gt-1")
			want := []createEvent{
				{op: "created", issueID: "gt-1", newValue: &title},
				{op: "updated", issueID: "gt-1", newValue: &value, comment: &field},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("createEvents = %+v, want %+v", got, want)
			}
		})
	}
}

func TestCreateEventsTitleOnlyIsCreatedThenPriority(t *testing.T) {
	t.Parallel()
	title, field, prio := "t", "priority", "0"
	got := createEvents(api.CreateParams{Title: title}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &prio, comment: &field},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}

func TestCreateEventsCarriesAcceptanceTypeAssigneeAndParent(t *testing.T) {
	t.Parallel() // fails without the acceptance, type, assignee and parent rows
	title, acc, typ, assignee, parent, label := "t", "criteria", "bug", "alice", "gt-0", "urgent"
	accField, prioField, typField, assignField, depField := "acceptance_criteria", "priority", "issue_type", "assignee", "parent-child"
	prio := "0"
	got := createEvents(api.CreateParams{
		Title: title, Acceptance: acc, Type: typ, Assignee: assignee, Parent: parent, Labels: []string{label},
	}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &acc, comment: &accField},
		{op: "updated", issueID: "gt-1", newValue: &prio, comment: &prioField},
		{op: "updated", issueID: "gt-1", newValue: &typ, comment: &typField},
		{op: "updated", issueID: "gt-1", newValue: &assignee, comment: &assignField},
		{op: "dependency_added", issueID: "gt-1", newValue: &parent, comment: &depField},
		{op: "label_added", issueID: "gt-1", newValue: &label},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}

func TestCreateEventsPlainTaskAddsNoOptionalRows(t *testing.T) {
	t.Parallel() // a task type is not a row; empty fields are not rows; priority is always a row
	title, field, prio := "t", "priority", "0"
	got := createEvents(api.CreateParams{Title: title, Type: "task"}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &prio, comment: &field},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}
