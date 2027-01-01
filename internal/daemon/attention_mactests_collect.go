package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeMacTests = "Mac tests"

// errMacTestsNotPublished says the Mac test state exists only in the probe
// file; outside container mode the read fails with this so the duty raises its
// probe item rather than silence.
var errMacTestsNotPublished = errors.New("the Mac test state is published only in the probe file, which the daemon reads in container mode")

// macTestsStampFile is the stamp file: when the Mac test result first stopped matching this commit.
type macTestsStampFile struct {
	UnmatchedSince time.Time `json:"unmatched_since"`
}

// MacTests is the probe file's field; a refused file is an error, never a nil
// field that would read as no Mac test result.
func (p fileHostProbes) MacTests() (*hostprobe.Field[hostprobe.MacTests], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.MacTests, nil
}

func (systemHostProbes) MacTests() (*hostprobe.Field[hostprobe.MacTests], error) {
	return nil, errMacTestsNotPublished
}

// macTestsUnmatchedSince is the time the two-hour rule counts from. A matched
// result removes the stamp. An unmatched one keeps the time it holds, or writes
// now when the stamp is absent, not JSON, or holds no time. An empty path keeps
// no stamp.
func macTestsUnmatchedSince(path string, matched bool, now time.Time) (time.Time, error) {
	if path == "" {
		return now, nil
	}
	if matched {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return time.Time{}, err
		}
		return now, nil
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, err
	}
	var rec macTestsStampFile
	if json.Unmarshal(data, &rec) == nil && !rec.UnmatchedSince.IsZero() {
		return rec.UnmatchedSince, nil
	}
	if err := atomicfile.EnsureDirAndWriteJSON(path, macTestsStampFile{UnmatchedSince: now}); err != nil {
		return time.Time{}, err
	}
	return now, nil
}

// collectHostMacTests raises the Mac test duty's item from the published
// reading; a refused file keeps the item an earlier tick raised and raises the
// probe item. Without a matching result the item waits two hours from when the
// stamp file first saw it unmatched, so a daemon roll does not restart the wait.
func (s *attentionSources) collectHostMacTests(context.Context) ([]attention.Item, error) {
	field, err := s.host.MacTests()
	if err != nil {
		return s.hostProbeFailed(hostProbeMacTests, err, attention.KindHostMacTests), nil
	}
	var own string
	if s.ownCommit != nil {
		own = s.ownCommit()
	}
	var failure string
	var run hostprobe.MacTests
	if field != nil {
		failure, run = field.Err, field.Value
	}
	since, err := macTestsUnmatchedSince(s.macTestsStamp, attention.MacTestsCommitMatches(run.Commit, own), s.now)
	if err != nil {
		return nil, err
	}
	items := attention.MacTestsItems(failure, run, own, since, s.now)
	if field == nil && len(items) != 0 {
		items[0].Summary += "; the probe file has no mac_tests field"
	}
	return items, nil
}
