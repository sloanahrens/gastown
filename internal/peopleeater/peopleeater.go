// Package peopleeater reads the people-eater soft-cap status from GET /v1/status.
// The token travels only in the Authorization header and never appears in an error.
package peopleeater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxBodyBytes caps how much of a status response Fetch reads: 64 KiB.
const maxBodyBytes = 64 << 10

// unreachableAt is the consecutive-failure count that raises the unreachable alert.
const unreachableAt = 3

// Status is the people-eater soft-cap state for one month; the micros fields
// are in micro-dollars (one millionth of a dollar).
type Status struct {
	Month           string
	CommittedMicros int64
	SoftMicros      int64
	HardMicros      int64
	SoftReached     bool
}

// statusResponse is the GET /v1/status body; unknown keys are ignored.
type statusResponse struct {
	Month           string `json:"month"`
	CommittedMicros int64  `json:"committed_micros"`
	SoftMicros      int64  `json:"soft_micros"`
	HardMicros      int64  `json:"hard_micros"`
	SoftReached     bool   `json:"soft_reached"`
}

// Fetch reads the status at baseURL/v1/status with token as the bearer token. A
// nil client, an unparseable base URL, a transport or body read error, a non-200
// status, a body over 64 KiB, a body that does not parse or an empty month is an
// error. Fetch sets no deadline of its own: the caller's context bounds the call.
func Fetch(ctx context.Context, client *http.Client, baseURL, token string) (Status, error) {
	if client == nil {
		return Status{}, errors.New("peopleeater: nil http client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/status", nil)
	if err != nil {
		return Status{}, fmt.Errorf("peopleeater: build status request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return Status{}, fmt.Errorf("peopleeater: fetch status: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Status{}, fmt.Errorf("peopleeater: status endpoint answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return Status{}, fmt.Errorf("peopleeater: read status response: %w", err)
	}
	if len(data) > maxBodyBytes {
		return Status{}, fmt.Errorf("peopleeater: status response body exceeds %d bytes", maxBodyBytes)
	}
	var body statusResponse
	if err := json.Unmarshal(data, &body); err != nil {
		return Status{}, errors.New("peopleeater: parse status response: invalid JSON")
	}
	if body.Month == "" {
		return Status{}, errors.New("peopleeater: parse status response: empty month")
	}
	return Status{body.Month, body.CommittedMicros, body.SoftMicros, body.HardMicros, body.SoftReached}, nil
}

// Evaluate returns the alert lines for cur at consecutiveFailures; it is pure,
// and the unreachable alert fires on failure unreachableAt only.
func Evaluate(cur Status, consecutiveFailures int) []string {
	var alerts []string
	if consecutiveFailures == 0 && cur.SoftReached {
		alerts = append(alerts, fmt.Sprintf(
			"people-eater spend %s for %s has reached the soft threshold %s; the hard cap is %s",
			microDollars(cur.CommittedMicros), cur.Month, microDollars(cur.SoftMicros), microDollars(cur.HardMicros)))
	}
	if consecutiveFailures == unreachableAt {
		alerts = append(alerts, fmt.Sprintf(
			"people-eater status endpoint unreachable for %d consecutive checks", unreachableAt))
	}
	return alerts
}

// IsSoft reports whether line is the soft-threshold alert.
func IsSoft(line string) bool { return strings.Contains(line, "has reached the soft threshold") }

// IsUnreachable reports whether line is the status-endpoint unreachable alert.
func IsUnreachable(line string) bool { return strings.Contains(line, "status endpoint unreachable") }

// microDollars formats micro-dollars as dollars with cents truncated.
func microDollars(micros int64) string {
	sign := ""
	u := uint64(micros)
	if micros < 0 {
		sign = "-"
		u = uint64(-(micros + 1)) + 1
	}
	cents := u / 10000
	return fmt.Sprintf("%s$%d.%02d", sign, cents/100, cents%100)
}
