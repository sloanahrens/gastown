package outbox

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

const testBead = "gt-swfo9e"

// testSeat is the seat an outbox is applied for: the full address its comments
// are written under and the bare name its READY TO LAND block names as the
// worker.
var testSeat = Seat{Actor: "gastown/polecats/capable", Worker: "capable"}

// storeCall is one call the fake store received.
type storeCall struct {
	op     string
	beadID string
	author string
	text   string
	status string
}

// fakeStore records every call Apply makes, in order, and fails the calls fail
// asks it to fail.
type fakeStore struct {
	calls []storeCall
	fail  func(storeCall) error
}

func (f *fakeStore) record(call storeCall) error {
	f.calls = append(f.calls, call)
	if f.fail != nil {
		return f.fail(call)
	}
	return nil
}

func (f *fakeStore) AppendNotes(beadID, text string) error {
	return f.record(storeCall{op: "AppendNotes", beadID: beadID, text: text})
}

func (f *fakeStore) SetTitle(beadID, title string) error {
	return f.record(storeCall{op: "SetTitle", beadID: beadID, text: title})
}

func (f *fakeStore) SetAcceptance(beadID, text string) error {
	return f.record(storeCall{op: "SetAcceptance", beadID: beadID, text: text})
}

func (f *fakeStore) AddComment(beadID, author, text string) error {
	return f.record(storeCall{op: "AddComment", beadID: beadID, author: author, text: text})
}

func (f *fakeStore) SetStatus(beadID, status string) error {
	return f.record(storeCall{op: "SetStatus", beadID: beadID, status: status})
}

func (f *fakeStore) Escalate(beadID, actor, text string) error {
	return f.record(storeCall{op: "Escalate", beadID: beadID, author: actor, text: text})
}

func (f *fakeStore) MarkReadyToLand(beadID, note string) error {
	return f.record(storeCall{op: "MarkReadyToLand", beadID: beadID, text: note})
}

// storeWithoutReady forwards the six Store writes to f and has no
// MarkReadyToLand: the store of a host that applies an outbox but cannot mark a
// bead ready to land.
type storeWithoutReady struct{ f *fakeStore }

func (s storeWithoutReady) AppendNotes(beadID, text string) error {
	return s.f.AppendNotes(beadID, text)
}

func (s storeWithoutReady) SetTitle(beadID, title string) error {
	return s.f.SetTitle(beadID, title)
}

func (s storeWithoutReady) SetAcceptance(beadID, text string) error {
	return s.f.SetAcceptance(beadID, text)
}

func (s storeWithoutReady) AddComment(beadID, author, text string) error {
	return s.f.AddComment(beadID, author, text)
}

func (s storeWithoutReady) SetStatus(beadID, status string) error {
	return s.f.SetStatus(beadID, status)
}

func (s storeWithoutReady) Escalate(beadID, actor, text string) error {
	return s.f.Escalate(beadID, actor, text)
}

func (f *fakeStore) MarkNeedsSplit(beadID, reason string) error {
	return f.record(storeCall{op: "MarkNeedsSplit", beadID: beadID, text: reason})
}

// splitStoreWithout embeds only the Store writes, so it has no MarkNeedsSplit: the
// store of a host that cannot record a needs-split reason.
type splitStoreWithout struct{ Store }

// acceptance is the bead's acceptance text the ticks index into. Its second box
// is already ticked.
const acceptance = `## Acceptance
- [ ] the first criterion
- [x] the second criterion
- [ ] the third criterion`

// TestNeedsSplitValidate: result.json takes a needs_split reason on a deferred
// result alone, and refuses each case the Constraints list names (gt-i7hg5j).
func TestNeedsSplitValidate(t *testing.T) {
	t.Parallel()
	withSplit := func(status, split, extra string) string {
		return `{"bead_id": "gt-swfo9e", "status": "` + status + `", "needs_split": ` + split + extra + `}`
	}
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr string
	}{
		{name: "a deferred result carries the reason", raw: withSplit("deferred", `"two packages"`, ""), want: "two packages"},
		{name: "a reason of exactly the cap is accepted", raw: withSplit("deferred", `"`+strings.Repeat("x", maxSplitBytes)+`"`, ""), want: strings.Repeat("x", maxSplitBytes)},
		{name: "an empty reason is absent, as today", raw: withSplit("done", `""`, "")},
		{name: "a done result refuses the reason", raw: withSplit("done", `"two packages"`, ""), wantErr: "not deferred"},
		{name: "a reason of only spaces is refused", raw: withSplit("deferred", `"   "`, ""), wantErr: "only spaces"},
		{name: "a reason over the cap is refused", raw: withSplit("deferred", `"`+strings.Repeat("x", maxSplitBytes+1)+`"`, ""), wantErr: "more than the"},
		{name: "a reason with an escalation is refused", raw: withSplit("deferred", `"two packages"`, `, "escalation": {"text": "HELP: split"}`), wantErr: "escalation or a submission"},
		{name: "a reason with a submission is refused", raw: withSplit("deferred", `"two packages"`, `, "submission": {"branch": "polecat/capable/gt-swfo9e", "head": "0123456789abcdef", "target": "main"}`), wantErr: "escalation or a submission"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, err := Validate([]byte(tt.raw), nil, testBead)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Validate() error = %v, want one naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
			if r.NeedsSplit != tt.want {
				t.Errorf("Validate() NeedsSplit = %q, want %q", r.NeedsSplit, tt.want)
			}
		})
	}
}

// TestNeedsSplitApplyWritesBeforeStatus: Apply records the reason before it
// sets the status, and a store that fails or cannot take the reason gets no
// status write (gt-i7hg5j).
func TestNeedsSplitApplyWritesBeforeStatus(t *testing.T) {
	t.Parallel()
	split := Result{Status: StatusDeferred, NeedsSplit: "two packages"}
	tests := []struct {
		name    string
		r       Result
		store   func(*fakeStore) Store
		fail    func(storeCall) error
		wantErr string
		want    []storeCall
	}{
		{
			name:  "the reason is recorded, then the status is set",
			r:     split,
			store: func(f *fakeStore) Store { return f },
			want: []storeCall{
				{op: "MarkNeedsSplit", beadID: testBead, text: "two packages"},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
		{
			name:  "a failing reason write is returned and no status is written",
			r:     split,
			store: func(f *fakeStore) Store { return f },
			fail: func(c storeCall) error {
				if c.op == "MarkNeedsSplit" {
					return errors.New("bead store is down")
				}
				return nil
			},
			wantErr: "bead store is down",
			want:    []storeCall{{op: "MarkNeedsSplit", beadID: testBead, text: "two packages"}},
		},
		{
			name:    "a store that cannot record the reason is refused and no status is written",
			r:       split,
			store:   func(f *fakeStore) Store { return splitStoreWithout{f} },
			wantErr: "cannot record a needs_split reason",
		},
		{
			name:    "a reason of only spaces is refused and no status is written",
			r:       Result{Status: StatusDeferred, NeedsSplit: "   "},
			store:   func(f *fakeStore) Store { return f },
			wantErr: "only spaces",
		},
		{
			name:    "a done result with a reason is refused and no reason or status is written",
			r:       Result{Status: StatusDone, NeedsSplit: "two packages"},
			store:   func(f *fakeStore) Store { return f },
			wantErr: "is only for a \"deferred\" result",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeStore{fail: tt.fail}
			err := Apply(tt.store(f), testBead, testSeat, acceptance, tt.r, OriginTip{})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Apply() error = %v, want nil", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("Apply() error = %v, want one naming %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(f.calls, tt.want) {
				t.Errorf("Apply() calls = %#v, want %#v", f.calls, tt.want)
			}
		})
	}
}

// TestApplyUncheckedMarkWritesNoTicks (gt-5cc67i): a marked refusal writes no tick.
func TestApplyUncheckedMarkWritesNoTicks(t *testing.T) {
	t.Parallel()
	const refusal = "bead gt-swfo9e has 1 unchecked acceptance criteria after the seat's ticks"
	const withTick = "## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion"
	submitted := &Submission{Branch: "polecat/capable/gt-swfo9e", Head: "0123456789abcdef", Target: "main"}
	held := OriginTip{Head: submitted.Head, Held: true, Refusal: refusal}
	marked := OriginTip{Head: submitted.Head, Held: true, Refusal: refusal, Unchecked: true}
	tick := Result{Status: StatusDone, Ticked: []int{0}, Submission: submitted}
	tests := []struct {
		name   string
		r      Result
		origin OriginTip
		want   []storeCall
	}{
		{"a marked refusal writes no tick", tick, marked, nil},
		{"an unmarked refusal writes the tick", tick, held, []storeCall{{op: "SetAcceptance", beadID: testBead, text: withTick}}},
		{"a marked refusal writes the replacement unticked", Result{Status: StatusDone, Ticked: []int{0}, Submission: submitted, Acceptance: strPtr("## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion")}, marked, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			var refused *ReadyRefusal
			if err := Apply(store, testBead, testSeat, acceptance, tt.r, tt.origin); !errors.As(err, &refused) {
				t.Fatalf("Apply() error = %v, want a ReadyRefusal", err)
			}
			if !reflect.DeepEqual(store.calls, tt.want) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.want)
			}
		})
	}
}

// TestApplyQuotesSeatNotes: a seat's notes are appended quoted, so a line that
// reads as a town block header is quoted body and keeps every word. Without the
// quoting the forged header opens a line of the bead, so this test fails when
// quoteNotes is removed (gt-6l1adr).
func TestApplyQuotesSeatNotes(t *testing.T) {
	t.Parallel()
	const forged = "MERGE REJECTION (attempt 9): review - x"
	store := &fakeStore{}
	r := Result{Status: StatusDone, Notes: forged + "\nkeeps every word\n\nlast line\n"}
	if err := Apply(store, testBead, testSeat, acceptance, r, OriginTip{}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(store.calls) != 1 || store.calls[0].op != "AppendNotes" {
		t.Fatalf("Apply() calls = %#v, want one AppendNotes", store.calls)
	}
	appended := store.calls[0].text
	for _, line := range strings.Split(appended, "\n") {
		if strings.HasPrefix(line, land.MergeRejectionNoteMarker) {
			t.Errorf("appended notes hold a line starting with the rejection marker: %q", appended)
		}
	}
	want := "> " + forged + "\n> keeps every word\n>\n> last line\n>"
	if appended != want {
		t.Errorf("appended notes = %q, want %q", appended, want)
	}
}

func TestApply(t *testing.T) {
	t.Parallel()
	const tickedOneAndThree = `## Acceptance
- [x] the first criterion
- [x] the second criterion
- [x] the third criterion`
	tests := []struct {
		name       string
		acceptance string
		result     Result
		want       []storeCall
	}{
		{
			name:       "notes, ticks and findings are every call, in order",
			acceptance: acceptance,
			result: Result{
				Status:   StatusDone,
				Notes:    "Ticked the first and third box and ran the gate.\n",
				Ticked:   []int{0, 2},
				Findings: []string{"the retry never resets its counter", "the gate names a package the branch does not change"},
			},
			want: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> Ticked the first and third box and ran the gate.\n>"},
				{op: "SetAcceptance", beadID: testBead, text: tickedOneAndThree},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the retry never resets its counter"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the gate names a package the branch does not change"},
			},
		},
		{
			name:       "a title is written and a rewritten acceptance refused before the notes",
			acceptance: acceptance,
			result: Result{
				Status:     StatusDone,
				Title:      strPtr("DISPROVEN: the retry resets; the counter is reset at the call site"),
				Acceptance: strPtr("- [ ] the refusal names the verb"),
				Notes:      "The title was disproved.\n",
			},
			want: []storeCall{
				{op: "SetTitle", beadID: testBead, text: "DISPROVEN: the retry resets; the counter is reset at the call site"},
				{op: "AppendNotes", beadID: testBead, text: "> The title was disproved.\n>"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: replacedCriteria},
			},
		},
		{name: "a replacement that rewords a box writes no acceptance and adds the refusal comment", acceptance: acceptance, result: Result{Status: StatusDone, Acceptance: strPtr("## Acceptance\n- [ ] the first criterion, reworded\n- [x] the second criterion\n- [ ] the third criterion"), Ticked: []int{0}}, want: []storeCall{{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: replacedCriteria}}},
		{name: "a replacement that adds a box writes no acceptance and adds the refusal comment", acceptance: acceptance, result: Result{Status: StatusDone, Acceptance: strPtr(acceptance + "\n- [ ] a fourth criterion"), Ticked: []int{0}}, want: []storeCall{{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: replacedCriteria}}},
		{name: "ticks on unchanged text write the host's block ticked", acceptance: acceptance, result: Result{Status: StatusDone, Acceptance: strPtr("## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion"), Ticked: []int{2}}, want: []storeCall{{op: "SetAcceptance", beadID: testBead, text: tickedOneAndThree}}},
		{
			name:       "a replacement identical to the block the host read writes no acceptance",
			acceptance: acceptance,
			result:     Result{Status: StatusDone, Acceptance: strPtr(acceptance)},
			want:       nil,
		},
		{
			name:       "a deferred result writes the status deferred once after its other writes",
			acceptance: acceptance,
			result: Result{
				Status:   StatusDeferred,
				Notes:    "The third criterion needs a decision.\n",
				Findings: []string{"the retry never resets its counter"},
			},
			want: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> The third criterion needs a decision.\n>"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the retry never resets its counter"},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
		{
			name:       "a deferred result with no other write writes only the status",
			acceptance: acceptance,
			result:     Result{Status: StatusDeferred},
			want: []storeCall{
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
		{
			name:       "a done result writes no status",
			acceptance: acceptance,
			result:     Result{Status: StatusDone},
			want:       nil,
		},
		{
			name:       "a done result raises its escalation once under the seat's actor",
			acceptance: acceptance,
			result: Result{
				Status:     StatusDone,
				Escalation: &Escalation{Text: "HELP: the acceptance list names a missing file"},
			},
			want: []storeCall{
				{op: "Escalate", beadID: testBead, author: testSeat.Actor, text: "HELP: the acceptance list names a missing file"},
			},
		},
		{
			name:       "an escalation is raised last, after the deferred status",
			acceptance: acceptance,
			result: Result{
				Status:     StatusDeferred,
				Notes:      "The third criterion needs a decision.\n",
				Escalation: &Escalation{Text: "HELP: the third criterion needs a decision"},
			},
			want: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> The third criterion needs a decision.\n>"},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
				{op: "Escalate", beadID: testBead, author: testSeat.Actor, text: "HELP: the third criterion needs a decision"},
			},
		},
		{
			name:       "a result without an escalation raises none",
			acceptance: acceptance,
			result: Result{
				Status:   StatusDone,
				Notes:    "Ran the gate.\n",
				Findings: []string{"the retry never resets its counter"},
			},
			want: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> Ran the gate.\n>"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the retry never resets its counter"},
			},
		},
		{
			name:       "an empty notes text writes no note",
			acceptance: acceptance,
			result:     Result{Status: StatusDone, Findings: []string{"the retry never resets its counter"}},
			want: []storeCall{
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the retry never resets its counter"},
			},
		},
		{
			name:       "a tick of a box already ticked writes no acceptance",
			acceptance: acceptance,
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want:       nil,
		},
		{
			name:       "a tick skips a fenced copy of a later box that AcceptanceItems does not read",
			acceptance: "- [ ] the first criterion\n```\n- [ ] the second criterion\n```\n- [ ] the second criterion",
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: "- [ ] the first criterion\n```\n- [ ] the second criterion\n```\n- [x] the second criterion"},
			},
		},
		{
			name:       "a nested box is a checkbox line, as AcceptanceItems reads it",
			acceptance: "- [ ] the first criterion\n  - [ ] its nested criterion",
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: "- [ ] the first criterion\n  - [x] its nested criterion"},
			},
		},
		{
			name:       "a fence that never closes hides no box, as AcceptanceItems reads it",
			acceptance: "- [ ] the first criterion\n```\n- [ ] the second criterion",
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: "- [ ] the first criterion\n```\n- [x] the second criterion"},
			},
		},
		{
			name:       "an unboxed item between boxes shifts no tick index",
			acceptance: "- [ ] the first criterion\n- the middle criterion, with no box\n- [ ] the third criterion",
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: "- [ ] the first criterion\n- the middle criterion, with no box\n- [x] the third criterion"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			if err := Apply(store, testBead, testSeat, tt.acceptance, tt.result, originHoldsTheSubmission); err != nil {
				t.Fatalf("Apply() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(store.calls, tt.want) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.want)
			}
		})
	}
}

// TestApplyRefusedReplacementCommentsAfterFindings: a rewritten acceptance adds
// its refusal comment after the findings, so their write keys do not move, and
// a failed refusal comment write is returned while no acceptance is written
// (gt-7r6ifm).
func TestApplyRefusedReplacementCommentsAfterFindings(t *testing.T) {
	t.Parallel()
	const finding = "a finding"
	commentErr := errors.New("the comment store is read-only")
	want := []storeCall{
		{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: finding},
		{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: replacedCriteria},
	}
	store := &fakeStore{fail: func(c storeCall) error {
		if c.text == replacedCriteria {
			return commentErr
		}
		return nil
	}}
	r := Result{Status: StatusDone, Acceptance: strPtr("- [ ] a reworded criterion"), Ticked: []int{0}, Findings: []string{finding}}
	err := Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission)
	if !errors.Is(err, commentErr) {
		t.Fatalf("Apply() error = %v, want %v", err, commentErr)
	}
	if !reflect.DeepEqual(store.calls, want) {
		t.Errorf("Apply() calls = %#v, want %#v", store.calls, want)
	}
}

func TestApplyRefusedTick(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		acceptance string
		ticked     []int
		wantErr    string
	}{
		{
			name:       "a tick index past the end",
			acceptance: acceptance,
			ticked:     []int{3},
			wantErr:    "tick index 3 is not one of the 3 checkbox lines",
		},
		{
			name:       "a negative tick index",
			acceptance: acceptance,
			ticked:     []int{-1},
			wantErr:    "tick index -1 is not one of the 3 checkbox lines",
		},
		{
			name:       "a tick on an acceptance with no checkbox line",
			acceptance: "- the only criterion, with no box",
			ticked:     []int{0},
			wantErr:    "tick index 0 is not one of the 0 checkbox lines",
		},
		{
			name:       "a good tick before a bad one is not written",
			acceptance: acceptance,
			ticked:     []int{0, 4},
			wantErr:    "tick index 4 is not one of the 3 checkbox lines",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			r := Result{Status: StatusDone, Notes: "a note", Ticked: tt.ticked, Findings: []string{"a finding"}}
			err := Apply(store, testBead, testSeat, tt.acceptance, r, originHoldsTheSubmission)
			if err == nil {
				t.Fatalf("Apply() = nil, want an error naming %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Apply() error = %q, want it to name %q", err, tt.wantErr)
			}
			// The refused acceptance is not written; the note and the finding
			// after the refusal are.
			want := []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> a note"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "a finding"},
			}
			if !reflect.DeepEqual(store.calls, want) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, want)
			}
		})
	}
}

// TestUncheckedAfterTicks: the host refuses a submission whose boxes the seat
// left unticked, so the function judges the block the host read, refuses a
// replacement that changes the criteria, and returns nil when no box is
// unchecked and no criteria change was refused (a tick outside the boxes, a
// block with no box, a box that is only example text).
func TestUncheckedAfterTicks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		acceptance string
		result     Result
		want       []string
	}{
		{
			name:       "one unticked box with no ticks is left",
			acceptance: "## Acceptance\n- [ ] the only criterion",
			result:     Result{Status: StatusDone},
			want:       []string{"- [ ] the only criterion"},
		},
		{
			name:       "the same box ticked leaves none",
			acceptance: "## Acceptance\n- [ ] the only criterion",
			result:     Result{Status: StatusDone, Ticked: []int{0}},
			want:       nil,
		},
		{
			name:       "two boxes with only the second ticked leave the first",
			acceptance: "- [ ] the first criterion\n- [ ] the second criterion",
			result:     Result{Status: StatusDone, Ticked: []int{1}},
			want:       []string{"- [ ] the first criterion"},
		},
		{
			name:       "a rewritten all-ticked block reports the host's unchecked box",
			acceptance: "- [ ] the criterion the host read",
			result: Result{
				Status:     StatusDone,
				Acceptance: strPtr("- [x] the first replaced criterion\n- [x] the second replaced criterion"),
				Ticked:     []int{0, 1},
			},
			want: []string{"- [ ] the criterion the host read"},
		},
		{
			name:       "a rewritten block over a fully ticked host is still refused",
			acceptance: "- [x] the criterion the host read",
			result:     Result{Status: StatusDone, Acceptance: strPtr("- [x] a rewritten criterion")},
			want:       []string{replacedCriteria},
		},
		{
			name:       "a tick index past the last box returns nil",
			acceptance: "- [ ] the only criterion",
			result:     Result{Status: StatusDone, Ticked: []int{5}},
			want:       nil,
		},
		{
			name:       "a block with no box returns nil",
			acceptance: "- the only criterion, with no box",
			result:     Result{Status: StatusDone},
			want:       nil,
		},
		{
			name:       "a box only in a fenced code block returns nil",
			acceptance: "```\n- [ ] an example criterion\n```",
			result:     Result{Status: StatusDone},
			want:       nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := UncheckedAfterTicks(tt.acceptance, tt.result)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("UncheckedAfterTicks() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestSeatAcceptance: a seat result judges only the criteria the host read, with new marks as ticks.
func TestSeatAcceptance(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		host        string
		result      Result
		wantBlock   string
		wantTicks   []int
		wantRefused bool
	}{
		{"unchanged text with new marks returns ticks and never unticks", "- [x] one\n- [ ] two", Result{Acceptance: strPtr("- [ ] one\n- [x] two")}, "- [x] one\n- [ ] two", []int{1}, false},
		{"ticked_boxes on unchanged text", "- [ ] one\n- [ ] two", Result{Acceptance: strPtr("- [ ] one\n- [ ] two"), Ticked: []int{1}}, "- [ ] one\n- [ ] two", []int{1}, false},
		{"a reworded box is refused", "- [ ] one", Result{Acceptance: strPtr("- [ ] a reworded box")}, "- [ ] one", nil, true},
		{"an added box is refused", "- [ ] one", Result{Acceptance: strPtr("- [ ] one\n- [ ] two")}, "- [ ] one", nil, true},
		{"no replacement returns the host block and r.Ticked", "- [ ] one", Result{Ticked: []int{0}}, "- [ ] one", []int{0}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			block, ticks, refused := seatAcceptance(tt.host, tt.result)
			if block != tt.wantBlock || !reflect.DeepEqual(ticks, tt.wantTicks) || refused != tt.wantRefused {
				t.Errorf("seatAcceptance() = (%q, %#v, %t), want (%q, %#v, %t)", block, ticks, refused, tt.wantBlock, tt.wantTicks, tt.wantRefused)
			}
		})
	}
}

func TestApplyFailedWriteDoesNotStopTheRest(t *testing.T) {
	t.Parallel()
	notesErr := errors.New("the notes store is locked")
	acceptanceErr := errors.New("the acceptance store is read-only")
	findingErr := errors.New("the comment store refused the finding")
	statusErr := errors.New("the bead is already closed")
	store := &fakeStore{fail: func(call storeCall) error {
		switch {
		case call.op == "AppendNotes":
			return notesErr
		case call.op == "SetAcceptance":
			return acceptanceErr
		case call.op == "AddComment" && call.text == "the second finding":
			return findingErr
		case call.op == "SetStatus":
			return statusErr
		}
		return nil
	}}
	r := Result{
		Status:   StatusDeferred,
		Notes:    "a note that fails",
		Ticked:   []int{0},
		Findings: []string{"the first finding", "the second finding"},
	}
	err := Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission)
	if err == nil {
		t.Fatal("Apply() = nil with four failed writes, want every failure")
	}
	for _, want := range []string{
		notesErr.Error(), "append notes",
		acceptanceErr.Error(), "set acceptance",
		findingErr.Error(), "add finding 1",
		statusErr.Error(), "set status",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Apply() error = %q, want it to name %q", err, want)
		}
	}
	// The status write is attempted after the failed finding, and the finding
	// after the failed one is still written.
	want := []storeCall{
		{op: "AppendNotes", beadID: testBead, text: "> a note that fails"},
		{op: "SetAcceptance", beadID: testBead, text: "## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion"},
		{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the first finding"},
		{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "the second finding"},
		{op: "SetStatus", beadID: testBead, status: "deferred"},
	}
	if !reflect.DeepEqual(store.calls, want) {
		t.Errorf("Apply() calls = %#v, want %#v", store.calls, want)
	}
}

// TestApplyHoldsTheReadyWriteWhenTheAcceptanceWriteFails: a store that refuses
// the acceptance write holds the submission's ready write, since the landing
// worker would reject the bead for its unchecked boxes, and every other write is
// still made. A refused tick index is the seat's own mistake, not a store
// failure, so its ready block is written as before (gt-9k6vnx).
func TestApplyHoldsTheReadyWriteWhenTheAcceptanceWriteFails(t *testing.T) {
	t.Parallel()
	acceptanceErr := errors.New("the acceptance store is read-only")
	const tickedFirst = "## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion"
	const readyNote = "READY TO LAND\nBranch: polecat/capable/gt-swfo9e\nHead: 0123456789abcdef\nTarget: main\nWorker: capable\nGate: sandbox seat: Go parse and format only; presubmit not run"
	submission := &Submission{Branch: "polecat/capable/gt-swfo9e", Head: "0123456789abcdef", Target: "main"}
	tests := []struct {
		name     string
		result   Result
		want     []storeCall
		wantHeld bool
	}{
		{
			name:   "a store failure on the acceptance holds the ready write, and the later writes are made",
			result: Result{Status: StatusDone, Notes: "a note", Ticked: []int{0}, Findings: []string{"a finding"}, Submission: submission},
			want: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> a note"},
				{op: "SetAcceptance", beadID: testBead, text: tickedFirst},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "a finding"},
			},
			wantHeld: true,
		},
		{
			name:   "a store failure on the acceptance of a result with no submission holds nothing",
			result: Result{Status: StatusDone, Ticked: []int{0}},
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: tickedFirst},
			},
		},
		{
			name:   "a refused tick index still writes the ready block",
			result: Result{Status: StatusDone, Ticked: []int{3}, Submission: submission},
			want: []storeCall{
				{op: "MarkReadyToLand", beadID: testBead, text: readyNote},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{fail: func(call storeCall) error {
				if call.op == "SetAcceptance" {
					return acceptanceErr
				}
				return nil
			}}
			err := Apply(store, testBead, testSeat, acceptance, tt.result, originHoldsTheSubmission)
			var held *ReadyHeldError
			gotHeld := errors.As(err, &held)
			if gotHeld != tt.wantHeld {
				t.Errorf("Apply() error = %v, want a *ReadyHeldError: %t", err, tt.wantHeld)
			}
			if gotHeld && (held.Bead != testBead || !errors.Is(err, acceptanceErr)) {
				t.Errorf("Apply() error = %v, want the held bead %s with the acceptance failure %v", err, testBead, acceptanceErr)
			}
			if !reflect.DeepEqual(store.calls, tt.want) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.want)
			}
		})
	}
}

func TestApplyFailedEscalationIsJoinedWithEarlierErrors(t *testing.T) {
	t.Parallel()
	notesErr := errors.New("the notes store is locked")
	escalateErr := errors.New("the escalation store is read-only")
	store := &fakeStore{fail: func(call storeCall) error {
		switch call.op {
		case "AppendNotes":
			return notesErr
		case "Escalate":
			return escalateErr
		}
		return nil
	}}
	r := Result{
		Status:     StatusDeferred,
		Notes:      "a note that fails",
		Escalation: &Escalation{Text: "HELP: the third criterion needs a decision"},
	}
	err := Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission)
	if err == nil {
		t.Fatal("Apply() = nil with the note and the escalation failed, want both failures")
	}
	for _, want := range []string{notesErr.Error(), "append notes", escalateErr.Error(), "escalate on"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Apply() error = %q, want it to name %q", err, want)
		}
	}
	// The status write between the two failures is still made, and the
	// escalation is raised after it.
	want := []storeCall{
		{op: "AppendNotes", beadID: testBead, text: "> a note that fails"},
		{op: "SetStatus", beadID: testBead, status: "deferred"},
		{op: "Escalate", beadID: testBead, author: testSeat.Actor, text: "HELP: the third criterion needs a decision"},
	}
	if !reflect.DeepEqual(store.calls, want) {
		t.Errorf("Apply() calls = %#v, want %#v", store.calls, want)
	}
}

// TestNoBeadAccessApplyCreatesTheEscalationFromAValidatedOutbox: the escalation
// bead is created once from a decoded outbox, as the seat that wrote it
// (gt-5rmlks).
func TestNoBeadAccessApplyCreatesTheEscalationFromAValidatedOutbox(t *testing.T) {
	t.Parallel()
	const raw = `{"bead_id": "gt-swfo9e", "status": "deferred",
		"escalation": {"text": "HELP: the acceptance list names a missing file"}}`
	r, err := Validate([]byte(raw), nil, testBead)
	if err != nil {
		t.Fatalf("Validate() error = %v, want nil", err)
	}
	store := &fakeStore{}
	if err := Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission); err != nil {
		t.Fatalf("Apply() error = %v, want nil", err)
	}
	want := []storeCall{
		{op: "SetStatus", beadID: testBead, status: "deferred"},
		{op: "Escalate", beadID: testBead, author: testSeat.Actor, text: "HELP: the acceptance list names a missing file"},
	}
	if !reflect.DeepEqual(store.calls, want) {
		t.Errorf("Apply() calls = %#v, want %#v", store.calls, want)
	}
}

// TestNoBeadAccessApplyEscalationOnlyWhenTheRequestHasText: an outbox that asks
// for no help creates no escalation, and one whose request is empty or only
// whitespace creates none and is reported by Apply, whether it came through the
// decoder or a host built the Result by hand. The decoder's own refusal of an
// empty request is tested in outbox_test.go (gt-5rmlks, gt-n91cyx).
func TestNoBeadAccessApplyEscalationOnlyWhenTheRequestHasText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// raw is the result.json to decode; empty means result is handed to
		// Apply directly, as a host that built it without Validate would.
		raw     string
		result  Result
		wantErr string
	}{
		{
			name:   "an outbox with no request creates none",
			raw:    `{"bead_id": "gt-swfo9e", "status": "done"}`,
			result: Result{},
		},
		{
			// The decoder checks only for "", so this request reaches Apply and
			// Apply's own guard is what refuses it.
			name:    "an outbox whose request is only whitespace is refused by Apply",
			raw:     `{"bead_id": "gt-swfo9e", "status": "done", "escalation": {"text": "  \n\t"}}`,
			wantErr: "escalation text is empty",
		},
		{
			name:    "a hand-built result with an empty request creates none and is reported",
			result:  Result{Status: StatusDone, Escalation: &Escalation{}},
			wantErr: "escalation text is empty",
		},
		{
			name:    "a hand-built result with a whitespace-only request creates none and is reported",
			result:  Result{Status: StatusDone, Escalation: &Escalation{Text: "  \n\t"}},
			wantErr: "escalation text is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			r := tt.result
			var err error
			if tt.raw != "" {
				r, err = Validate([]byte(tt.raw), nil, testBead)
			}
			// A host stops at the outbox it could not validate and applies
			// nothing.
			if err == nil {
				err = Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to name %q", err, tt.wantErr)
			}
			if len(store.calls) != 0 {
				t.Errorf("store calls = %#v, want no escalation bead created", store.calls)
			}
		})
	}
}

// TestNoBeadAccessApplyWritesTheTitleAndAcceptanceOfAValidatedOutbox: a
// file-mode seat reports a `gt bead update` through its outbox, and the host
// writes the title it decoded and refuses a rewritten acceptance in Apply's
// order, while ticks on unchanged acceptance text are written on the host's
// block (gt-pm55bt, gt-htwlio, gt-7r6ifm).
func TestNoBeadAccessApplyWritesTheTitleAndAcceptanceOfAValidatedOutbox(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want []storeCall
	}{
		{
			name: "the title is written and a rewritten acceptance refused",
			raw:  `{"bead_id": "gt-swfo9e", "status": "deferred", "title": "DISPROVEN: the retry resets", "acceptance": "- [ ] the refusal names the verb"}`,
			want: []storeCall{
				{op: "SetTitle", beadID: testBead, text: "DISPROVEN: the retry resets"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: replacedCriteria},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
		{
			name: "a tick on unchanged acceptance writes the host's block ticked",
			raw:  `{"bead_id": "gt-swfo9e", "status": "deferred", "acceptance": "## Acceptance\n- [ ] the first criterion\n- [x] the second criterion\n- [ ] the third criterion", "ticked_boxes": [0]}`,
			want: []storeCall{
				{op: "SetAcceptance", beadID: testBead, text: "## Acceptance\n- [x] the first criterion\n- [x] the second criterion\n- [ ] the third criterion"},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, err := Validate([]byte(tt.raw), nil, testBead)
			if err != nil {
				t.Fatalf("Validate() error = %v, want nil", err)
			}
			store := &fakeStore{}
			if err := Apply(store, testBead, testSeat, acceptance, r, originHoldsTheSubmission); err != nil {
				t.Fatalf("Apply() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(store.calls, tt.want) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.want)
			}
		})
	}
}

func TestApplyRefusedStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		result    Result
		wantErr   string
		wantCalls []storeCall
	}{
		{
			// A zero-value Result is what a host that skipped Validate hands
			// Apply; it must not read as a clean run with nothing written.
			name:    "the zero-value Result",
			result:  Result{},
			wantErr: `result status "" is neither "done" nor "deferred"`,
		},
		{
			name:    "a status the decoder never returns",
			result:  Result{Status: Status("closed")},
			wantErr: `result status "closed" is neither "done" nor "deferred"`,
		},
		{
			name:    "an unset status with other writes",
			result:  Result{Notes: "a note", Findings: []string{"a finding"}},
			wantErr: `result status "" is neither "done" nor "deferred"`,
			wantCalls: []storeCall{
				{op: "AppendNotes", beadID: testBead, text: "> a note"},
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "a finding"},
			},
		},
		{
			name:    "an unset status still raises the escalation, after it",
			result:  Result{Escalation: &Escalation{Text: "HELP: no status was set"}},
			wantErr: `result status "" is neither "done" nor "deferred"`,
			wantCalls: []storeCall{
				{op: "Escalate", beadID: testBead, author: testSeat.Actor, text: "HELP: no status was set"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			err := Apply(store, testBead, testSeat, acceptance, tt.result, originHoldsTheSubmission)
			if err == nil {
				t.Fatalf("Apply() = nil, want an error naming %s", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Apply() error = %q, want it to name %s", err, tt.wantErr)
			}
			if !reflect.DeepEqual(store.calls, tt.wantCalls) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.wantCalls)
			}
		})
	}
}

// TestNoBeadAccessApplyRefusesAnEmptyTitleOrAcceptance: Validate refuses both,
// and a hand-built Result must not write them either, because either write
// replaces what the bead has with nothing (gt-9smgr). The test is named inside
// the no-bead-access selection so the gate that runs those names runs it
// (gt-htwlio).
func TestNoBeadAccessApplyRefusesAnEmptyTitleOrAcceptance(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		result    Result
		wantErr   string
		wantCalls []storeCall
	}{
		{
			name:    "an empty title",
			result:  Result{Status: StatusDone, Title: strPtr("  ")},
			wantErr: "the result's title is empty",
		},
		{
			name:    "an empty acceptance",
			result:  Result{Status: StatusDone, Acceptance: strPtr("")},
			wantErr: "the criteria are not replaced",
		},
		{
			name:    "a tick into an empty acceptance writes no acceptance",
			result:  Result{Status: StatusDone, Acceptance: strPtr(""), Ticked: []int{0}},
			wantErr: "the criteria are not replaced",
		},
		{
			name:    "the writes after an empty acceptance are still made",
			result:  Result{Status: StatusDeferred, Acceptance: strPtr("\n"), Findings: []string{"a finding"}},
			wantErr: "the criteria are not replaced",
			wantCalls: []storeCall{
				{op: "AddComment", beadID: testBead, author: testSeat.Actor, text: "a finding"},
				{op: "SetStatus", beadID: testBead, status: "deferred"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStore{}
			err := Apply(store, testBead, testSeat, acceptance, tt.result, originHoldsTheSubmission)
			if err == nil {
				t.Fatalf("Apply() = nil, want an error naming %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Apply() error = %q, want it to name %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(store.calls, tt.wantCalls) {
				t.Errorf("Apply() calls = %#v, want %#v", store.calls, tt.wantCalls)
			}
		})
	}
}
