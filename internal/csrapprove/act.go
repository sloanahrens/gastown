package csrapprove

import "context"

// API is the cluster seam Act calls for one request.
type API interface {
	List(ctx context.Context) ([]Request, error)
	Approve(ctx context.Context, name, reason string) error
	Deny(ctx context.Context, name, reason string) error
}

// Outcome is what Act did with one request and any error from its API call.
type Outcome struct {
	Name   string
	Action Action
	Reason string
	Err    error
}

const approveReason = "gt automatic renewal: requester, subject, signer, usages and lifetime verified"

// Act decides r and makes the one approve or deny call the decision asks for; it returns false with the zero Outcome when it makes no call.
func Act(ctx context.Context, api API, r Request) (Outcome, bool) {
	d := Decide(r)
	switch d.Action {
	case ActionApprove:
		err := api.Approve(ctx, r.Name, approveReason)
		return Outcome{Name: r.Name, Action: ActionApprove, Reason: approveReason, Err: err}, true
	case ActionDeny:
		err := api.Deny(ctx, r.Name, d.Reason)
		return Outcome{Name: r.Name, Action: ActionDeny, Reason: d.Reason, Err: err}, true
	}
	return Outcome{}, false
}
