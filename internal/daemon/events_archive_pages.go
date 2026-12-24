package daemon

// eventsArchivePageSize is the rows one keyset page asks for;
// eventsArchiveFirstID sorts before every event UUID (gt-p0aktb).
const (
	eventsArchivePageSize = 200
	eventsArchiveFirstID  = "00000000-0000-0000-0000-000000000000"
)

// eventsArchivePages collects up to limit unarchived events, oldest first,
// from keyset pages read after (at, id). The first page is after
// (since, eventsArchiveFirstID), or unbounded when since is empty; each next
// page is after the last row read. It stops at the bound or a short page, and
// a page error returns no rows.
func eventsArchivePages(read func(at, id string) (archiveEvents, error), since string, archived map[string]bool, limit int) (archiveEvents, error) {
	at, id := "", ""
	if since != "" {
		at, id = since, eventsArchiveFirstID
	}
	return eventsArchivePagesAfter(read, at, id, archived, limit)
}

// eventsArchivePagesAfter is eventsArchivePages whose first page starts after
// the cursor (at, id); with at and id both empty it reads from the oldest row.
func eventsArchivePagesAfter(read func(at, id string) (archiveEvents, error), at, id string, archived map[string]bool, limit int) (archiveEvents, error) {
	var out archiveEvents
	for len(out.Rows) < limit {
		page, err := read(at, id)
		if err != nil {
			return archiveEvents{}, err
		}
		out.Columns = page.Columns
		atCol, idCol, err := eventsWatermarkColumns(page.Columns)
		if err != nil {
			return archiveEvents{}, err
		}
		for _, row := range page.Rows {
			if len(out.Rows) < limit && !archived[row[idCol]] {
				out.Rows = append(out.Rows, row)
			}
		}
		if len(page.Rows) < eventsArchivePageSize {
			break
		}
		last := page.Rows[len(page.Rows)-1]
		at, id = last[atCol], last[idCol]
	}
	return out, nil
}
