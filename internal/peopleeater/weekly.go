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

// maxWeeklyBodyBytes caps how much of a weekly response FetchWeekly reads: 256 KiB.
const maxWeeklyBodyBytes = 256 << 10

type Weekly struct {
	Month           string       `json:"month"`
	CommittedMicros int64        `json:"committed_micros"`
	CapMicros       int64        `json:"cap_micros"`
	Drafts          WeeklyDrafts `json:"drafts"`
	Scores          WeeklyScores `json:"scores"`
	Cards           WeeklyCards  `json:"cards"`
}
type WeeklyDrafts struct {
	Week   string        `json:"week"`
	Drafts []WeeklyDraft `json:"drafts"`
}
type WeeklyDraft struct {
	Platform string `json:"platform"`
	Text     string `json:"text"`
	Source   string `json:"source"`
}
type WeeklyScores struct {
	Week  string       `json:"week"`
	Ideas []WeeklyIdea `json:"ideas"`
}
type WeeklyIdea struct {
	Idea  WeeklyIdeaText `json:"idea"`
	Sheet *WeeklySheet   `json:"sheet"`
	Err   string         `json:"error"`
}
type WeeklyIdeaText struct {
	Title string `json:"Title"`
	Link  string `json:"Link"`
}
type WeeklySheet struct {
	Lean string `json:"lean"`
}
type WeeklyCards struct {
	Held     []WeeklyCard `json:"held"`
	Approved int          `json:"approved"`
	Rejected int          `json:"rejected"`
}
type WeeklyCard struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// FetchWeekly reads the weekly report at baseURL/v1/weekly with token as the bearer token. A
// nil client, an unparseable base URL, a transport or body read error, a non-200
// status, a body over 256 KiB or a body parseWeekly refuses is an error. FetchWeekly
// sets no deadline of its own: the caller's context bounds the call.
func FetchWeekly(ctx context.Context, client *http.Client, baseURL, token string) (Weekly, error) {
	if client == nil {
		return Weekly{}, errors.New("peopleeater: nil http client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/weekly", nil)
	if err != nil {
		return Weekly{}, fmt.Errorf("peopleeater: build weekly request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return Weekly{}, fmt.Errorf("peopleeater: fetch weekly: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Weekly{}, fmt.Errorf("peopleeater: weekly endpoint answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWeeklyBodyBytes+1))
	if err != nil {
		return Weekly{}, fmt.Errorf("peopleeater: read weekly response: %w", err)
	}
	if len(data) > maxWeeklyBodyBytes {
		return Weekly{}, fmt.Errorf("peopleeater: weekly response body exceeds %d bytes", maxWeeklyBodyBytes)
	}
	return parseWeekly(data)
}

// parseWeekly decodes one weekly body; Title and Link match in either case.
func parseWeekly(data []byte) (Weekly, error) {
	var w Weekly
	if err := json.Unmarshal(data, &w); err != nil {
		return Weekly{}, errors.New("peopleeater: parse weekly response: invalid JSON")
	}
	if w.Month == "" {
		return Weekly{}, errors.New("peopleeater: parse weekly response: empty month")
	}
	if w.CapMicros <= 0 {
		return Weekly{}, errors.New("peopleeater: parse weekly response: cap_micros not positive")
	}
	if w.CommittedMicros < 0 {
		return Weekly{}, errors.New("peopleeater: parse weekly response: committed_micros negative")
	}
	return w, nil
}
