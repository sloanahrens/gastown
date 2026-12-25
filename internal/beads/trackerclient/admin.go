package trackerclient

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
)

var _ beads.Admin = (*Client)(nil)

// Version refuses: the tracker records issues, not a bd build, so there is no
// version report to give.
func (c *Client) Version() (beads.VersionInfo, error) {
	return beads.VersionInfo{}, fmt.Errorf("Version: %w", ErrUnsupported)
}

// UpdateOffersFlag answers for a store with no bd behind it: the tracker
// client's writes go to the tracker, so no bd flag is offered and the caller
// that needs one hears that rather than a false "offered".
func (c *Client) UpdateOffersFlag(flag string) (bool, error) {
	return false, fmt.Errorf("the tracker client runs no bd, so it cannot offer bd update %s", flag)
}

// WriteCostSample refuses: the tracker client runs no bd, so it has no
// samples table to append to, and no request is sent.
func (c *Client) WriteCostSample(context.Context, beads.Sample) error {
	return fmt.Errorf("WriteCostSample: the tracker client runs no bd, so it cannot write a cost sample row")
}

// ReadCostSamples refuses: the tracker client runs no bd, so it has no
// samples table to read, and no request is sent.
func (c *Client) ReadCostSamples(context.Context, string, time.Time, int) ([]beads.Sample, error) {
	return nil, fmt.Errorf("ReadCostSamples: the tracker client runs no bd, so it cannot read cost sample rows")
}

// CheckUsageRecordRow refuses: the tracker client runs no bd, so it cannot
// check a row against a samples table, and no request is sent.
func (c *Client) CheckUsageRecordRow(context.Context, beads.UsageRecordRow) error {
	return fmt.Errorf("CheckUsageRecordRow: the tracker client runs no bd, so it cannot write a usage record row")
}

// WriteUsageRecord refuses: the tracker client runs no bd, so it has no
// samples table to append to, and no request is sent.
func (c *Client) WriteUsageRecord(context.Context, beads.UsageRecordRow) error {
	return fmt.Errorf("WriteUsageRecord: the tracker client runs no bd, so it cannot write a usage record row")
}

// ReadUsageRecords refuses: the tracker client runs no bd, so it has no
// samples table to read, and no request is sent.
func (c *Client) ReadUsageRecords(context.Context, time.Time, int) ([]beads.UsageRecordRow, error) {
	return nil, fmt.Errorf("ReadUsageRecords: the tracker client runs no bd, so it cannot read usage record rows")
}

// SchemaLevel refuses: the tracker knows the wire schema this client speaks,
// which is not the migration level of the store behind it.
func (c *Client) SchemaLevel() (int, error) {
	return 0, fmt.Errorf("SchemaLevel: %w", ErrUnsupported)
}

// configKey is where a key lives in the tracker's one config table: under the
// client's rig, like the importer writes it ("rig.gt.types.custom"), so rigs
// that share a tracker do not read each other's settings.
func (c *Client) configKey(key string) string { return "rig." + c.rig + "." + key }

// ConfigGet returns a configuration key's value, "" when it is unset.
// issue_prefix is the rig's prefix, which the tracker knows without a setting.
func (c *Client) ConfigGet(key string) (string, error) {
	if key == "issue_prefix" {
		return c.rig, nil
	}
	v, _, err := c.tc.ConfigGet(ctx(), c.configKey(key))
	return v, mapErr(err)
}

// ConfigSet sets a configuration key.
func (c *Client) ConfigSet(key, value string) error {
	return mapErr(c.tc.ConfigSet(ctx(), c.configKey(key), value))
}

// KVList returns every key-value pair the tracker holds.
func (c *Client) KVList() (map[string]string, error) {
	pairs, err := c.tc.KVList(ctx())
	return pairs, mapErr(err)
}

// KVGet returns key's value, or an error wrapping beads.ErrNotFound when the
// tracker holds no such key.
func (c *Client) KVGet(key string) (string, error) {
	v, ok, err := c.tc.KVGet(ctx(), key)
	if err != nil {
		return "", mapErr(err)
	}
	if !ok {
		return "", fmt.Errorf("tracker: kv %s: %w", key, beads.ErrNotFound)
	}
	return v, nil
}

// KVSet stores value at key, replacing what the tracker held there.
func (c *Client) KVSet(key, value string) error {
	return mapErr(c.tc.KVSet(ctx(), key, value))
}

// CountIssues counts the rig's durable issues, closed ones included and wisps
// not.
func (c *Client) CountIssues() (int, error) {
	st, err := c.tc.Stats(ctx(), c.rig)
	if err != nil {
		return 0, mapErr(err)
	}
	return st.Total, nil
}

// StatsJSON returns bd stats --json's summary for the rig.
func (c *Client) StatsJSON() ([]byte, error) {
	st, err := c.tc.Stats(ctx(), c.rig)
	if err != nil {
		return nil, mapErr(err)
	}
	b, err := json.Marshal(map[string]any{"summary": map[string]int{
		"total_issues": st.Total, "open_issues": st.ByStatus["open"], "in_progress_issues": st.ByStatus["in_progress"],
		"closed_issues": st.ByStatus["closed"], "hooked_issues": st.ByStatus["hooked"], "deferred_issues": st.ByStatus["deferred"],
	}})
	return b, err
}

// MolWispList returns the rig's wisps that are not closed.
func (c *Client) MolWispList() ([]*beads.Issue, error) {
	all, err := c.tc.ListAll(ctx(), api.ListFilter{Rig: c.rig, Ephemeral: true, IncludeInfra: true})
	if err != nil {
		return nil, mapErr(err)
	}
	return issues(all), nil
}

// WispGCCandidates returns the ids of the rig's open wisps last updated at
// least age ago, which `bd mol wisp gc` would delete. Wisps in progress,
// closed wisps and wisps an open issue blocks are never candidates.
func (c *Client) WispGCCandidates(age time.Duration) ([]string, error) {
	open, err := c.tc.ListAll(ctx(), api.ListFilter{Rig: c.rig, Ephemeral: true, IncludeInfra: true, Statuses: []string{"open"}})
	if err != nil {
		return nil, mapErr(err)
	}
	cutoff := time.Now().Add(-age)
	var old []string
	for _, w := range open {
		if !w.UpdatedAt.After(cutoff) {
			old = append(old, w.ID)
		}
	}
	if len(old) == 0 {
		return nil, nil
	}
	// BlockedBy is filled by a read of named issues, not by a list.
	full, err := c.tc.ShowMany(ctx(), old)
	if err != nil {
		return nil, mapErr(err)
	}
	var out []string
	for _, id := range old {
		if w, ok := full[id]; ok && len(w.BlockedBy) == 0 {
			out = append(out, id)
		}
	}
	return out, nil
}

// journalOps maps the tracker's event ops to bd's journal ops; any op not
// listed (a title change, a label, a reopen) is an update.
var journalOps = map[string]string{
	"created": "create", "closed": "close", "deleted": "delete", "commented": "comment",
	"dependency_added": "dep_add", "dependency_removed": "dep_remove",
}

// EventsTail reads journal records with seq above since, at most limit of them
// (0 = all). A since below the oldest retained record is an
// *beads.EventsTruncatedError.
func (c *Client) EventsTail(since int64, limit int) (*beads.EventsPage, error) {
	ask := 0
	if limit > 0 {
		ask = limit + 1 // one more than wanted tells whether records follow
	}
	page, err := c.tc.Events(ctx(), since, ask)
	if err != nil {
		return nil, mapErr(err)
	}
	if page.FirstSeq > 0 && since < page.FirstSeq-1 {
		return nil, &beads.EventsTruncatedError{Since: since, Floor: page.FirstSeq, Head: page.NextAfter}
	}
	out := &beads.EventsPage{NextSince: since}
	events := page.Events
	if limit > 0 && len(events) > limit {
		events, out.More = events[:limit], true
	}
	for _, e := range events {
		if createTimeEvent(e) {
			out.NextSince = e.Seq
			continue
		}
		op := journalOps[e.Op]
		if op == "" {
			op = "update"
		}
		out.Records = append(out.Records, beads.EventRecord{Seq: e.Seq, TS: ts(e.TS), Op: op, IssueID: e.IssueID, Actor: e.Actor, Status: eventStatus(e)})
		out.NextSince = e.Seq
	}
	return out, nil
}

// createTimeEvent reports whether e is a create-time row: an update with no
// old value setting a field the create fills. Notes keeps its own record.
func createTimeEvent(e api.Event) bool {
	if e.Op != "updated" || e.OldValue != nil || e.NewValue == nil || e.Comment == nil {
		return false
	}
	switch *e.Comment {
	case "description", "acceptance_criteria", "priority", "issue_type", "assignee":
		return true
	}
	return false
}

// eventStatus is the issue's status after the change, which the tracker
// records in the event's payload; "" for a delete.
func eventStatus(e api.Event) string {
	var p struct {
		Status string `json:"status"`
	}
	if len(e.Payload) == 0 || json.Unmarshal(e.Payload, &p) != nil {
		return ""
	}
	return p.Status
}
