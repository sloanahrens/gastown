package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// deepSeekBalanceRow is one deepseek_balance row the way the balance patrol
// writes it: a total, the granted/topped split, and the alert lines as its note.
func deepSeekBalanceRow(at time.Time, balance float64, note string) beads.Sample {
	granted := 5.0
	topped := balance - granted
	return beads.Sample{
		Kind:     beads.SampleKindDeepSeekBalance,
		At:       at.UTC(),
		Total:    &balance,
		Granted:  &granted,
		ToppedUp: &topped,
		Note:     note,
	}
}

// deepSeekReport is the part of the spend report these tests read back.
type deepSeekReport struct {
	Samples    int      `json:"samples"`
	Balance    *float64 `json:"balance"`
	LastSample string   `json:"last_sample"`
	Alerts     []string `json:"alerts"`
}

// decodeDeepSeekReport decodes out as a spend report.
func decodeDeepSeekReport(t *testing.T, out json.RawMessage) deepSeekReport {
	t.Helper()
	if out == nil {
		t.Fatal("the spend read gave no report")
	}
	var r deepSeekReport
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("the spend report %q is not JSON: %v", out, err)
	}
	return r
}

// TestResolveSpendServesDeepSeekRowsBeforeTheLedger: the town's deepseek_balance
// rows answer the Cost panel's spend before the Mac's balance ledger, so a pod
// with no Mac file still draws the panel. The poll takes the whole
// series - the report's spent_ledger, credits and gaps are all-time figures -
// and folds it oldest first, so the newest row is the balance and the ledger's
// stamp. The why-log names the rows as the source that answered.
func TestResolveSpendServesDeepSeekRowsBeforeTheLedger(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home) // stands at 51.00 at 2026-11-09T01:12
	homeFn := func() (string, error) { return home, nil }

	newest := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	older := newest.Add(-10 * time.Minute)
	var kinds []string
	var sinces []time.Time
	var limits []int
	rows := func(kind string, since time.Time, limit int) ([]beads.Sample, error) {
		kinds = append(kinds, kind)
		sinces = append(sinces, since)
		limits = append(limits, limit)
		// Newest first, as bd lists them.
		return []beads.Sample{
			deepSeekBalanceRow(newest, 40.25, "balance low: $40.25"),
			deepSeekBalanceRow(older, 40.75, ""),
		}, nil
	}

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, reason := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)
	if spend == nil || reason != "" {
		t.Fatalf("rows wired: spend nil %v, reason %q; want a source and no reason", spend == nil, reason)
	}
	r := decodeDeepSeekReport(t, spend())

	if r.Samples != 2 || r.Balance == nil || *r.Balance != 40.25 {
		t.Errorf("the report reads %d samples with balance %v, want the rows' 2 and 40.25, not the ledger's 2 and 51.00", r.Samples, r.Balance)
	}
	if r.LastSample != "2026-11-10T09:30" {
		t.Errorf("last sample = %q, want the newest row's 2026-11-10T09:30, so the series is folded oldest first", r.LastSample)
	}
	if len(r.Alerts) != 1 || r.Alerts[0] != "balance low: $40.25" {
		t.Errorf("alerts = %q, want the newest row's note", r.Alerts)
	}
	if len(kinds) != 1 || kinds[0] != beads.SampleKindDeepSeekBalance {
		t.Errorf("the poll read rows of kind %v, want one %s read", kinds, beads.SampleKindDeepSeekBalance)
	}
	if len(sinces) != 1 || !sinces[0].IsZero() {
		t.Errorf("the poll read rows since %v, want the whole series", sinces)
	}
	if len(limits) != 1 || limits[0] != deepSeekRowScanLimit {
		t.Errorf("the poll read rows with limits %v, want the package's own cap of %d", limits, deepSeekRowScanLimit)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], deepSeekRowSource) {
		t.Errorf("the why-log = %q, want one line naming %q", logged, deepSeekRowSource)
	}
}

// TestResolveSpendServesTheLedgerWhileNoDeepSeekRowExists: while the town has no
// deepseek_balance row the Mac's ledger answers, and the why-log names the
// ledger beside the reason the rows did not, so a pane that fell back is not
// read as a town with no rows.
func TestResolveSpendServesTheLedgerWhileNoDeepSeekRowExists(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, reason := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rowsOf(), whyLog)
	if spend == nil || reason != "" {
		t.Fatalf("no rows: spend nil %v, reason %q; want the ledger and no reason", spend == nil, reason)
	}
	r := decodeDeepSeekReport(t, spend())

	if r.Samples != 2 || r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("the report reads %d samples with balance %v, want the ledger's 2 and 51.00", r.Samples, r.Balance)
	}
	want := "deepseek spend source: " + spendFileSourceLedger + " (no deepseek_balance rows)"
	if len(logged) != 1 || logged[0] != want {
		t.Errorf("the why-log = %q, want [%q]", logged, want)
	}
}

// TestResolveSpendReadsTheRowsOnEveryPoll: the source is chosen on every poll,
// never once at build, so the first row the patrol writes is read without the
// hub restarting.
func TestResolveSpendReadsTheRowsOnEveryPoll(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }

	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	answers := [][]beads.Sample{{}, {deepSeekBalanceRow(at, 40.25, "")}}
	calls := 0
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		if calls >= len(answers) {
			return nil, fmt.Errorf("poll %d has no scripted answer", calls)
		}
		answer := answers[calls]
		calls++
		return answer, nil
	}

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Fatalf("first poll: balance %v, want the ledger's 51.00 before any row exists", r.Balance)
	}
	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 40.25 {
		t.Errorf("second poll: balance %v, want the row's 40.25: the source must be chosen on every poll", r.Balance)
	}
	if calls != 2 {
		t.Errorf("row reads = %d, want one per poll", calls)
	}
	if len(logged) != 2 || !strings.Contains(logged[0], spendFileSourceLedger) || !strings.Contains(logged[1], deepSeekRowSource) {
		t.Errorf("the why-log = %q, want the ledger then the rows named", logged)
	}
}

// TestResolveSpendReadsOnlyTheRowsWrittenSinceTheLastPoll: the all-time series
// is folded incrementally. The first poll takes the whole table; each later poll
// reads only the rows written since the newest it holds - the cursor row can
// come back with an inclusive since, and it is folded once - so the panel does
// not re-read and re-fold the whole table on every poll.
func TestResolveSpendReadsOnlyTheRowsWrittenSinceTheLastPoll(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }

	first := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	older := first.Add(-10 * time.Minute)
	second := first.Add(5 * time.Minute)
	answers := [][]beads.Sample{
		{deepSeekBalanceRow(first, 40.75, ""), deepSeekBalanceRow(older, 41.00, "")},
		{deepSeekBalanceRow(second, 40.25, ""), deepSeekBalanceRow(first, 40.75, "")},
		{deepSeekBalanceRow(second, 40.25, "")},
	}
	type ask struct {
		since time.Time
		limit int
	}
	var asks []ask
	calls := 0
	rows := func(_ string, since time.Time, limit int) ([]beads.Sample, error) {
		asks = append(asks, ask{since, limit})
		if calls >= len(answers) {
			return nil, fmt.Errorf("poll %d has no scripted answer", calls)
		}
		answer := answers[calls]
		calls++
		return answer, nil
	}
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, nil)

	if r := decodeDeepSeekReport(t, spend()); r.Samples != 2 || r.Balance == nil || *r.Balance != 40.75 {
		t.Fatalf("first poll: %d samples with balance %v, want the whole table's 2 and 40.75", r.Samples, r.Balance)
	}
	if r := decodeDeepSeekReport(t, spend()); r.Samples != 3 || r.Balance == nil || *r.Balance != 40.25 {
		t.Errorf("second poll: %d samples with balance %v, want the new row folded once: 3 and 40.25", r.Samples, r.Balance)
	}
	if r := decodeDeepSeekReport(t, spend()); r.Samples != 3 || r.Balance == nil || *r.Balance != 40.25 {
		t.Errorf("third poll: %d samples with balance %v, want the cursor row not folded twice: 3 and 40.25", r.Samples, r.Balance)
	}
	if len(asks) != 3 {
		t.Fatalf("row reads = %d, want one per poll", len(asks))
	}
	if !asks[0].since.IsZero() {
		t.Errorf("first poll read since %v, want the whole series", asks[0].since)
	}
	if !asks[1].since.Equal(first) || !asks[2].since.Equal(second) {
		t.Errorf("incremental polls read since %v then %v, want the newest held row %v then %v", asks[1].since, asks[2].since, first, second)
	}
	for i, a := range asks {
		if a.limit != deepSeekRowScanLimit {
			t.Errorf("poll %d read with limit %d, want the package's own cap of %d", i, a.limit, deepSeekRowScanLimit)
		}
	}
}

// TestResolveSpendRefusesAFullIncrementalDeepSeekRowRead: a later poll whose new
// rows fill the cap is refused like the first, and the series keeps what it
// already folded, so the poll answers the ledger with the reason logged.
func TestResolveSpendRefusesAFullIncrementalDeepSeekRowRead(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }

	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	calls := 0
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		calls++
		if calls == 1 {
			return []beads.Sample{deepSeekBalanceRow(at, 40.25, "")}, nil
		}
		return make([]beads.Sample, deepSeekRowScanLimit), nil
	}
	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 40.25 {
		t.Fatalf("first poll: balance %v, want the row's 40.25", r.Balance)
	}
	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("full incremental read: balance %v, want the ledger's 51.00", r.Balance)
	}
	if len(logged) != 2 || !strings.Contains(logged[1], spendFileSourceLedger) || !strings.Contains(logged[1], "filled its cap") {
		t.Errorf("the why-log = %q, want the rows then the ledger with the cap named", logged)
	}
}

// TestDeepSeekSpendRowsFirstFoldsAtTheInjectedClock: the report's pace windows
// are computed at the clock the source was built with, never the process clock,
// so a test drives them.
func TestDeepSeekSpendRowsFirstFoldsAtTheInjectedClock(t *testing.T) {
	t.Parallel()

	newest := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	older := newest.Add(-20 * time.Minute)
	rows := rowsOf(
		deepSeekBalanceRow(newest, 40.00, ""),
		deepSeekBalanceRow(older, 50.00, ""),
	)
	spend := deepSeekSpendRowsFirst(rows, nil, spendFileSourceNone, func() time.Time {
		return newest.Add(10 * time.Minute)
	}, nil)

	out := spend()
	if out == nil {
		t.Fatal("the rows source gave no report")
	}
	var r struct {
		Pace1h struct {
			PerHour *float64 `json:"per_hour"`
		} `json:"pace_1h"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("the report is not JSON: %v", err)
	}
	// $10 spent over 20 minutes is $30 an hour at the injected clock. The
	// process clock would put both rows far outside the 1-hour window.
	if r.Pace1h.PerHour == nil || *r.Pace1h.PerHour != 30 {
		t.Errorf("pace_1h.per_hour = %v, want 30 at the injected clock", r.Pace1h.PerHour)
	}
}

// TestResolveSpendFallsBackWhenTheDeepSeekRowsFail: a rows read that fails
// answers the ledger with the reason logged once, so a bd hiccup does not blank
// a panel whose ledger is still there.
func TestResolveSpendFallsBackWhenTheDeepSeekRowsFail(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		return nil, errors.New("bd sample list: connection refused")
	}

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("failed rows: balance %v, want the ledger's 51.00", r.Balance)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], spendFileSourceLedger) || !strings.Contains(logged[0], "connection refused") {
		t.Errorf("the why-log = %q, want one line naming %s and the failed rows read", logged, spendFileSourceLedger)
	}
}

// TestResolveSpendFallsBackWhenTheRowsCannotBeEncoded: a row whose balance JSON
// cannot carry (a NaN another writer stored) gives no report, so the poll
// answers the ledger with the reason logged rather than serve a broken report.
func TestResolveSpendFallsBackWhenTheRowsCannotBeEncoded(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	rows := rowsOf(deepSeekBalanceRow(at, math.NaN(), ""))

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("unencodable row: balance %v, want the ledger's 51.00", r.Balance)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], spendFileSourceLedger) || !strings.Contains(logged[0], "reading the deepseek_balance rows") {
		t.Errorf("the why-log = %q, want one line naming the ledger and the failed rows report", logged)
	}
}

// TestResolveSpendRefusesAFullDeepSeekRowCap: a rows read that comes back with
// as many rows as it asked for has dropped the series' start, so the poll
// refuses that series and answers from the ledger with the reason logged rather
// than fold a short series as the whole one.
func TestResolveSpendRefusesAFullDeepSeekRowCap(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		return make([]beads.Sample, deepSeekRowScanLimit), nil
	}

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rows, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("full cap: balance %v, want the ledger's 51.00", r.Balance)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], spendFileSourceLedger) || !strings.Contains(logged[0], "filled its cap") {
		t.Errorf("the why-log = %q, want one line naming the cap", logged)
	}
}

// TestResolveSpendSkipsDeepSeekRowsWithNoTotal: a row another writer left
// without a total is not a balance reading, so it is skipped rather than folded
// as zero, and the unusable count is named beside the source that answered. A
// town whose rows are all unusable falls back to the ledger, and the log says
// why.
func TestResolveSpendSkipsDeepSeekRowsWithNoTotal(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	partial := beads.Sample{Kind: beads.SampleKindDeepSeekBalance, At: at}

	t.Run("one usable row answers and the partial row is counted", func(t *testing.T) {
		t.Parallel()
		var logged []string
		whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
		spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rowsOf(deepSeekBalanceRow(at, 40.25, ""), partial), whyLog)

		r := decodeDeepSeekReport(t, spend())
		if r.Samples != 1 || r.Balance == nil || *r.Balance != 40.25 {
			t.Errorf("the report reads %d samples with balance %v, want the usable row's 1 and 40.25", r.Samples, r.Balance)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], deepSeekRowSource) || !strings.Contains(logged[0], "unusable deepseek_balance rows: 1") {
			t.Errorf("the why-log = %q, want one line naming the rows and the unusable count", logged)
		}
	})

	t.Run("all rows unusable answers the ledger", func(t *testing.T) {
		t.Parallel()
		var logged []string
		whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
		spend, _ := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rowsOf(partial), whyLog)

		if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
			t.Errorf("all unusable: balance %v, want the ledger's 51.00", r.Balance)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], spendFileSourceLedger) || !strings.Contains(logged[0], "unusable deepseek_balance rows: 1") {
			t.Errorf("the why-log = %q, want one line naming the ledger and the unusable count", logged)
		}
	})
}

// TestResolveSpendWiredWithNoRowAndNoFileHasNoReport: a hub with the rows wired
// and no file source still polls; a town with neither gives no report, never a
// zero report, and the pane keeps the cluster's absence as its reason.
func TestResolveSpendWiredWithNoRowAndNoFileHasNoReport(t *testing.T) {
	t.Parallel()

	home := t.TempDir() // no ledger, no tool
	homeFn := func() (string, error) { return home, nil }
	spend, reason := resolveSpendIn(false, "", homeFn, os.Stat, spendUnused, rowsOf(), nil)
	if spend == nil || reason != dashboard.NotInClusterReason {
		t.Fatalf("no rows and no file: spend nil %v, reason %q; want the wired rows and %q", spend == nil, reason, dashboard.NotInClusterReason)
	}
	if out := spend(); out != nil {
		t.Errorf("no rows and no file: served %s, want no report", out)
	}
}

// TestResolveSpendFlagWinsOverDeepSeekRows: --spend-cmd is an explicit source
// the operator named, not a file ledger, so it answers alone and the rows are
// not read.
func TestResolveSpendFlagWinsOverDeepSeekRows(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	homeFn := func() (string, error) { return home, nil }
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		return nil, errors.New("the rows were read, want the flag's command alone")
	}

	var calls [][]string
	spend, reason := resolveSpendIn(false, "/usr/bin/spend-report --json", homeFn, os.Stat, spendFake(&calls, `{"from":"flag"}`), rows, nil)
	if spend == nil || reason != "" {
		t.Fatalf("flag: spend nil %v, reason %q; want the flag's command and no reason", spend == nil, reason)
	}
	if got := string(spend()); got != `{"from":"flag"}` {
		t.Errorf("flag: served %q, want the flag's JSON", got)
	}
}

// TestResolveSpendInClusterReadsDeepSeekRowsWithNoLedger: the pod after the
// Mac's ~/.claude is unmounted has no ledger and no tool, so the town's rows are
// the panel's only source. The rows answer, and nothing is run.
func TestResolveSpendInClusterReadsDeepSeekRowsWithNoLedger(t *testing.T) {
	t.Parallel()

	home := t.TempDir() // the pod: neither the tool nor the ledger
	homeFn := func() (string, error) { return home, nil }
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)

	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(true, "", homeFn, os.Stat, spendUnused, rowsOf(deepSeekBalanceRow(at, 40.25, "")), whyLog)
	if spend == nil {
		t.Fatal("in cluster with rows: spend nil, want the rows source")
	}
	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 40.25 {
		t.Errorf("in cluster: balance %v, want the row's 40.25", r.Balance)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], deepSeekRowSource) {
		t.Errorf("the why-log = %q, want one line naming %q", logged, deepSeekRowSource)
	}
}

// TestDashboardSpendLedgerStillReadsWithNoRowsWired guards the nil-rows path:
// a hub with no row store keeps the file source's own behavior and logging.
func TestDashboardSpendLedgerStillReadsWithNoRowsWired(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	writeSpendLedger(t, home)
	var logged []string
	whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	spend, _ := resolveSpendIn(false, "", func() (string, error) { return home, nil }, os.Stat, spendUnused, nil, whyLog)

	if r := decodeDeepSeekReport(t, spend()); r.Balance == nil || *r.Balance != 51.00 {
		t.Errorf("nil rows: balance %v, want the ledger's 51.00", r.Balance)
	}
	for _, line := range logged {
		if strings.Contains(line, "deepseek spend source") {
			t.Errorf("nil rows logged %q, want no spend-source line: the file source is unchanged", line)
		}
	}
}

// TestResolveSpendKeepsTheLedgerWhenItCannotBeRead pins that a wired rows source
// does not swallow the ledger's failed-read state: rows that fail and a ledger
// that is a directory still serve the unavailable state with its reason.
func TestResolveSpendKeepsTheLedgerWhenItCannotBeRead(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	if err := os.MkdirAll(spendDirIn(home), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(spendDirIn(home), spendLedgerName), 0o755); err != nil {
		t.Fatal(err)
	}
	rows := func(string, time.Time, int) ([]beads.Sample, error) {
		return nil, errors.New("bd sample list: connection refused")
	}
	spend, _ := resolveSpendIn(false, "", func() (string, error) { return home, nil }, os.Stat, spendUnused, rows, nil)

	out := spend()
	var state struct {
		Error   string `json:"error"`
		Samples *int   `json:"samples"`
	}
	if err := json.Unmarshal(out, &state); out == nil || err != nil {
		t.Fatalf("state %q (err %v), want a non-nil unavailable state", out, err)
	}
	if state.Samples != nil || state.Error == "" {
		t.Errorf("state %s, want the ledger's failed read with its reason and no report", out)
	}
}

// TestSamplesIn: samplesIn stamps each row's At in the reader's zone while
// keeping order, instants and other fields; nil stays nil, errors pass unchanged.
func TestSamplesIn(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("CST", -6*60*60)

	t.Run("nil read stays nil", func(t *testing.T) {
		t.Parallel()
		if samplesIn(nil, loc) != nil {
			t.Error("samplesIn(nil, loc) is not nil, want nil")
		}
	})
	t.Run("failed read keeps its error and returns no rows", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("row store down")
		fail := samplesIn(func(string, time.Time, int) ([]beads.Sample, error) { return nil, wantErr }, loc)
		rows, err := fail(beads.SampleKindDeepSeekBalance, time.Time{}, deepSeekRowScanLimit)
		if err != wantErr || len(rows) != 0 {
			t.Errorf("read = (%v, %v), want no rows and %v unchanged", rows, err, wantErr)
		}
	})
	t.Run("two rows keep order, instant and total in loc", func(t *testing.T) {
		t.Parallel()
		newest := time.Date(2026, 11, 10, 6, 45, 0, 0, time.UTC)
		older := newest.Add(-15 * time.Minute)
		in := []beads.Sample{deepSeekBalanceRow(newest, 40.25, ""), deepSeekBalanceRow(older, 42, "")}
		var kind string
		var since time.Time
		var limit int
		read := samplesIn(func(k string, s time.Time, l int) ([]beads.Sample, error) {
			kind, since, limit = k, s, l
			return in, nil
		}, loc)
		wantSince := newest.Add(-time.Hour)
		rows, err := read(beads.SampleKindDeepSeekBalance, wantSince, deepSeekRowScanLimit)
		if err != nil || kind != beads.SampleKindDeepSeekBalance || !since.Equal(wantSince) || limit != deepSeekRowScanLimit {
			t.Fatalf("read = (%v, %v), called (%q, %v, %d); want caller's args and rows", rows, err, kind, since, limit)
		}
		if len(rows) != 2 {
			t.Fatalf("read %d rows, want 2", len(rows))
		}
		for i, want := range []struct {
			at    time.Time
			total float64
		}{{newest, 40.25}, {older, 42}} {
			if !rows[i].At.Equal(want.at) {
				t.Errorf("row %d At = %v, want the same instant %v in order", i, rows[i].At, want.at)
			}
			if rows[i].At.Location() != loc {
				t.Errorf("row %d At location = %v, want %v", i, rows[i].At.Location(), loc)
			}
			if rows[i].Total == nil || *rows[i].Total != want.total {
				t.Errorf("row %d Total = %v, want unchanged %v", i, rows[i].Total, want.total)
			}
		}
	})
}

// TestSpendHoursRowsFirst: the deepseek_balance rows answer while a usable row
// is in the window; the ledger answers with no usable row or a failed or capped
// read, which is logged and never answered as the cluster's absence.
func TestSpendHoursRowsFirst(t *testing.T) {
	t.Parallel()
	at := func(h, m int) time.Time { return time.Date(2026, 11, 10, h, m, 0, 0, time.Local) }
	now := at(9, 30)
	ledgerRead := dashboard.SpendRead{Hours: []dashboard.SpendHour{{Start: at(8, 0), Spent: 2.5, Samples: 3}}}
	reasonRead := dashboard.SpendRead{Reason: dashboard.NotInClusterReason}
	usable := []beads.Sample{deepSeekBalanceRow(at(9, 10), 39.25, ""), deepSeekBalanceRow(at(8, 40), 40.00, "")}
	nilTotals := []beads.Sample{{Kind: beads.SampleKindDeepSeekBalance, At: at(8, 30)}}
	capRows := make([]beads.Sample, deepSeekRowScanLimit)
	for i := range capRows {
		capRows[i] = deepSeekBalanceRow(at(9, 0), 40, "")
	}
	readErr := errors.New("bd sample list: connection refused")
	errLog := "reading the deepseek_balance rows: " + readErr.Error()

	tests := []struct {
		name       string
		rows       []beads.Sample
		err        error
		ledger     dashboard.SpendRead
		want       dashboard.SpendRead
		wantLog    string
		wantRows   int
		wantLedger int
	}{
		{"nil rows gives the ledger read", nil, nil, ledgerRead, ledgerRead, "", 0, 1},
		{"two rows give the newest hour's fall", usable, nil, ledgerRead, dashboard.SpendRead{}, "", 1, 0},
		{"nil totals give the ledger read", nilTotals, nil, ledgerRead, ledgerRead, "", 1, 1},
		{"failed read with reason ledger gives zero read", nil, readErr, reasonRead, dashboard.SpendRead{}, errLog, 1, 1},
		{"failed read with ledger hours gives those hours", nil, readErr, ledgerRead, ledgerRead, errLog, 1, 1},
		{"cap-sized read behaves as failed", capRows, nil, reasonRead, dashboard.SpendRead{}, "the deepseek_balance rows filled the read cap", 1, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls, ledgerCalls := 0, 0
			rows := costSamplesRead(nil)
			if tc.wantRows > 0 {
				rows = func(kind string, since time.Time, limit int) ([]beads.Sample, error) {
					calls++
					if kind != beads.SampleKindDeepSeekBalance || !since.Equal(now.Add(-26*time.Hour)) || limit != deepSeekRowScanLimit {
						t.Errorf("rows read (%q, %v, %d), want %s since now-26h with limit %d", kind, since, limit, beads.SampleKindDeepSeekBalance, deepSeekRowScanLimit)
					}
					return tc.rows, tc.err
				}
			}
			ledger := func() dashboard.SpendRead { ledgerCalls++; return tc.ledger }
			var logged []string
			whyLog := newDashWhyLog(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
			got := spendHoursRowsFirst(rows, ledger, func() time.Time { return now }, whyLog)()
			if calls != tc.wantRows || ledgerCalls != tc.wantLedger {
				t.Errorf("rows read %d times, ledger %d times, want %d and %d", calls, ledgerCalls, tc.wantRows, tc.wantLedger)
			}
			if tc.wantLedger == 0 {
				if len(got.Hours) == 0 {
					t.Fatal("got no hours, want the fall in the newest hour")
				}
				if last := got.Hours[len(got.Hours)-1]; math.Abs(last.Spent-0.75) > 1e-9 || last.Samples != 1 {
					t.Errorf("newest hour = %+v, want 0.75 spent over 1 sample", last)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("read = %+v, want %+v", got, tc.want)
			}
			if tc.wantLog == "" && len(logged) != 0 {
				t.Errorf("logged %q, want nothing", logged)
			}
			if tc.wantLog != "" && (len(logged) != 1 || logged[0] != "spend hours read failed: "+tc.wantLog) {
				t.Errorf("logged %q, want the failure %q", logged, tc.wantLog)
			}
		})
	}
}

// TestDeepSeekSpendReportIsStampedInTheReadersZone: rows from samplesIn are
// dated in the reader's zone, so last_sample and per_day cut days at CST midnight.
func TestDeepSeekSpendReportIsStampedInTheReadersZone(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("CST", -6*60*60)
	at := func(h, m int) time.Time { return time.Date(2026, 11, 10, h, m, 0, 0, time.UTC) }
	rows := rowsOf(deepSeekBalanceRow(at(6, 45), 40, ""), deepSeekBalanceRow(at(6, 30), 42, ""), deepSeekBalanceRow(at(5, 30), 50, ""))
	now := func() time.Time { return at(7, 0).In(loc) }
	out := deepSeekSpendRowsFirst(samplesIn(rows, loc), nil, spendFileSourceNone, now, nil)()
	if out == nil {
		t.Fatal("the spend read gave no report")
	}
	var r struct {
		LastSample string `json:"last_sample"`
		PerDay     map[string]struct {
			Spent float64 `json:"spent"`
		} `json:"per_day"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("the spend report %q is not JSON: %v", out, err)
	}
	if r.LastSample != "2026-11-10T00:45" {
		t.Errorf("last_sample = %q, want 2026-11-10T00:45 in the reader's zone", r.LastSample)
	}
	if len(r.PerDay) != 2 {
		t.Errorf("per_day = %v, want exactly keys 2026-11-09 and 2026-11-10", r.PerDay)
	}
	for _, day := range []string{"2026-11-09", "2026-11-10"} {
		if _, ok := r.PerDay[day]; !ok {
			t.Errorf("per_day = %v, want a %s key", r.PerDay, day)
		}
	}
	if got := r.PerDay["2026-11-10"].Spent; got != 2 {
		t.Errorf("per_day[2026-11-10].spent = %v, want 2", got)
	}
}
