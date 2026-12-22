package peopleeater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrSettled reports that the proposal is no longer held, so the decision was not recorded.
var ErrSettled = errors.New("peopleeater: proposal is not held")

// maxDecisionBodyBytes caps how much of a decision response PostDecision reads before it
// closes the body: 4 KiB. The body is discarded and never put in an error.
const maxDecisionBodyBytes = 4 << 10

// PostDecision records decision, which must be approved or rejected, on the held proposal id
// at baseURL/v1/proposals/<id>/decision with token as the bearer token. A 404 or 409 answer
// wraps ErrSettled; a 401 or 403 answer wraps ErrUnauthorized. Any other non-200 answer, a nil
// client, an unparseable base URL, a transport error, an empty id or any other decision is an
// error that wraps neither. PostDecision sets no deadline of its own: the caller's context
// bounds the call.
func PostDecision(ctx context.Context, client *http.Client, baseURL, token, id, decision string) error {
	if decision != "approved" && decision != "rejected" {
		return fmt.Errorf("peopleeater: decision %q is not approved or rejected", decision)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("peopleeater: proposal id is empty")
	}
	if client == nil {
		return errors.New("peopleeater: nil http client")
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/v1/proposals/" + url.PathEscape(id) + "/decision"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(decisionBody(decision)))
	if err != nil {
		return fmt.Errorf("peopleeater: build decision request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("peopleeater: post decision: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	// The status already decides the result; a read error here only costs connection reuse.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDecisionBodyBytes))
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound, http.StatusConflict:
		return fmt.Errorf("%w: HTTP %d", ErrSettled, resp.StatusCode)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: decision endpoint answered HTTP %d", ErrUnauthorized, resp.StatusCode)
	default:
		return fmt.Errorf("peopleeater: decision endpoint answered HTTP %d", resp.StatusCode)
	}
}

// decisionBody returns the JSON body {"decision":"<decision>"}. The caller has checked that
// decision is one of two fixed words, so Marshal cannot fail; a failure is a bug, not a refusal.
func decisionBody(decision string) []byte {
	body, err := json.Marshal(struct {
		Decision string `json:"decision"`
	}{decision})
	if err != nil {
		panic(err)
	}
	return body
}
