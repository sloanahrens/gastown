package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// doltGrantsRead is what the Dolt grants check reads from the server: the
// databases it serves, and each gateway account's SHOW GRANTS lines. Grants
// holds only the accounts that exist.
type doltGrantsRead struct {
	Databases []string
	Grants    map[string][]string
}

// doltGrantsMissing is the text of the attention item for the databases a
// gateway account has no SELECT grant on, or "" when no account is missing one.
// The accounts are named in order, bdgw then bdgwsql; an account with no entry
// in Grants is skipped.
func doltGrantsMissing(read doltGrantsRead) string {
	var accounts []string
	for _, user := range []string{doltserver.GatewayUser, doltserver.GatewaySQLUser} {
		grants, ok := read.Grants[user]
		if !ok {
			continue
		}
		ungranted := doltserver.UngrantedDatabases(read.Databases, grants)
		if len(ungranted) == 0 {
			continue
		}
		accounts = append(accounts, user+"@"+doltserver.GatewayAccountHost+": "+strings.Join(ungranted, ", "))
	}
	if len(accounts) == 0 {
		return ""
	}
	return "Dolt databases with no SELECT grant: " + strings.Join(accounts, "; ")
}

// doltGrantsAbsent names the gateway accounts with no entry in read.Grants, in
// order bdgw then bdgwsql, each user@host; "" when both are present.
func doltGrantsAbsent(read doltGrantsRead) string {
	var accounts []string
	for _, user := range []string{doltserver.GatewayUser, doltserver.GatewaySQLUser} {
		if _, ok := read.Grants[user]; !ok {
			accounts = append(accounts, user+"@"+doltserver.GatewayAccountHost)
		}
	}
	return strings.Join(accounts, ", ")
}

// The Dolt grants check: once an hour the daemon reads the grants of the two
// gateway accounts, and holds one low attention item while a served database
// has no SELECT grant for one of them or a gateway account is absent. The item
// clears when none is missing and neither is absent.
// A read that fails, or is not wired, raises one item that says so: a check
// that cannot read the grants must not look clean.
const (
	// doltGrantsCheckEvery is how often the check reads the grants. A grant is
	// changed by hand, so an hourly look is prompt without being a poll.
	doltGrantsCheckEvery = time.Hour
	// doltGrantsCheckBudget bounds one check's read. The check runs on the
	// heartbeat, so a server that will not answer holds it for at most this long,
	// once an hour.
	doltGrantsCheckBudget = time.Minute
	// doltGrantsKey is the one item the check holds.
	doltGrantsKey = "dolt-grants-missing"
)

// doltGrantsCheck is the Dolt grants check's state: the one item it holds and
// when it next reads. The item is written on the heartbeat goroutine and read
// by the attention tick, so a mutex guards it; next is touched by run alone.
//
// read is the seam. Nil is an unwired read: the check holds an unreadable item
// rather than passing as clean.
type doltGrantsCheck struct {
	mu   sync.Mutex
	item *attention.Item
	next time.Time

	// read reads the databases the server serves and each gateway account's
	// grant lines.
	read func(ctx context.Context) (doltGrantsRead, error)
}

// run makes the check when it is due at now, and does nothing otherwise. A read
// that succeeds logs one summary line through logf; a read that fails logs its
// failure line, once per run.
//
// The grants are read with the seam; a nil seam is a failed read, so the item
// says the read is not wired. A read that fails replaces the held item, even
// one that names missing grants: a permission gap must not end the check unseen.
func (c *doltGrantsCheck) run(ctx context.Context, now time.Time, logf func(string, ...any)) {
	if now.Before(c.next) {
		return
	}
	c.next = now.Add(doltGrantsCheckEvery)
	grants, err := c.readGrants(ctx)
	if err != nil {
		logf("dolt grants check: reading the grants: %v", err)
		c.set(&attention.Item{
			Key:      doltGrantsKey,
			Kind:     attention.KindDoltGrantsMissing,
			Severity: attention.SeverityLow,
			Summary:  "grants unreadable: " + err.Error(),
		})
		return
	}
	var checked []string
	missing := 0
	for _, user := range []string{doltserver.GatewayUser, doltserver.GatewaySQLUser} {
		lines, ok := grants.Grants[user]
		if !ok {
			continue
		}
		checked = append(checked, user+"@"+doltserver.GatewayAccountHost)
		missing += len(doltserver.UngrantedDatabases(grants.Databases, lines))
	}
	list := strings.Join(checked, ", ")
	if list == "" {
		list = "none"
	}
	absent := doltGrantsAbsent(grants)
	absentLog := absent
	if absentLog == "" {
		absentLog = "none"
	}
	logf("dolt grants check: accounts checked %s; absent %s; databases read %d; missing grants %d",
		list, absentLog, len(grants.Databases), missing)
	text := doltGrantsMissing(grants)
	if absent != "" {
		if text == "" {
			text = "Dolt gateway accounts absent: " + absent
		} else {
			text += "; Dolt gateway accounts absent: " + absent
		}
	}
	if text == "" {
		c.set(nil)
		return
	}
	c.set(&attention.Item{
		Key:      doltGrantsKey,
		Kind:     attention.KindDoltGrantsMissing,
		Severity: attention.SeverityLow,
		Summary:  text,
	})
}

// readGrants calls the read seam within doltGrantsCheckBudget. A nil seam is an
// error, not a panic.
func (c *doltGrantsCheck) readGrants(ctx context.Context) (doltGrantsRead, error) {
	if c.read == nil {
		return doltGrantsRead{}, errors.New("the Dolt grants read is not wired")
	}
	ctx, cancel := context.WithTimeout(ctx, doltGrantsCheckBudget)
	defer cancel()
	return c.read(ctx)
}

// set replaces the held item; nil clears it.
func (c *doltGrantsCheck) set(it *attention.Item) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.item = it
}

// observed is the item the check holds, for the attention queue.
func (c *doltGrantsCheck) observed() []attention.Item {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.item == nil {
		return nil
	}
	return []attention.Item{*c.item}
}
