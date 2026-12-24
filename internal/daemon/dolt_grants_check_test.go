package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestDoltGrantsCheckNamesUngrantedDatabases drives doltGrantsMissing with each
// account's SHOW GRANTS lines. Each row names the account and databases that
// must appear, in order, and nothing else.
func TestDoltGrantsCheckNamesUngrantedDatabases(t *testing.T) {
	t.Parallel()
	const prefix = "Dolt databases with no SELECT grant: "
	tests := []struct {
		name string
		read doltGrantsRead
		want string
	}{
		{
			name: "bdgwsql missing one database",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgw'@'%'",
					},
					"bdgwsql": {
						"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'",
					},
				},
			},
			want: prefix + "bdgwsql@%: pe",
		},
		{
			name: "both accounts missing a database, bdgw named first",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgwsql": {
						"GRANT SELECT ON `pe`.* TO 'bdgwsql'@'%'",
					},
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
					},
				},
			},
			want: prefix + "bdgw@%: pe; bdgwsql@%: hq",
		},
		{
			name: "one account missing two databases, in server order",
			read: doltGrantsRead{
				Databases: []string{"alpha", "beta", "gamma"},
				Grants: map[string][]string{
					"bdgw": {"GRANT USAGE ON *.* TO 'bdgw'@'%'"},
				},
			},
			want: prefix + "bdgw@%: alpha, beta, gamma",
		},
		{
			name: "account with no entry is skipped",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgwsql": {"GRANT USAGE ON *.* TO 'bdgwsql'@'%'"},
				},
			},
			want: prefix + "bdgwsql@%: hq, pe",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltGrantsMissing(tc.read); got != tc.want {
				t.Errorf("doltGrantsMissing() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDoltGrantsCheckEmptyWhenNothingMissing covers the rows where every
// database is granted, so the check names no account and returns "".
func TestDoltGrantsCheckEmptyWhenNothingMissing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		read doltGrantsRead
	}{
		{
			name: "every database granted to both accounts",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgw'@'%'",
					},
					"bdgwsql": {
						"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgwsql'@'%'",
					},
				},
			},
		},
		{
			name: "one SELECT on every database for an account",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {"GRANT SELECT ON *.* TO 'bdgw'@'%'"},
				},
			},
		},
		{
			name: "no grants read for any account",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants:    map[string][]string{},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltGrantsMissing(tc.read); got != "" {
				t.Errorf("doltGrantsMissing() = %q, want empty", got)
			}
		})
	}
}

// doltGrantsFakeRead is the read seam: it answers with read and err, and counts
// the calls it answers.
type doltGrantsFakeRead struct {
	read  doltGrantsRead
	err   error
	calls int
}

func (f *doltGrantsFakeRead) Read(context.Context) (doltGrantsRead, error) {
	f.calls++
	return f.read, f.err
}

// doltGrantsMissingPE reads a server where bdgwsql has no SELECT grant on pe.
func doltGrantsMissingPE() doltGrantsRead {
	return doltGrantsRead{
		Databases: []string{"hq", "pe"},
		Grants: map[string][]string{
			"bdgw":    {"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'", "GRANT SELECT ON `pe`.* TO 'bdgw'@'%'"},
			"bdgwsql": {"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'"},
		},
	}
}

// doltGrantsClean reads a server where both accounts hold SELECT on every database.
func doltGrantsClean() doltGrantsRead {
	return doltGrantsRead{
		Databases: []string{"hq", "pe"},
		Grants: map[string][]string{
			"bdgw":    {"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'", "GRANT SELECT ON `pe`.* TO 'bdgw'@'%'"},
			"bdgwsql": {"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'", "GRANT SELECT ON `pe`.* TO 'bdgwsql'@'%'"},
		},
	}
}

// wantDoltGrantsItem checks that check holds exactly one low item of the grants
// kind, whose summary is want.
func wantDoltGrantsItem(t *testing.T, check *doltGrantsCheck, want string) {
	t.Helper()
	got := check.observed()
	if len(got) != 1 {
		t.Fatalf("observed = %d items, want 1: %+v", len(got), got)
	}
	it := got[0]
	if it.Key != doltGrantsKey || it.Kind != attention.KindDoltGrantsMissing || it.Severity != attention.SeverityLow {
		t.Errorf("item key/kind/severity = %s/%s/%s, want %s/%s/%s",
			it.Key, it.Kind, it.Severity, doltGrantsKey, attention.KindDoltGrantsMissing, attention.SeverityLow)
	}
	if it.Summary != want {
		t.Errorf("item summary = %q, want %q", it.Summary, want)
	}
}

// TestDoltGrantsCheckLog: every successful read logs one summary line naming the
// accounts whose grants were read, the absent accounts, the databases read and
// the missing grants; a failed read logs only its failure line.
func TestDoltGrantsCheckLog(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		read doltGrantsRead
		err  error
		want string
	}{
		{"clean read", doltGrantsClean(), nil,
			"dolt grants check: accounts checked bdgw@%, bdgwsql@%; absent none; databases read 2; missing grants 0"},
		{"missing grant", doltGrantsMissingPE(), nil,
			"dolt grants check: accounts checked bdgw@%, bdgwsql@%; absent none; databases read 2; missing grants 1"},
		{"bdgwsql absent", doltGrantsRead{Databases: []string{"hq", "pe"}, Grants: map[string][]string{
			"bdgw": {"GRANT SELECT ON *.* TO 'bdgw'@'%'"}}}, nil,
			"dolt grants check: accounts checked bdgw@%; absent bdgwsql@%; databases read 2; missing grants 0"},
		{"no accounts", doltGrantsRead{Databases: []string{"hq", "pe"}, Grants: map[string][]string{}}, nil,
			"dolt grants check: accounts checked none; absent bdgw@%, bdgwsql@%; databases read 2; missing grants 0"},
		{"failed read", doltGrantsRead{}, errors.New("permission denied"),
			"dolt grants check: reading the grants: permission denied"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &doltGrantsFakeRead{read: tc.read, err: tc.err}
			check := &doltGrantsCheck{read: fake.Read}
			var got []string
			check.run(context.Background(), now, func(format string, args ...any) {
				got = append(got, fmt.Sprintf(format, args...))
			})
			if len(got) != 1 || got[0] != tc.want {
				t.Errorf("log lines = %q, want [%q]", got, tc.want)
			}
		})
	}
}

// TestDoltGrantsCheckItemHoldsMissingGrant: a read with bdgwsql missing pe holds
// one item of the grants kind, with the text doltGrantsMissing gives, and logs
// one summary line.
func TestDoltGrantsCheckItemHoldsMissingGrant(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	var got []string
	check.run(context.Background(), now, func(format string, args ...any) {
		got = append(got, fmt.Sprintf(format, args...))
	})
	wantDoltGrantsItem(t, check, "Dolt databases with no SELECT grant: bdgwsql@%: pe")
	want := "dolt grants check: accounts checked bdgw@%, bdgwsql@%; absent none; databases read 2; missing grants 1"
	if len(got) != 1 || got[0] != want {
		t.Errorf("log lines = %q, want [%q]", got, want)
	}
}

// TestDoltGrantsCheckItemClearsWhenNothingMissing: the due run after a held item
// reads clean, and the item is cleared.
func TestDoltGrantsCheckItemClearsWhenNothingMissing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	fake.read = doltGrantsClean()
	check.run(context.Background(), now.Add(time.Hour), func(string, ...any) {})
	if got := check.observed(); len(got) != 0 {
		t.Errorf("observed = %+v after a clean read, want none", got)
	}
}

// TestDoltGrantsCheckAbsent: a read with a gateway account absent from Grants
// holds one item naming each absent account, alongside any missing grant; a
// later read with both accounts granted clears the item.
func TestDoltGrantsCheckAbsent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	bdgwFull := []string{"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'", "GRANT SELECT ON `pe`.* TO 'bdgw'@'%'"}
	bdgwHqOnly := []string{"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'"}
	tests := []struct {
		name string
		read doltGrantsRead
		want string
	}{
		{"bdgwsql absent", doltGrantsRead{Databases: []string{"hq", "pe"}, Grants: map[string][]string{"bdgw": bdgwFull}},
			"Dolt gateway accounts absent: bdgwsql@%"},
		{"both absent", doltGrantsRead{Databases: []string{"hq", "pe"}, Grants: map[string][]string{}},
			"Dolt gateway accounts absent: bdgw@%, bdgwsql@%"},
		{"bdgwsql absent with bdgw missing a grant", doltGrantsRead{Databases: []string{"hq", "pe"}, Grants: map[string][]string{"bdgw": bdgwHqOnly}},
			"Dolt databases with no SELECT grant: bdgw@%: pe; Dolt gateway accounts absent: bdgwsql@%"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &doltGrantsFakeRead{read: tc.read}
			check := &doltGrantsCheck{read: fake.Read}
			check.run(context.Background(), now, func(string, ...any) {})
			wantDoltGrantsItem(t, check, tc.want)
		})
	}
	t.Run("later read with both granted clears the item", func(t *testing.T) {
		t.Parallel()
		fake := &doltGrantsFakeRead{read: tests[2].read}
		check := &doltGrantsCheck{read: fake.Read}
		check.run(context.Background(), now, func(string, ...any) {})
		fake.read = doltGrantsClean()
		check.run(context.Background(), now.Add(time.Hour), func(string, ...any) {})
		if got := check.observed(); len(got) != 0 {
			t.Errorf("observed = %+v after a clean read, want none", got)
		}
	})
}

// TestDoltGrantsCheckItemWaitsForDueRun: a run before the next due time returns
// at once, without reading, and leaves the held item as it was.
func TestDoltGrantsCheckItemWaitsForDueRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	fake.read = doltGrantsClean()
	check.run(context.Background(), now.Add(time.Hour-time.Minute), func(string, ...any) {})
	if fake.calls != 1 {
		t.Errorf("read called %d times, want 1: a run before the due time must not read", fake.calls)
	}
	wantDoltGrantsItem(t, check, "Dolt databases with no SELECT grant: bdgwsql@%: pe")
}

// TestDoltGrantsCheckScheduleSkipsBeforeDue: the first run reads once; a run 59
// minutes later makes no read and leaves the held item as it was.
func TestDoltGrantsCheckScheduleSkipsBeforeDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	if fake.calls != 1 {
		t.Fatalf("read called %d times after the first run, want 1", fake.calls)
	}
	fake.read = doltGrantsClean()
	check.run(context.Background(), now.Add(59*time.Minute), func(string, ...any) {})
	if fake.calls != 1 {
		t.Errorf("read called %d times after a run 59 minutes later, want 1", fake.calls)
	}
	wantDoltGrantsItem(t, check, "Dolt databases with no SELECT grant: bdgwsql@%: pe")
}

// TestDoltGrantsCheckScheduleReadsAtDue: a run at the first run's now plus
// doltGrantsCheckEvery reads again, and the read it makes clears the held item.
func TestDoltGrantsCheckScheduleReadsAtDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	fake.read = doltGrantsClean()
	check.run(context.Background(), now.Add(59*time.Minute), func(string, ...any) {})
	check.run(context.Background(), now.Add(doltGrantsCheckEvery), func(string, ...any) {})
	if fake.calls != 2 {
		t.Errorf("read called %d times after a run at the due time, want 2", fake.calls)
	}
	if got := check.observed(); len(got) != 0 {
		t.Errorf("observed = %+v after the due run's clean read, want none", got)
	}
}

// TestDoltGrantsCheckItemReadErrorReplacesHeldItem: a failed read while a
// missing-grants item is held replaces it with one that says the grants are
// unreadable, and logs once.
func TestDoltGrantsCheckItemReadErrorReplacesHeldItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	fake.read, fake.err = doltGrantsRead{}, errors.New("permission denied")
	logs := 0
	check.run(context.Background(), now.Add(time.Hour), func(string, ...any) { logs++ })
	wantDoltGrantsItem(t, check, "grants unreadable: permission denied")
	if logs != 1 {
		t.Errorf("logf called %d times on a failed read, want 1", logs)
	}
}

// TestDoltGrantsCheckItemClearsAfterUnreadable: the next due run after an
// unreadable item reads clean, and the item is gone.
func TestDoltGrantsCheckItemClearsAfterUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	fake := &doltGrantsFakeRead{err: errors.New("permission denied")}
	check := &doltGrantsCheck{read: fake.Read}
	check.run(context.Background(), now, func(string, ...any) {})
	fake.err, fake.read = nil, doltGrantsClean()
	check.run(context.Background(), now.Add(time.Hour), func(string, ...any) {})
	if got := check.observed(); len(got) != 0 {
		t.Errorf("observed = %+v after a clean read, want none", got)
	}
}

// TestDoltGrantsCheckItemUnwiredReadIsUnreadable: a check with no read seam
// holds an unreadable item and logs once, rather than passing as clean.
func TestDoltGrantsCheckItemUnwiredReadIsUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	check := &doltGrantsCheck{}
	logs := 0
	check.run(context.Background(), now, func(string, ...any) { logs++ })
	wantDoltGrantsItem(t, check, "grants unreadable: the Dolt grants read is not wired")
	if logs != 1 {
		t.Errorf("logf called %d times for an unwired read, want 1", logs)
	}
}
