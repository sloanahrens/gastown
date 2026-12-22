package peopleeater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrUnauthorized reports that people-eater refused the bearer token with HTTP 401 or 403.
// FetchProposals and PostDecision wrap it so the caller can tell a refused token from any
// other failure.
var ErrUnauthorized = errors.New("peopleeater: token refused")

// maxProposalsBodyBytes caps how much of a proposals response FetchProposals reads: 256 KiB.
const maxProposalsBodyBytes = 256 << 10

// Proposal is one proposal people-eater keeps for the operator. AmountMicros is 0 when
// the proposal names no amount.
type Proposal struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Text         string    `json:"text"`
	AmountMicros int64     `json:"amount_micros"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// FetchProposals reads the proposals at baseURL/v1/proposals with token as the bearer
// token. A nil client, an unparseable base URL, a transport or body read error, a
// non-200 status, a body over 256 KiB or a body parseProposals refuses is an error and
// returns a nil list. A 401 or 403 status wraps ErrUnauthorized. FetchProposals sets no
// deadline of its own: the caller's context bounds the call.
func FetchProposals(ctx context.Context, client *http.Client, baseURL, token string) ([]Proposal, error) {
	if client == nil {
		return nil, errors.New("peopleeater: nil http client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/proposals", nil)
	if err != nil {
		return nil, fmt.Errorf("peopleeater: build proposals request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("peopleeater: fetch proposals: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: proposals endpoint answered HTTP %d", ErrUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("peopleeater: proposals endpoint answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxProposalsBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("peopleeater: read proposals response: %w", err)
	}
	if len(data) > maxProposalsBodyBytes {
		return nil, fmt.Errorf("peopleeater: proposals response body exceeds %d bytes", maxProposalsBodyBytes)
	}
	return parseProposals(data)
}

// parseProposals decodes one proposals body. The body needs a proposals list, and each
// entry needs an id and a kind that are non-empty once trimmed. An empty list is a good
// answer and returns an empty, non-nil list.
func parseProposals(data []byte) ([]Proposal, error) {
	var body struct {
		Proposals *[]Proposal `json:"proposals"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, errors.New("peopleeater: parse proposals response: invalid JSON")
	}
	if body.Proposals == nil {
		return nil, errors.New("peopleeater: parse proposals response: no proposals list")
	}
	out := make([]Proposal, 0, len(*body.Proposals))
	for i, p := range *body.Proposals {
		if strings.TrimSpace(p.ID) == "" {
			return nil, fmt.Errorf("peopleeater: parse proposals response: proposal %d has an empty id", i)
		}
		if strings.TrimSpace(p.Kind) == "" {
			return nil, fmt.Errorf("peopleeater: parse proposals response: proposal %d has an empty kind", i)
		}
		out = append(out, p)
	}
	return out, nil
}
