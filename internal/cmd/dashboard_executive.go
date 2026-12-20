package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

// executiveFetch reads the weekly report with the people_eater block the patrol
// uses, so the executive page and the patrol share one URL and token file.
// No error holds the token.
func executiveFetch(townRoot string, client *http.Client, readFile func(string) ([]byte, error)) func(ctx context.Context) (peopleeater.Weekly, error) {
	return func(ctx context.Context) (peopleeater.Weekly, error) {
		cfg, err := config.LoadDaemonPatrolConfig(config.DaemonPatrolConfigPath(townRoot))
		if err != nil {
			return peopleeater.Weekly{}, fmt.Errorf("reading daemon patrol config: %w", err)
		}
		var block *config.PeopleEaterConfig
		if cfg.Patrols != nil {
			block = cfg.Patrols.PeopleEater
		}
		if block == nil || block.URL == "" || !block.Enabled {
			return peopleeater.Weekly{}, errors.New("people_eater patrol is not configured")
		}
		// The loader refuses a relative token_file, so a path error is joined, never dropped.
		tokenFile, pathErr := block.ParseTokenFile()
		data, readErr := readFile(tokenFile)
		if err := errors.Join(pathErr, readErr); err != nil {
			return peopleeater.Weekly{}, fmt.Errorf("reading people_eater token: %w", err)
		}
		return peopleeater.FetchWeekly(ctx, client, block.URL, strings.TrimSpace(string(data)))
	}
}

// withExecutive returns cfg with Executive reading through r, so the hub polls the weekly report.
func withExecutive(cfg dashboard.Config, r *dashboard.ExecutiveReader) dashboard.Config {
	cfg.Executive = func(ctx context.Context) *dashboard.Executive { return r.Read(ctx) }
	return cfg
}
