package openshellprov

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

// NewRun builds the run the command makes from its host, its parsed options and
// the paths it resolved. Progress lines go to out and errors to errw.
func NewRun(h Host, opts Options, paths Paths, out, errw io.Writer) *Run {
	run := &Run{
		Client: Client{Run: h.Exec, Gateway: opts.Gateway},
		Gt:     Gt{Run: h.Exec, Gateway: opts.Gateway, Err: errw},
		Paths:  paths,
		Files:  h.Files,
		Env:    h.Env(),
		Seats:  opts.Seats,
		Out:    out,
		Err:    errw,
	}
	run.AllSeats = opts.AllSeats
	return run
}

// Execute runs the whole import in the script's order. The --all-seats names are
// listed first, so a refused listing changes nothing. The gateway endpoint is
// checked next, so a gateway gt refuses is left untouched; then the profiles are
// imported; then the deepseek and forgejo-polecat providers are created; then a
// provider for each seat.
func (r *Run) Execute() error {
	seats := r.Seats
	if r.AllSeats {
		names, err := r.allSeatNames()
		if err != nil {
			return err
		}
		seats = names
	}
	if err := r.Gt.CheckEndpoint(); err != nil {
		return err
	}
	if err := r.ImportProfiles(); err != nil {
		return err
	}
	if err := r.CreateProvider("deepseek", "deepseek-claude", filepath.Join(r.Paths.ConfigDir, "deepseek.env"), "DEEPSEEK_API_KEY", "ANTHROPIC_AUTH_TOKEN"); err != nil {
		return err
	}
	if err := r.CreateProvider("forgejo-polecat", "forgejo-polecat", filepath.Join(r.Paths.ConfigDir, "forgejo-polecat.env"), "FORGEJO_TOKEN", "FORGEJO_TOKEN"); err != nil {
		return err
	}
	return r.CreateSeatProviders(seats)
}

// allSeatNames returns the sorted names of the forgejo-seat-NAME.env files in the
// config directory, each checked by the --seat validation.
func (r *Run) allSeatNames() ([]string, error) {
	entries, err := r.Files.ReadDir(r.Paths.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("%s: reading %s for --all-seats: %w", Name, r.Paths.ConfigDir, err)
	}
	var names []string
	for _, entry := range entries {
		file := entry.Name()
		if !strings.HasPrefix(file, seatProviderPrefix) || !strings.HasSuffix(file, ".env") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(file, seatProviderPrefix), ".env")
		if err := validateSeatName(name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: no %sNAME.env file in %s, so --all-seats has no seat to create", Name, seatProviderPrefix, r.Paths.ConfigDir)
	}
	slices.Sort(names)
	return names, nil
}
