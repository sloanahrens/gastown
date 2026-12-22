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
	errProposalsDecide = errors.New("decide down")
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
		decide: func(_ context.Context, token string, held map[string]bool) error {
			calls = append(calls, "decide")
			if want := map[string]bool{"p1": true, "p2": true}; token != "token" || !reflect.DeepEqual(held, want) {
				t.Errorf("decide(%q, %v); want token and held %v", token, held, want)
			}
			return nil
		},
	}
	if err := runProposals(context.Background(), s, "token"); err != nil {
		t.Fatalf("runProposals() = %v; want nil", err)
	}
	if want := []string{"fetch", "file", "decide"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v; want %v", calls, want)
	}
}

func TestRunProposalsKeepsUnauthorized(t *testing.T) {
	t.Parallel()
	unauth := fmt.Errorf("%w: proposals endpoint answered HTTP 401", peopleeater.ErrUnauthorized)
	rows := []struct {
		name                      string
		fetchErr, fileErr, decErr error
	}{
		{name: "a fetch refusal keeps the typed refusal", fetchErr: unauth},
		{name: "a file refusal keeps the typed refusal", fileErr: unauth},
		{name: "a decide refusal keeps the typed refusal", decErr: unauth},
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
				decide: func(context.Context, string, map[string]bool) error {
					return tc.decErr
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
		name                         string
		fetchErr, fileErr, decideErr error
		wantFile, wantDecide         bool
		want                         string
	}{
		{"fetch failure stops the step", errProposalsFetch, nil, nil, false, false, "people_eater: proposals: fetch down"},
		{"failed file still decides", nil, errProposalsFile, nil, true, true, "people_eater: file proposals: file down"},
		{"failed decide is wrapped", nil, nil, errProposalsDecide, true, true, "people_eater: decide proposals: decide down"},
		{"file and decide errors are both returned", nil, errProposalsFile, errProposalsDecide, true, true,
			"people_eater: file proposals: file down\npeople_eater: decide proposals: decide down"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var files, decides int
			s := proposalSeams{
				fetch: func(context.Context, string) ([]peopleeater.Proposal, error) {
					return []peopleeater.Proposal{{ID: "p1", Kind: "spend"}}, tc.fetchErr
				},
				file: func(context.Context, []peopleeater.Proposal) error {
					files++
					return tc.fileErr
				},
				decide: func(context.Context, string, map[string]bool) error {
					decides++
					return tc.decideErr
				},
			}
			err := runProposals(context.Background(), s, "token")
			if (files > 0) != tc.wantFile || (decides > 0) != tc.wantDecide {
				t.Fatalf("file called = %t, decide called = %t; want %t and %t", files > 0, decides > 0, tc.wantFile, tc.wantDecide)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("runProposals() = %q; want %q", got, tc.want)
			}
			for _, e := range []error{tc.fetchErr, tc.fileErr, tc.decideErr} {
				if e != nil && !errors.Is(err, e) {
					t.Fatalf("runProposals() = %v; want it to wrap %v", err, e)
				}
			}
		})
	}
}
