package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

const hostProbeBackupUpload = "backup upload"

// errBackupUploadNotPublished says the upload state exists only in the probe
// file the daemon reads in container mode; outside it, the read fails rather
// than reading as a host with nothing to upload (gt-vsn1yl).
var errBackupUploadNotPublished = errors.New("the backup upload state is published only in the probe file, which the daemon reads in container mode")

// backupUploadProbe is the optional host read for the upload duty: only the
// Mac's probe file carries it, so it stays off hostProbes and its fakes (gt-vsn1yl).
type backupUploadProbe interface {
	// BackupUpload is the published reading, nil for a file without the field.
	BackupUpload() (*hostprobe.Field[hostprobe.BackupUpload], error)
}

// BackupUpload is the probe file's field; a refused file is an error, never a
// nil field that would read as an installed uploader with no uploads (gt-vsn1yl).
func (p fileHostProbes) BackupUpload() (*hostprobe.Field[hostprobe.BackupUpload], error) {
	pr, err := p.probes()
	if err != nil {
		return nil, err
	}
	return pr.BackupUpload, nil
}

// BackupUpload reports the upload state as unreadable on the machine itself (gt-vsn1yl).
func (systemHostProbes) BackupUpload() (*hostprobe.Field[hostprobe.BackupUpload], error) {
	return nil, errBackupUploadNotPublished
}

// collectHostBackupUpload raises the upload duty's item from the published
// reading; a nil field raises nothing because the uploader is not installed,
// and a refused file keeps the item an earlier tick raised and raises the probe
// item (gt-vsn1yl).
func (s *attentionSources) collectHostBackupUpload(context.Context) ([]attention.Item, error) {
	// Only a test fake lacks the method: every production host is a
	// fileHostProbes or a systemHostProbes, and both implement it (gt-vsn1yl).
	probe, ok := s.host.(backupUploadProbe)
	if !ok {
		return nil, nil
	}
	field, err := probe.BackupUpload()
	if err != nil {
		return s.hostProbeFailed(hostProbeBackupUpload, err, attention.KindHostBackupUpload), nil
	}
	if field == nil {
		return nil, nil
	}
	lastGood := make(map[string]time.Time, 3)
	for kind, at := range map[string]time.Time{
		"forgejo-dump":  field.Value.ForgejoDump,
		"forgejo-repos": field.Value.ForgejoRepos,
		"dolt":          field.Value.Dolt,
	} {
		if !at.IsZero() {
			lastGood[kind] = at
		}
	}
	return attention.BackupUploadItems(field.Err, lastGood, s.now), nil
}
