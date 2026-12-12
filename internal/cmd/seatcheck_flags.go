package cmd

import (
	"fmt"
	"time"
)

// parseSeatCheckTimes refuses the report command's --since or --switch value
// unless it is RFC3339, naming the bad flag and value.
func parseSeatCheckTimes(since, switchAt string) (time.Time, time.Time, error) {
	sinceTime, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("--since %q is not an RFC3339 time: %w", since, err)
	}
	switchTime, err := time.Parse(time.RFC3339, switchAt)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("--switch %q is not an RFC3339 time: %w", switchAt, err)
	}
	return sinceTime, switchTime, nil
}
