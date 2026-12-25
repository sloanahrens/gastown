package store

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
)

func TestCreateEventsOrdersCreatedThenDescriptionThenLabels(t *testing.T) {
	t.Parallel() // unit tier: pure function, no database
	title, desc, field, label := "t", "body", "description", "urgent"
	got := createEvents(api.CreateParams{Title: title, Description: desc, Labels: []string{label}}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &desc, comment: &field},
		{op: "label_added", issueID: "gt-1", newValue: &label},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}

func TestCreateEventsTitleOnlyIsCreatedAlone(t *testing.T) {
	t.Parallel()
	title := "t"
	got := createEvents(api.CreateParams{Title: title}, "gt-1")
	want := []createEvent{{op: "created", issueID: "gt-1", newValue: &title}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}

func TestCreateEventsCarriesAcceptanceTypeAssigneeAndParent(t *testing.T) {
	t.Parallel() // fails without the acceptance, type, assignee and parent rows
	title, acc, typ, assignee, parent, label := "t", "criteria", "bug", "alice", "gt-0", "urgent"
	accField, typField, assignField, depField := "acceptance_criteria", "issue_type", "assignee", "parent-child"
	got := createEvents(api.CreateParams{
		Title: title, Acceptance: acc, Type: typ, Assignee: assignee, Parent: parent, Labels: []string{label},
	}, "gt-1")
	want := []createEvent{
		{op: "created", issueID: "gt-1", newValue: &title},
		{op: "updated", issueID: "gt-1", newValue: &acc, comment: &accField},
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
	t.Parallel() // a task type is not a row; empty fields are not rows
	title := "t"
	got := createEvents(api.CreateParams{Title: title, Type: "task"}, "gt-1")
	want := []createEvent{{op: "created", issueID: "gt-1", newValue: &title}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("createEvents = %+v, want %+v", got, want)
	}
}
