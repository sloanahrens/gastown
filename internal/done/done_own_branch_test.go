package done

import (
	"errors"
	"testing"
	"time"
)

// fakeOwnBranchGit records CheckoutNewBranch calls and returns checkoutErr.
type fakeOwnBranchGit struct {
	checkoutErr error
	checkouts   []ownBranchCheckout
}

type ownBranchCheckout struct {
	name, startPoint string
}

func (f *fakeOwnBranchGit) CheckoutNewBranch(name, startPoint string) error {
	f.checkouts = append(f.checkouts, ownBranchCheckout{name: name, startPoint: startPoint})
	return f.checkoutErr
}

// ownBranchClock is fixed at 36^6 milliseconds, whose base-36 form is "1000000".
func ownBranchClock() time.Time {
	return time.UnixMilli(2176782336)
}

func TestOwnBranchFor_OtherSeatGetsOwnBranch(t *testing.T) {
	t.Parallel()
	g := &fakeOwnBranchGit{}
	got, err := ownBranchFor(g, "furiosa", "polecat/dementus/gt-x+abc", "gt-y", ownBranchClock)
	if err != nil {
		t.Fatalf("ownBranchFor: unexpected error: %v", err)
	}
	const want = "polecat/furiosa/gt-x+1000000"
	if got != want {
		t.Errorf("ownBranchFor returned %q, want %q", got, want)
	}
	wantCheckouts := []ownBranchCheckout{{name: want, startPoint: "HEAD"}}
	if len(g.checkouts) != len(wantCheckouts) || g.checkouts[0] != wantCheckouts[0] {
		t.Errorf("CheckoutNewBranch calls = %+v, want %+v", g.checkouts, wantCheckouts)
	}
}

func TestOwnBranchFor_LeavesBranchUnchanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		polecatName string
		branch      string
	}{
		{name: "seat's own branch", polecatName: "furiosa", branch: "polecat/furiosa/gt-x+abc"},
		{name: "branch that does not parse", polecatName: "furiosa", branch: "main"},
		{name: "crew branch", polecatName: "furiosa", branch: "crew/dementus/gt-x"},
		{name: "empty polecat name", polecatName: "", branch: "polecat/dementus/gt-x+abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := &fakeOwnBranchGit{}
			got, err := ownBranchFor(g, tt.polecatName, tt.branch, "gt-y", ownBranchClock)
			if err != nil {
				t.Fatalf("ownBranchFor: unexpected error: %v", err)
			}
			if got != tt.branch {
				t.Errorf("ownBranchFor returned %q, want the branch unchanged: %q", got, tt.branch)
			}
			if len(g.checkouts) != 0 {
				t.Errorf("CheckoutNewBranch calls = %+v, want none", g.checkouts)
			}
		})
	}
}

func TestOwnBranchFor_IssuelessBranchTakesArgumentIssue(t *testing.T) {
	t.Parallel()
	g := &fakeOwnBranchGit{}
	got, err := ownBranchFor(g, "furiosa", "polecat/dementus-abc", "gt-y", ownBranchClock)
	if err != nil {
		t.Fatalf("ownBranchFor: unexpected error: %v", err)
	}
	const want = "polecat/furiosa/gt-y+1000000"
	if got != want {
		t.Errorf("ownBranchFor returned %q, want %q", got, want)
	}
	if len(g.checkouts) != 1 || g.checkouts[0] != (ownBranchCheckout{name: want, startPoint: "HEAD"}) {
		t.Errorf("CheckoutNewBranch calls = %+v, want one call creating %q at HEAD", g.checkouts, want)
	}
}

func TestOwnBranchFor_FailedCheckoutWrapsCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("fatal: a branch named 'polecat/furiosa/gt-x+1000000' already exists")
	g := &fakeOwnBranchGit{checkoutErr: cause}
	got, err := ownBranchFor(g, "furiosa", "polecat/dementus/gt-x+abc", "gt-y", ownBranchClock)
	if err == nil {
		t.Fatalf("ownBranchFor returned %q with no error, want the checkout failure", got)
	}
	const wantMsg = "moving the work off polecat/dementus/gt-x+abc onto its own branch polecat/furiosa/gt-x+1000000: " +
		"fatal: a branch named 'polecat/furiosa/gt-x+1000000' already exists"
	if err.Error() != wantMsg {
		t.Errorf("error = %q, want %q", err.Error(), wantMsg)
	}
	if !errors.Is(err, cause) {
		t.Errorf("error %q does not wrap the checkout cause", err)
	}
	if got != "" {
		t.Errorf("ownBranchFor returned %q on failure, want empty", got)
	}
}
