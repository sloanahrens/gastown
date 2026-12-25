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
