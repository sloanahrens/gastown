// Package csrapprove decides what the in-cluster renewal approver does with a
// CertificateSigningRequest.
package csrapprove

import (
	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// Request is a CertificateSigningRequest as the Kubernetes API returns it.
type Request struct {
	Name                             string
	Username                         string
	SignerName                       string
	Usages                           []string
	ExpirationSeconds                int64
	Request                          string
	Approved, Denied, Failed, Issued bool
}

// Action is what the approver does with a request.
type Action string

const (
	// ActionSkip leaves a request the approver does not own untouched.
	ActionSkip Action = "skip"
	// ActionApprove approves the request.
	ActionApprove Action = "approve"
	// ActionDeny denies the request.
	ActionDeny Action = "deny"
)

// Decision is the approver's action on a request and why.
type Decision struct {
	Action Action
	Reason string
}

// Decide returns the approver's decision on r.
func Decide(r Request) Decision {
	// Only these two identities renew themselves (hq-ens1z); the approver
	// never denies a request it does not own.
	if r.Name != string(deployercred.IdentityApply) && r.Name != string(deployercred.IdentityOps) {
		return Decision{ActionSkip, "not a renewable identity name"}
	}
	if r.Approved || r.Denied || r.Failed || r.Issued {
		return Decision{ActionSkip, "already settled"}
	}
	if r.Username != r.Name {
		return Decision{ActionDeny, "the requester is not the identity"}
	}
	// The approver's RBAC cannot bound the subject, so the reissue verb's
	// request checks are the whole defense against another subject, signer,
	// usage or lifetime.
	if _, err := deployerreissue.ValidateSpec(deployercred.Identity(r.Name), r.SignerName, r.Usages, r.ExpirationSeconds, r.Request); err != nil {
		return Decision{ActionDeny, "request refused: " + err.Error()}
	}
	return Decision{ActionApprove, "the requester is the identity"}
}
