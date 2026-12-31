package dashboard

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// spendHours is how many whole hours the hourly spend chart draws.
const spendHours = 24

// spendLedgerLayout is the form the spend watcher writes each ledger row's
// time in: naive local time, to the second.
const spendLedgerLayout = "2006-01-02T15:04:05"

// spendLedgerLineMax bounds one ledger line the reader keeps. A longer line is
// counted as malformed and its tail discarded, so one line cannot grow the read
// without limit.
const spendLedgerLineMax = 64 << 10

// SpendHour is one hour of DeepSeek spend read from the balance ledger: how
// far the balance fell over the hour's samples, and how many samples the hour
// holds. An hour with no sample is a gap, not zero spend, so Samples is what
// tells them apart.
type SpendHour struct {
	Start   time.Time `json:"start"`
	Spent   float64   `json:"spent"`
	Samples int       `json:"samples"`
}

// BalancePoint is one balance reading in a series ordered oldest first: when it
// was taken and what the balance was.
type BalancePoint struct {
	At      time.Time
	Balance float64
}

// ReadSpendHours reads the balance ledger at path and returns the last
// spendHours whole hours ending with now's local hour, oldest first, and how many
// malformed lines it skipped. A missing ledger is no samples, so every hour is a
// gap; a row that does not parse is skipped and counted, as the spend tool skips
// it.
func ReadSpendHours(path string, now time.Time) ([]SpendHour, int, error) {
	samples, skipped, err := readBalanceSamples(path)
	if err != nil {
		return nil, 0, err
	}
	return SpendHoursOf(samples, now), skipped, nil
}

// SpendHoursOf buckets the oldest-first points into the last spendHours
// local-time hours ending with now's hour, counting a balance fall in the later
// point's hour, adding no spend for a rise and netting it against no later fall,
// and leaving an hour with no point at zero samples.
func SpendHoursOf(points []BalancePoint, now time.Time) []SpendHour {
	hours := spendHourBuckets(now.In(time.Local))
	for i, s := range points {
		b := hourBucket(hours, s.At)
		if b >= 0 {
			hours[b].Samples++
		}
		if i == 0 {
			continue
		}
		fall := points[i-1].Balance - s.Balance
		if b >= 0 && fall > 0 {
			hours[b].Spent += fall
		}
	}
	return hours
}

// spendHourBuckets is the last spendHours local hours ending with now's hour, each
// starting on the hour as the local clock reads it.
func spendHourBuckets(now time.Time) []SpendHour {
	y, m, d := now.Date()
	h := now.Hour()
	hours := make([]SpendHour, spendHours)
	for i := range hours {
		hours[i].Start = time.Date(y, m, d, h-spendHours+1+i, 0, 0, 0, time.Local)
	}
	return hours
}

// hourBucket is the index of the hour that holds at, or -1 when at falls outside
// every hour. The hours run from each Start to the next, the last to the hour
// after now.
func hourBucket(hours []SpendHour, at time.Time) int {
	for i := range hours {
		end := time.Time{}
		if i+1 < len(hours) {
			end = hours[i+1].Start
		} else {
			end = hours[i].Start.Add(time.Hour)
		}
		if !at.Before(hours[i].Start) && at.Before(end) {
			return i
		}
	}
	return -1
}

// readBalanceSamples parses the ledger's rows in file order and counts the
// malformed ones. A missing file is no rows.
func readBalanceSamples(path string) ([]BalancePoint, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("spend ledger: %w", err)
	}
	defer f.Close()
	// A reader, not a scanner: a scanner stops at its token limit. A line longer
	// than the buffer is malformed here, and the rest of it is discarded.
	r := bufio.NewReaderSize(f, spendLedgerLineMax)
	skipped := 0
	var out []BalancePoint
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			skipped++
			err = discardLine(r)
		} else {
			text := strings.TrimRight(string(line), "\r\n")
			if s, ok := parseBalanceSample(text); ok {
				out = append(out, s)
			} else if strings.TrimSpace(text) != "" {
				skipped++
			}
		}
		if errors.Is(err, io.EOF) {
			return out, skipped, nil
		}
		if err != nil {
			return nil, 0, fmt.Errorf("spend ledger: %w", err)
		}
	}
}

// discardLine drops the rest of the current line: it reads until a newline, end
// of file, or a read error, and returns the error that ended it (nil at a
// newline).
func discardLine(r *bufio.Reader) error {
	for {
		_, err := r.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

// parseBalanceSample reads one ledger row: a local timestamp, then
// balance=<amount> and the optional grant tail. A row without a balance is not
// a sample.
func parseBalanceSample(line string) (BalancePoint, bool) {
	ts, rest, ok := strings.Cut(line, " balance=")
	if !ok {
		return BalancePoint{}, false
	}
	at, err := time.ParseInLocation(spendLedgerLayout, strings.TrimSpace(ts), time.Local)
	if err != nil {
		return BalancePoint{}, false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return BalancePoint{}, false
	}
	bal, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return BalancePoint{}, false
	}
	return BalancePoint{At: at, Balance: bal}, true
}
