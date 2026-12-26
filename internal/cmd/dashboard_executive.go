package cmd

import (
	"context"
	"errors"
	"io/fs"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// executiveFetch reads the weekly report the daemon recorded under townRoot. The
// dashboard pod holds no people_eater token, so it reads the file rather than call
// the service.
func executiveFetch(townRoot string) func(ctx context.Context) (peopleeater.WeeklyRecord, error) {
	return func(context.Context) (peopleeater.WeeklyRecord, error) {
		rec, err := peopleeater.ReadWeekly(townRoot)
		if errors.Is(err, fs.ErrNotExist) {
			return peopleeater.WeeklyRecord{}, errors.New("no weekly report recorded yet")
		}
		return rec, err
	}
}

// withExecutive returns cfg with Executive reading through r, so the hub polls the weekly report.
func withExecutive(cfg dashboard.Config, r *dashboard.ExecutiveReader) dashboard.Config {
	cfg.Executive = func(ctx context.Context) *dashboard.Executive { return r.Read(ctx) }
	return cfg
}
