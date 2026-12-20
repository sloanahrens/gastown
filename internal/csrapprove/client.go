package csrapprove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

const listPath = "/apis/certificates.k8s.io/v1/certificatesigningrequests"

// Doer sends one HTTP request.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client lists CertificateSigningRequests from a cluster API.
type Client struct {
	Base  string
	Token func() (string, error)
	HTTP  Doer
}

// List returns the cluster's CertificateSigningRequests, refusing a paged list.
func (c Client) List(ctx context.Context) ([]Request, error) {
	token, err := c.Token()
	if err != nil {
		return nil, fmt.Errorf("read token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+listPath, nil)
	if err != nil {
		return nil, errors.New("build list request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	// The transport error can quote the URL, which holds Base.
	if err != nil {
		return nil, errors.New("send list request")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list signing requests: status %d", resp.StatusCode)
	}
	// The Kubernetes keys differ only in case, which encoding/json matches.
	var list struct {
		Metadata struct{ Continue string }
		Items    []struct {
			Metadata struct{ Name string }
			Spec     struct {
				Username, SignerName, Request string
				Usages                        []string
				ExpirationSeconds             int64
			}
			Status struct {
				Conditions  []struct{ Type, Status string }
				Certificate string
			}
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, errors.New("decode signing request list")
	}
	if list.Metadata.Continue != "" {
		return nil, errors.New("signing request list is paged")
	}
	out := make([]Request, 0, len(list.Items))
	for _, it := range list.Items {
		r := Request{Name: it.Metadata.Name, Username: it.Spec.Username, SignerName: it.Spec.SignerName,
			Usages: it.Spec.Usages, ExpirationSeconds: it.Spec.ExpirationSeconds, Request: it.Spec.Request,
			Issued: it.Status.Certificate != ""}
		for _, cond := range it.Status.Conditions {
			if cond.Status != "True" {
				continue
			}
			r.Approved = r.Approved || cond.Type == "Approved"
			r.Denied = r.Denied || cond.Type == "Denied"
			r.Failed = r.Failed || cond.Type == "Failed"
		}
		out = append(out, r)
	}
	return out, nil
}
