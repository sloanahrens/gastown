package resourcesampler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/session"
)

// seatPeakFiles are the cgroup files one seat's end read prints. memory.peak is
// the kernel's high-water mark and cpu.stat the CPU total the peak row carries;
// memory.max names the limit and memory.events the kill counters. The read is
// taken before the gateway deletes the seat's pod, so a 30 s sample cannot
// stand in for it (gt-7l5fbu, design B6).
var seatPeakFiles = []string{"cpu.stat", "memory.peak", "memory.max", "memory.events"}

// PeakRow is one row of bead-peaks.jsonl: the peak of a seat that ended. The
// peaks reader (internal/metrics/peaks.go) takes bead, ended_at, peak_mem_bytes,
// peak_cpu_pct and mem_limit_bytes; the other fields name the seat. A row whose
// bead is null names no landing, so the join passes it over.
type PeakRow struct {
	V             int      `json:"v"`
	Bead          *string  `json:"bead"`
	Rig           *string  `json:"rig"`
	Polecat       *string  `json:"polecat"`
	Sandbox       string   `json:"sandbox"`
	StartedAt     *string  `json:"started_at"`
	EndedAt       string   `json:"ended_at"`
	PeakMemBytes  int64    `json:"peak_mem_bytes"`
	PeakCPUPct    *float64 `json:"peak_cpu_pct"`
	MemLimitBytes *int64   `json:"mem_limit_bytes"`
	OOMKills      *int64   `json:"oom_kills"` // memory.events' oom_kill count; null when it has no readable line
	Source        string   `json:"source"`
}

// SeatPeakRow builds the bead-peaks row of a seat that has ended, from the text
// of one read of its peak files (the shape seatPeakFiles names). startedAt is
// the sandbox record's created_at and endedAt the time the read was taken, which
// becomes ended_at.
//
// The row is refused, not zeroed, when the seat's name is not a sandbox name,
// its end time is unset, or the read cannot be trusted: memory.peak and cpu.stat
// must each read as a value. A seat with no bead is written with a null bead.
// memory.max must print a limit or max, so an empty read is refused.
// peak_cpu_pct is the seat's CPU total as a percent of one core over its life;
// it is null when the start is unknown or the life is not positive.
func SeatPeakRow(seat Seat, startedAt, endedAt time.Time, text string) (PeakRow, error) {
	if seat.Name == "" {
		return PeakRow{}, errors.New("sandbox peak: the seat has no name")
	}
	if !validSeatName(seat.Name) {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat name %s is not a sandbox name", shorten(seat.Name))
	}
	if endedAt.IsZero() {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s has no end time", seat.Name)
	}
	sections, err := splitSeatPeak(text)
	if err != nil {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s: %w", seat.Name, err)
	}
	usage, err := parseUsageUsec(sections["cpu.stat"])
	if err != nil {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s: %w", seat.Name, err)
	}
	peak, err := parseCgroupBytes("memory.peak", sections["memory.peak"])
	if err != nil {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s: %w", seat.Name, err)
	}
	// parseMemoryMax reads an empty text as no limit, which is right for a file the
	// kernel does not publish but would make a seat with an unread limit unlimited.
	if strings.TrimSpace(sections["memory.max"]) == "" {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s: memory.max is empty, so the seat's limit is unknown", seat.Name)
	}
	limit, err := parseMemoryMax(sections["memory.max"])
	if err != nil {
		return PeakRow{}, fmt.Errorf("sandbox peak: seat %s: %w", seat.Name, err)
	}
	var started *string
	if !startedAt.IsZero() {
		formatted := startedAt.UTC().Format(tsLayout)
		started = &formatted
	}
	return PeakRow{
		V:             SchemaVersion,
		Bead:          optionalString(seat.Bead),
		Rig:           optionalString(seat.Rig),
		Polecat:       optionalString(seat.Polecat),
		Sandbox:       seat.Name,
		StartedAt:     started,
		EndedAt:       endedAt.UTC().Format(tsLayout),
		PeakMemBytes:  peak,
		PeakCPUPct:    seatLifetimeCPU(usage, startedAt, endedAt),
		MemLimitBytes: limit,
		OOMKills:      parseOOMKills(sections["memory.events"]),
		Source:        seatSource,
	}, nil
}

// seatLifetimeCPU is the seat's CPU total as a percent of one core over the
// seat's life, rounded to two places as the sampler rounds its percentages. A
// seat with no start, or an end that is not after its start, has no life to
// divide by, so the percent is null rather than a figure invented from it.
func seatLifetimeCPU(usageUsec int64, startedAt, endedAt time.Time) *float64 {
	if startedAt.IsZero() {
		return nil
	}
	life := endedAt.Sub(startedAt).Seconds()
	if life <= 0 {
		return nil
	}
	pct := math.Round(float64(usageUsec)/1e6/life*100*100) / 100
	return &pct
}

// parseOOMKills reads memory.events' oom_kill count: the seat's processes the
// kernel killed for memory. A missing line or one that is not a count is null,
// not an error, so the row keeps its peaks.
func parseOOMKills(text string) *int64 {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "oom_kill" {
			if kills, err := strconv.ParseInt(fields[1], 10, 64); err == nil && kills >= 0 {
				return &kills
			}
			return nil
		}
	}
	return nil
}

// splitSeatPeak splits a seat's peak read into its files' texts. The read has
// the shape seatReadArgv prints: a marker line naming each file in seatPeakFiles,
// the file's text, and the end marker. Each file must appear exactly once, and
// nothing may stand outside a section, so a read that is cut short or carries a
// file it did not ask for is refused rather than read.
func splitSeatPeak(text string) (map[string]string, error) {
	sections := make(map[string]string, len(seatPeakFiles))
	current := ""
	var body []string
	ended := false
	closeSection := func() {
		if current != "" {
			sections[current] = strings.Join(body, "\n")
		}
		current, body = "", nil
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		match := seatCgroupMarker.FindStringSubmatch(line)
		switch {
		case match == nil && ended:
			if strings.TrimSpace(line) != "" {
				return nil, errors.New("the read continues after its end marker")
			}
		case match == nil && current == "":
			if strings.TrimSpace(line) != "" {
				return nil, errors.New("the read starts before any file marker")
			}
		case match == nil:
			body = append(body, line)
		case ended:
			return nil, fmt.Errorf("the read prints %s after its end marker", shorten(match[1]))
		case match[1] == "end":
			closeSection()
			ended = true
		case !slices.Contains(seatPeakFiles, match[1]):
			return nil, fmt.Errorf("the read prints %s, which is not a peak file", shorten(match[1]))
		default:
			closeSection()
			if _, duplicate := sections[match[1]]; duplicate {
				return nil, fmt.Errorf("the read prints %s twice", shorten(match[1]))
			}
			current = match[1]
		}
	}
	closeSection()
	if !ended {
		return nil, errors.New("the read ends before its end marker")
	}
	for _, name := range seatPeakFiles {
		if _, ok := sections[name]; !ok {
			return nil, fmt.Errorf("the read prints no %s", name)
		}
	}
	return sections, nil
}

// seatPeaksFile is the peaks file's name under the town's resources directory,
// the file internal/metrics reads a bead's peak cells from
// (internal/metrics/peaks.go, readPeaks).
const seatPeaksFile = "bead-peaks.jsonl"

// seatPeakReadArgv is the command a seat's end read runs: a shell that prints
// each of the seat's peak files under the marker line splitSeatPeak reads it
// by, then the end marker. It has the shape seatReadArgv prints for a live
// seat's files, so a read cut short is refused here too; a file the kernel
// does not publish prints its marker and no text, which the row builder
// refuses where it needs a value.
func seatPeakReadArgv() []string {
	var script strings.Builder
	for _, name := range seatPeakFiles {
		fmt.Fprintf(&script, "printf '@@ %s @@\\n'\ncat %s/%s 2>/dev/null\nprintf '\\n'\n", name, seatCgroupRoot, name)
	}
	script.WriteString("printf '@@ end @@\\n'\n")
	return []string{"sh", "-c", script.String()}
}

// seatPeakMetricsDir is the town's metrics directory: the parent of the
// resources directory readPeaks finds bead-peaks.jsonl under
// (internal/metrics/peaks.go).
func seatPeakMetricsDir(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "metrics")
}

// appendSeatPeak appends row to bead-peaks.jsonl under metricsDir's resources
// subdirectory, as one whole JSON line, creating the directory and file when
// they are missing with the modes the metrics reader expects. It is the writer
// recordSeatPeak appends a seat's end row through (gt-wi50nw).
//
// An empty metricsDir is an error rather than an empty first path element,
// which would write the row into the caller's working directory. The row is
// encoded before the file is touched, so one that cannot become a line leaves
// no empty file behind.
func appendSeatPeak(metricsDir string, row PeakRow) error {
	if metricsDir == "" {
		return errors.New("sandbox peak: metrics directory is empty")
	}
	line, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("sandbox peak: encode row: %w", err)
	}
	dir := filepath.Join(metricsDir, rowsSubdir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("sandbox peak: rows directory: %w", err)
	}
	path := filepath.Join(dir, seatPeaksFile)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("sandbox peak: peaks file: %w", err)
	}
	defer file.Close()
	return appendLine(append(line, '\n'), file.Write)
}

// recordSeatPeak is the recorder a seat's end calls: it reads rec's seat peak
// files through exec, under the context session bounds the read with, builds
// the row and appends it to the town's bead-peaks.jsonl. It is linked into
// session.SeatPeakRecorder by init, because this package imports session and
// session cannot import it back.
//
// A read that fails writes no row and returns the failure; so does a text the
// row builder refuses, and a row that cannot be appended. The caller decides
// that none of these fails the seat's end.
func recordSeatPeak(ctx context.Context, townRoot string, exec session.SeatPeakExec, rec session.SandboxRecord, endedAt time.Time) error {
	if exec == nil {
		return errors.New("sandbox peak: no exec seam")
	}
	if townRoot == "" {
		return errors.New("sandbox peak: the town root is empty, so the row has no file to go to")
	}
	seat, err := seatFromRecord(rec)
	if err != nil {
		return fmt.Errorf("sandbox peak: %w", err)
	}
	stdout, _, err := exec.Exec(ctx, rec.Session, nil, seatPeakReadArgv(), nil)
	if err != nil {
		return fmt.Errorf("sandbox peak: seat %s: reading its peak files: %w", rec.Session, err)
	}
	row, err := SeatPeakRow(seat, rec.CreatedAt, endedAt, string(stdout))
	if err != nil {
		return err
	}
	return appendSeatPeak(seatPeakMetricsDir(townRoot), row)
}

// init links the recorder into the session package: session's seat end cannot
// import this package, which reads the sandbox registry through session.
func init() { session.SeatPeakRecorder = recordSeatPeak }
