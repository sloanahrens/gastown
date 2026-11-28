package daemon

import (
	"context"
	"errors"
	"io/fs"

	"github.com/steveyegge/gastown/internal/attention"
)

// staleWrapperCollector raises the stale-wrapper item for the revision the Mac
// wrapper last recorded, read against the town's repository (gt-2gh3jz).
type staleWrapperCollector struct {
	// read returns the revision file's bytes; a missing file is the empty text.
	read    func(context.Context) ([]byte, error)
	history wrapperHistory
	// own is the daemon's build commit, the head judgeWrapper counts to.
	own string
}

// collect judges the recorded wrapper revision and returns the item when the
// town cannot match it to its build. A read that fails for any reason other
// than absence, and a judge that fails, are returned so the tick keeps an
// earlier item rather than clearing it (gt-2gh3jz).
func (c *staleWrapperCollector) collect(ctx context.Context) ([]attention.Item, error) {
	text, err := c.read(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		text, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	reading, err := judgeWrapper(c.history, c.own, string(text))
	if err != nil {
		return nil, err
	}
	item, ok := attention.StaleWrapperItem(reading)
	if !ok {
		return nil, nil
	}
	return []attention.Item{item}, nil
}
