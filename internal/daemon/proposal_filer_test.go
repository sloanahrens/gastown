package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// fakeProposalFiler records the calls fileProposals makes as [title, description].
// listErr fails filedProposalIDs; fileErr fails fileProposal for the bead titled
// failTitle.
type fakeProposalFiler struct {
	filed     map[string]bool
	listErr   error
	failTitle string
	fileErr   error
	listed    bool
	created   [][2]string
	nextID    int
}

func (f *fakeProposalFiler) filedProposalIDs(context.Context) (map[string]bool, error) {
	f.listed = true
	return f.filed, f.listErr
}

func (f *fakeProposalFiler) fileProposal(_ context.Context, title, description string) (string, error) {
	f.created = append(f.created, [2]string{title, description})
	if f.fileErr != nil && title == f.failTitle {
		return "", f.fileErr
	}
	f.nextID++
	return fmt.Sprintf("hq-new-%d", f.nextID), nil
}

func TestFileProposals(t *testing.T) {
	t.Parallel()
	boom := errors.New("bd create failed")
	pa := peopleeater.Proposal{ID: "p-a", Kind: "email", Text: "Hello."}
	pb := peopleeater.Proposal{ID: "p-b", Kind: "refund", Text: "Refund."}
	old := peopleeater.Proposal{ID: "p-old", Kind: "email", Text: "Old."}
	empty := peopleeater.Proposal{Kind: "email", Text: "No id."}
	// text is the call fileProposals must make for p: the text ProposalBeadText returns.
	text := func(p peopleeater.Proposal) [2]string {
		title, description := peopleeater.ProposalBeadText(p)
		return [2]string{title, description}
	}
	tests := []struct {
		name          string
		filer         *fakeProposalFiler
		ps            []peopleeater.Proposal
		wantIDs       []string
		wantCalls     [][2]string
		wantList      bool
		wantErrIs     error
		wantErrPrefix string
	}{
		{name: "files unfiled proposals in order and skips filed and repeated ids",
			filer:     &fakeProposalFiler{filed: map[string]bool{"p-old": true}},
			ps:        []peopleeater.Proposal{pa, old, pb, pa},
			wantIDs:   []string{"hq-new-1", "hq-new-2"},
			wantCalls: [][2]string{text(pa), text(pb)},
			wantList:  true},
		{name: "a proposal with an empty id is skipped",
			filer:     &fakeProposalFiler{},
			ps:        []peopleeater.Proposal{empty, pa},
			wantIDs:   []string{"hq-new-1"},
			wantCalls: [][2]string{text(pa)},
			wantList:  true},
		{name: "an empty list returns nil without listing or filing", filer: &fakeProposalFiler{}},
		{name: "a failed list files nothing",
			filer:         &fakeProposalFiler{listErr: boom},
			ps:            []peopleeater.Proposal{pa},
			wantList:      true,
			wantErrIs:     boom,
			wantErrPrefix: "proposal_filer: list filed proposals:"},
		{name: "a failed file keeps the next proposal and names its id",
			filer:         &fakeProposalFiler{failTitle: text(pa)[0], fileErr: boom},
			ps:            []peopleeater.Proposal{pa, pb},
			wantIDs:       []string{"hq-new-1"},
			wantCalls:     [][2]string{text(pa), text(pb)},
			wantList:      true,
			wantErrIs:     boom,
			wantErrPrefix: "proposal_filer: file p-a:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ids, err := fileProposals(context.Background(), tc.filer, tc.ps)
			if !reflect.DeepEqual(ids, tc.wantIDs) {
				t.Errorf("fileProposals ids = %q; want %q", ids, tc.wantIDs)
			}
			if !reflect.DeepEqual(tc.filer.created, tc.wantCalls) {
				t.Errorf("fileProposal calls = %q; want %q", tc.filer.created, tc.wantCalls)
			}
			if tc.filer.listed != tc.wantList {
				t.Errorf("filedProposalIDs called = %t; want %t", tc.filer.listed, tc.wantList)
			}
			if (err == nil) != (tc.wantErrIs == nil) || (err != nil && !errors.Is(err, tc.wantErrIs)) {
				t.Fatalf("fileProposals error = %v; want one wrapping %v", err, tc.wantErrIs)
			}
			if err != nil && !strings.HasPrefix(err.Error(), tc.wantErrPrefix) {
				t.Errorf("fileProposals error = %q; want prefix %q", err, tc.wantErrPrefix)
			}
		})
	}
}
