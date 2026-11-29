package cmd

import "time"

// jevDatasetWindow is how far back the hourly dataset refresh reads: the last
// 30 days, which keeps the hour's export small.
const jevDatasetWindow = 30 * 24 * time.Hour

// jevDatasetAllTimeEvery is the age at which the hourly refresh exports all
// time instead, so a dataset's full history is rebuilt once a week.
const jevDatasetAllTimeEvery = 7 * 24 * time.Hour

// jevDatasetFrom picks the window for the hour's dataset refresh from the time
// of the last all-time export: the zero time, meaning all time, while no
// all-time export has ever run (a zero lastAllTime is older than any week) or
// the last one is more than jevDatasetAllTimeEvery old; now minus
// jevDatasetWindow otherwise. A lastAllTime after now counts as fresh, so the
// hour reads the 30-day window rather than an all-time one.
func jevDatasetFrom(now, lastAllTime time.Time) time.Time {
	if now.Sub(lastAllTime) > jevDatasetAllTimeEvery {
		return time.Time{}
	}
	return now.Add(-jevDatasetWindow)
}
