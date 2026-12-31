package daemon

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandRunnerSet holds the post-land runner of each rig, so the attention
// collector can ask each for the alarms its durable pending entries imply. The
// collector reads the rigs' own state; there is no store of alarms apart from it
// (gt-gg9hv.7.1).
type postLandRunnerSet struct {
	mu      sync.Mutex
	runners map[string]*landworker.PostLandRunner
	// paths is each rig's checkout, where its own settings file lives.
	paths map[string]string
}

// setSettingsPath records where the rig's settings file is, so the collector can
// say when it cannot be read.
func (s *postLandRunnerSet) setSettingsPath(rig, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paths == nil {
		s.paths = map[string]string{}
	}
	s.paths[rig] = path
}

func (s *postLandRunnerSet) settingsPath(rig string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paths[rig]
}

// set registers the rig's runner, replacing an earlier one of the same name.
func (s *postLandRunnerSet) set(rig string, r *landworker.PostLandRunner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runners == nil {
		s.runners = map[string]*landworker.PostLandRunner{}
	}
	s.runners[rig] = r
}

// get returns the rig's post-land runner, nil when the rig has none.
func (s *postLandRunnerSet) get(rig string) *landworker.PostLandRunner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runners[rig]
}

// sorted returns the rigs' names and runners in name order, so the queue is the
// same list every tick.
func (s *postLandRunnerSet) sorted() ([]string, []*landworker.PostLandRunner) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.runners))
	for name := range s.runners {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]*landworker.PostLandRunner, len(names))
	for i, name := range names {
		out[i] = s.runners[name]
	}
	return names, out
}

// collectPostLandUnknown derives the post-land alarms from each rig's durable
// pending entries: one item per landed commit whose status context never reached
// a verdict before the configured timeout (CI stopped reporting, so the check is
// silent), one per rig whose pending store cannot be read or written, and one per
// rig whose bound dropped entries. Nothing is stored apart from the entries
// themselves, so an item cannot be lost between a callback and a save, and a
// restarted daemon derives the same items from the same entries. An unreadable
// store is an item, never zero alarms. Low severity is the starved tier's: the
// check is unmeasured, not known bad. The key is the rig and landed commit, or the
// rig alone for a store problem, so a rerun raises no second item (gt-gg9hv.7.1,
// gt-gg9hv.7.2; the 24 hour townhealth reading is the backstop).
func (s *attentionSources) collectPostLandUnknown(context.Context) ([]attention.Item, error) {
	rigs, runners := s.d.postLandRunners.sorted()
	var out []attention.Item
	for i, runner := range runners {
		rig := rigs[i]
		// A settings file that cannot be read turns status mode off: a landing
		// then records no pending verdict and none is ever reached. That is an
		// item at once, not only a log line (gt-gg9hv.7.1).
		if path := s.d.postLandRunners.settingsPath(rig); path != "" {
			if _, serr := rigPostLandStatusContextErr(path); serr != nil {
				out = append(out, attention.Item{
					Key: "post-land-settings-unreadable:" + rig, Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
					Rig: rig,
					Summary: fmt.Sprintf("the settings file of %s cannot be read, so post-land status mode is off and landings record no verdict until it can be: %s",
						rig, landworker.SanitizeStatusText(serr.Error())),
				})
			}
		}
		alarms, err := runner.Alarms(s.now)
		if err != nil {
			// An unreadable store is an item at once, never zero alarms; it is
			// the same condition the runner's own failure count reports, so one
			// item (keyed by rig) stands for both.
			f := landworker.PostLandStoreFailure{Rig: rig, Error: err.Error()}
			out = append(out, attention.Item{
				Key: f.Key(), Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
				Rig: rig, Summary: f.Summary(),
			})
			continue
		}
		// A store that reads but cannot be written fails the runner's passes: after
		// PostLandStatusStoreFailureAfter of them the safety net is blind.
		if f := runner.StoreFailure(); f != nil {
			out = append(out, attention.Item{
				Key: f.Key(), Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
				Rig: f.Rig, Summary: f.Summary(),
			})
		}
		for _, u := range alarms.Unknown {
			out = append(out, attention.Item{
				Key: u.Key(), Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
				Rig: u.Rig, SHA: u.SHA, Summary: u.Summary(),
			})
		}
		if d := alarms.Dropped; d != nil {
			out = append(out, attention.Item{
				Key: "post-land-dropped:" + rig, Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
				Rig: rig, SHA: d.Oldest,
				Summary: fmt.Sprintf("%d pending post-land verdicts for %s were dropped at the bound (oldest %s): their checks never reached a verdict", d.Count, rig, short12(d.Oldest)),
			})
		}
	}
	// The landed-integration check is a runner of its own, so its silences are
	// items too; the items above are unchanged (gt-qnn5lq).
	irigs, irunners := s.d.postLandIntegrationRunners.sorted()
	for i, runner := range irunners {
		rig := irigs[i]
		// An unreadable settings file turns the landed-integration check off, so
		// no verdict is ever reached: that is an item at once, not only a log
		// line (gt-841c96).
		if path := s.d.postLandIntegrationRunners.settingsPath(rig); path != "" {
			if _, serr := rigPostLandStatusContextErr(path); serr != nil {
				out = append(out, attention.Item{
					Key: "post-land-integration-settings-unreadable:" + rig, Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow,
					Rig: rig,
					Summary: fmt.Sprintf("%s settings for %s cannot be read, so the check is off until it can be: %s",
						postLandIntegrationItemPrefix, rig, landworker.SanitizeStatusText(serr.Error())),
				})
			}
		}
		out = append(out, postLandIntegrationItems(rig, runner, s.now)...)
		// The scheduled-run watcher's items are read through the same set.
		out = append(out, postLandScheduleItems(rig, s.d.postLandIntegrationRunners.schedule(rig))...)
	}
	return out, nil
}

// postLandScheduleItems derives one rig's scheduled-run items from its watcher's
// snapshot, which the watcher's last poll left: the judged run when it failed or
// was canceled, the read or write error of its state, and the filing error of a
// red run that has no bead. A nil watcher or one that has not polled gives none, and
// so does a successful run with neither error set.
func postLandScheduleItems(rig string, j *postLandSchedule) []attention.Item {
	if j == nil {
		return nil
	}
	rec, polled := j.snapshot()
	if !polled {
		return nil
	}
	item := func(key, summary, sha string) attention.Item {
		return attention.Item{Key: key, Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow, Rig: rig, SHA: sha, Summary: summary}
	}
	var out []attention.Item
	where := fmt.Sprintf("%s scheduled run %s of %s", postLandIntegrationItemPrefix, landworker.SanitizeStatusText(rec.URL), rig)
	switch rec.Status {
	case forgejo.RunStatusFailure:
		out = append(out, item(fmt.Sprintf("%s-schedule-red:%s:%d", postLandIntegrationItemPrefix, rig, rec.RunID),
			fmt.Sprintf("%s failed at %s", where, short12(rec.Commit)), rec.Commit))
	case forgejo.RunStatusCancelled:
		out = append(out, item(fmt.Sprintf("%s-schedule-canceled:%s:%d", postLandIntegrationItemPrefix, rig, rec.RunID),
			fmt.Sprintf("%s was canceled at %s", where, short12(rec.Commit)), rec.Commit))
	}
	if rec.ReadError != "" {
		out = append(out, item(postLandIntegrationItemPrefix+"-schedule-unreadable:"+rig,
			fmt.Sprintf("%s scheduled-run state of %s has an error, so newer runs may go unjudged: %s", postLandIntegrationItemPrefix, rig, landworker.SanitizeStatusText(rec.ReadError)), ""))
	}
	if rec.FileError != "" {
		// The file error names its own run, so the summary is the text alone.
		out = append(out, item(postLandIntegrationItemPrefix+"-schedule-unfiled:"+rig, landworker.SanitizeStatusText(rec.FileError), ""))
	}
	return out
}

// postLandIntegrationItems derives one landed-integration runner's items under
// the integration prefix, so the two checks' items never collide (gt-qnn5lq).
func postLandIntegrationItems(rig string, runner *landworker.PostLandRunner, now time.Time) []attention.Item {
	add := func(out []attention.Item, key, summary, sha string) []attention.Item {
		return append(out, attention.Item{Key: key, Kind: attention.KindPostLandUnknown, Severity: attention.SeverityLow, Rig: rig, SHA: sha, Summary: summary})
	}
	alarms, err := runner.Alarms(now)
	if err != nil {
		// An unreadable store is an item at once, never zero alarms.
		return add(nil, postLandIntegrationItemPrefix+"-store-failure:"+rig, fmt.Sprintf("%s verdicts for %s cannot be read or written, so no verdict is reached: %s", postLandIntegrationItemPrefix, rig, landworker.SanitizeStatusText(err.Error())), "")
	}
	var out []attention.Item
	if f := runner.StoreFailure(); f != nil {
		out = add(out, postLandIntegrationItemPrefix+"-store-failure:"+rig, fmt.Sprintf("%s verdicts for %s cannot be read or written, so no verdict is reached: %s", postLandIntegrationItemPrefix, rig, f.Error), "")
	}
	for _, u := range alarms.Unknown {
		summary := fmt.Sprintf("%s verdict unknown for %s (%s): the %q status is %s", postLandIntegrationItemPrefix, short12(u.SHA), rig, u.Context, u.State)
		if u.Orphan != "" {
			summary = fmt.Sprintf("%s verdict unknown for %s (%s): the run %s ended and the %q status is still %s", postLandIntegrationItemPrefix, short12(u.SHA), rig, u.Orphan, u.Context, u.State)
		}
		out = add(out, postLandIntegrationItemPrefix+"-unknown:"+rig+":"+u.SHA, summary, u.SHA)
	}
	if d := alarms.Dropped; d != nil {
		out = add(out, postLandIntegrationItemPrefix+"-dropped:"+rig, fmt.Sprintf("%s dropped %d pending verdicts for %s at the bound (oldest %s): their checks never reached a verdict", postLandIntegrationItemPrefix, d.Count, rig, short12(d.Oldest)), d.Oldest)
	}
	return out
}

// short12 is the first twelve characters of a commit.
func short12(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
