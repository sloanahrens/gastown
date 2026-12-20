package csrapprove

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/steveyegge/gastown/internal/deployercred"
)

const listPath = "/apis/certificates.k8s.io/v1/certificatesigningrequests"

// Doer sends one HTTP request.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client lists and settles CertificateSigningRequests on a cluster API.
type Client struct {
	Base  string
	Token func() (string, error)
	HTTP  Doer
	// marshal encodes the PUT body; nil means json.Marshal. Tests set it to reach the encode failure.
	marshal func(any) ([]byte, error)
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

// Approve appends an Approved condition, with reason as its message, to a renewable request.
func (c Client) Approve(ctx context.Context, name, reason string) error {
	return c.settle(ctx, name, "Approved", reason)
}

// Deny appends a Denied condition, with reason as its message, to a renewable request.
func (c Client) Deny(ctx context.Context, name, reason string) error {
	return c.settle(ctx, name, "Denied", reason)
}

// settle reads a renewable request, appends one condition and PUTs the whole
// object to its approval subresource. The resourceVersion in the body makes
// the PUT fail with 409 when the request changed since the read.
func (c Client) settle(ctx context.Context, name, condType, reason string) error {
	// The name is checked before it reaches the path, so no other request is made.
	if name != string(deployercred.IdentityApply) && name != string(deployercred.IdentityOps) {
		return errors.New("not a renewable identity name")
	}
	path := listPath + "/" + name
	raw, err := c.send(ctx, "get signing request", http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	// Decoding into a map keeps the fields this client does not name.
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("get signing request: decode body")
	}
	status, ok := obj["status"].(map[string]any)
	conds, condsOK := status["conditions"].([]any)
	if !ok || (status["conditions"] != nil && !condsOK) {
		return errors.New("get signing request: no status conditions list")
	}
	status["conditions"] = append(conds, map[string]any{"type": condType, "status": "True", "reason": "GtAutomaticRenewal", "message": reason})
	encode := c.marshal
	if encode == nil {
		encode = json.Marshal
	}
	body, err := encode(obj)
	if err != nil {
		return errors.New("put approval: encode request")
	}
	_, err = c.send(ctx, "put approval", http.MethodPut, path+"/approval", body)
	return err
}

// send makes one authenticated request and returns the body of its 200
// response. call names the request in every error; no error carries the
// token, the URL or a response body.
func (c Client) send(ctx context.Context, call, method, path string, body []byte) ([]byte, error) {
	token, err := c.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: read token: %w", call, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%s: build request", call)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	// The transport error can quote the URL, which holds Base.
	if err != nil {
		return nil, fmt.Errorf("%s: send request", call)
	}
	defer func() { _ = resp.Body.Close() }()
	// A 409 means the PUT's resourceVersion is stale; a GET never reports one.
	if resp.StatusCode == http.StatusConflict && method == http.MethodPut {
		return nil, fmt.Errorf("%s: signing request changed since it was read (status 409)", call)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", call, resp.StatusCode)
	}
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: read body", call)
	}
	return out, nil
}
