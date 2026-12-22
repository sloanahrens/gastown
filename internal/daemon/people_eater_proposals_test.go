package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

var (
	errProposalsFetch  = errors.New("fetch down")
	errProposalsFile   = errors.New("file down")
	errProposalsSettle = errors.New("settle down")
)

func TestRunProposalsOrder(t *testing.T) {
	t.Parallel()
	list := []peopleeater.Proposal{{ID: "p1", Kind: "spend"}, {ID: "p2", Kind: "hire"}}
	var calls []string
	s := proposalSeams{
		fetch: func(context.Context, string) ([]peopleeater.Proposal, error) {
			calls = append(calls, "fetch")
			return list, nil
		},
		file: func(_ context.Context, ps []peopleeater.Proposal) error {
			calls = append(calls, "file")
			if !reflect.DeepEqual(ps, list) {
				t.Errorf("file got %+v; want the fetched list %+v", ps, list)
			}
			return nil
		},
		settle: func(_ context.Context, held map[string]bool) error {
			calls = append(calls, "settle")
			if want := map[string]bool{"p1": true, "p2": true}; !reflect.DeepEqual(held, want) {
				t.Errorf("settle(%v); want held %v", held, want)
			}
			return nil
		},
	}
	if err := runProposals(context.Background(), s, "token"); err != nil {
		t.Fatalf("runProposals() = %v; want nil", err)
	}
	if want := []string{"fetch", "file", "settle"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v; want %v", calls, want)
	}
}

func TestRunProposalsKeepsUnauthorized(t *testing.T) {
	t.Parallel()
	unauth := fmt.Errorf("%w: proposals endpoint answered HTTP 401", peopleeater.ErrUnauthorized)
	rows := []struct {
		name                      string
		fetchErr, fileErr, setErr error
	}{
		{name: "a fetch refusal keeps the typed refusal", fetchErr: unauth},
		{name: "a file refusal keeps the typed refusal", fileErr: unauth},
		{name: "a settle refusal keeps the typed refusal", setErr: unauth},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := proposalSeams{
				fetch: func(context.Context, string) ([]peopleeater.Proposal, error) {
					return []peopleeater.Proposal{{ID: "p1", Kind: "spend"}}, tc.fetchErr
				},
				file: func(context.Context, []peopleeater.Proposal) error {
					return tc.fileErr
				},
				settle: func(context.Context, map[string]bool) error {
					return tc.setErr
				},
			}
			if err := runProposals(context.Background(), s, "token"); !errors.Is(err, peopleeater.ErrUnauthorized) {
				t.Fatalf("runProposals() = %v; want it to wrap peopleeater.ErrUnauthorized", err)
			}
		})
	}
}

func TestRunProposalsErrors(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name                      string
		fetchErr, fileErr, setErr error
		wantFile, wantSettle      bool
		want                      string
	}{
		{"fetch failure stops the step", errProposalsFetch, nil, nil, false, false, "people_eater: proposals: fetch down"},
		{"failed file still settles", nil, errProposalsFile, nil, true, true, "people_eater: file proposals: file down"},
		{"failed settle is wrapped", nil, nil, errProposalsSettle, true, true, "people_eater: settle proposals: settle down"},
		{"file and settle errors are both returned", nil, errProposalsFile, errProposalsSettle, true, true,
			"people_eater: file proposals: file down\npeople_eater: settle proposals: settle down"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var files, settles int
			s := proposalSeams{
				fetch: func(context.Context, string) ([]peopleeater.Proposal, error) {
					return []peopleeater.Proposal{{ID: "p1", Kind: "spend"}}, tc.fetchErr
				},
				file: func(context.Context, []peopleeater.Proposal) error {
					files++
					return tc.fileErr
				},
				settle: func(context.Context, map[string]bool) error {
					settles++
					return tc.setErr
				},
			}
			err := runProposals(context.Background(), s, "token")
			if (files > 0) != tc.wantFile || (settles > 0) != tc.wantSettle {
				t.Fatalf("file called = %t, settle called = %t; want %t and %t", files > 0, settles > 0, tc.wantFile, tc.wantSettle)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("runProposals() = %q; want %q", got, tc.want)
			}
			for _, e := range []error{tc.fetchErr, tc.fileErr, tc.setErr} {
				if e != nil && !errors.Is(err, e) {
					t.Fatalf("runProposals() = %v; want it to wrap %v", err, e)
				}
			}
		})
	}
}
