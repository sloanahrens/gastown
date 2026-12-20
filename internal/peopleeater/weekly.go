package peopleeater

import (
	"encoding/json"
	"errors"
)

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
