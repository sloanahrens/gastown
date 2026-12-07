package schedulerrun

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/scheduler/capacity"
	"github.com/steveyegge/gastown/internal/style"
)

// ContextInfo is one scheduled bead as the operator surfaces show it: the
// sling context reconciled with the readiness of the work bead it carries.
type ContextInfo struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	TargetRig string `json:"target_rig"`
	Blocked   bool   `json:"blocked,omitempty"`
	// MergePending is set when the bead is held not because a blocker is open
	// but because a blocker was submitted and its merge request has not landed.
	// Operators need to distinguish the two: the first is normal waiting, the
	// second means "look at the merge queue" (gt-0r0z).
	MergePending bool `json:"merge_pending,omitempty"`
	// BlockerMR is the open merge request holding the bead back, when known.
	BlockerMR string `json:"blocker_mr,omitempty"`
}

// contextRecord is one open sling context bead together with the beads
// database it lives in.
type contextRecord struct {
	issue    *beads.Issue
	workDir  string
	beadsDir string
}

// assessment is one scheduled context judged against its work bead: whether
// the bead still exists, whether it is blocked, and whether it may dispatch.
type assessment struct {
	context        contextRecord
	fields         *capacity.SlingContextFields
	info           beadStatusInfo
	found          bool
	blocked        bool
	blockedUnknown bool
	mergePending   bool   // a blocker is submitted but unmerged (gt-0r0z)
	mergePendingMR string // the open MR holding it back
	ready          bool
}

// beadStatusInfo holds batch-fetched bead status, title, and labels.
type beadStatusInfo struct {
	Status string
	Title  string
	Labels []string
	// Dependencies carries the blocking edges declared by this bead, when the
	// query that filled this struct returned them. Only `bd show --json` does;
	// the lighter query paths leave it nil, and a nil dependency list means
	// "no merge-aware gating" — which is the pre-gt-0r0z behavior.
	Dependencies []beads.IssueDep
}

// warnf writes a dispatch warning to w, defaulting to stderr. Callers on the
// daemon heartbeat pass the daemon's writer so the line lands in its log.
func warnf(w io.Writer, format string, args ...interface{}) {
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, format, args...)
}

// scanStateWarner rate-limits the unreadable-scan-state warning by town. The
// daemon heartbeat reads the scan state once a minute in this process, so a
// runtime directory that stays unreadable would otherwise repeat the same line
// on every cycle; one line per scan ceiling keeps it visible without filling the
// log. Process-local, like crossRigEscalations: a restarted daemon reports the
// condition again, which is what a new process should do.
type scanStateWarner struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// shouldWarn reports whether a warning for key speaks now, and records now when
// it does. A clock that steps back warns rather than suppressing the line.
func (s *scanStateWarner) shouldWarn(key string, now time.Time, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.last[key]; ok && !now.Before(last) && now.Sub(last) < window {
		return false
	}
	if s.last == nil {
		s.last = make(map[string]time.Time)
	}
	s.last[key] = now
	return true
}

// slingContextScanWarnings is the heartbeat's debounce state.
var slingContextScanWarnings scanStateWarner

func beadsForContextRecord(rec contextRecord) beads.Client {
	return beads.NewWithBeadsDir(rec.workDir, rec.beadsDir)
}

// ListScheduled returns one ContextInfo per open sling context whose work bead
// is still claimable. It reconciles sling context beads with work bead
// readiness to mark blocked status, and uses a batch fetch for work bead info
// to avoid N+1 subprocess spawns.
func ListScheduled(townRoot string) ([]ContextInfo, error) {
	return listScheduledWith(townRoot, contextStore{})
}

// listScheduledWith is ListScheduled reading and judging through store; the
// zero value is production. A scan that fails lists nothing: a partial answer
// would read as "only these are scheduled".
func listScheduledWith(townRoot string, store contextStore) ([]ContextInfo, error) {
	// The operator's listing always reads every database: answering "nothing
	// is scheduled" from the heartbeat's skip would be a wrong answer to a
	// direct question (gt-66e5d).
	contexts, err := store.readAllFresh(townRoot)
	if err != nil {
		return nil, fmt.Errorf("listing sling contexts: %w", err)
	}
	assessments, err := assessScheduledContexts(townRoot, contexts, store, nil)
	if err != nil {
		return nil, err
	}
	return contextInfosFromAssessments(assessments), nil
}

// ListAllSlingContexts returns all open sling context beads across all rig
// beads dirs. Sling contexts are created in the target rig's beads dir
// (GH#3468), so we scan HQ plus all rig dirs.
//
// Deduplicates by context ID: different search dirs can resolve to the same
// underlying beads DB (e.g., when a rig's top-level .beads is a redirect to
// mayor/rig/.beads), and both paths would otherwise return the same contexts.
//
// It always reads every database: the heartbeat's skip (gt-66e5d) is for the
// dispatch cycle, and an operator asking for the contexts gets an answer read
// now.
func ListAllSlingContexts(townRoot string) ([]*beads.Issue, error) {
	records, err := scanAllSlingContextRecords(townRoot)
	if err != nil {
		return nil, err
	}
	all := make([]*beads.Issue, 0, len(records))
	for _, rec := range records {
		all = append(all, rec.issue)
	}
	return all, nil
}

// listAllSlingContextRecords is the dispatch heartbeat's and cycle's read of
// the open sling contexts. It answers with none without opening a store while a
// full scan found none, no context has been created since that scan started,
// and the scan started less than beads.SlingContextScanMaxAge ago (gt-66e5d).
// It reads partially (gt-xhurru): failed stores are named and only an all-store failure is an error.
//
// The read is a literal here rather than a call to scanAllSlingContextRecords
// so this function is the heartbeat's one read of the stores, with the skip in
// front of it; the operator surfaces go through scanAllSlingContextRecords
// instead. The bd call has to stay declared in this function: the census charges
// a read to the nearest function outside internal/beads, and
// censusCallerBudgets keys the heartbeat's row to this name (gt-gojo0), so
// routing the read through a helper would re-key the row.
func listAllSlingContextRecords(townRoot string, w io.Writer) ([]contextRecord, []string, error) {
	recs, errs := beads.ListOpenSlingContextRecordsPartial(townRoot)
	return listAllSlingContextRecordsScan(townRoot, contextRecordsFrom(recs), errs, w)
}

// contextPartialScan reads the sling contexts of the stores that answered, one
// error per store that did not.
type contextPartialScan func(townRoot string) ([]contextRecord, []error)

// listAllSlingContextRecordsScan is the heartbeat's read of records beside errs.
func listAllSlingContextRecordsScan(townRoot string, records []contextRecord, errs []error, w io.Writer) ([]contextRecord, []string, error) {
	var skipped []string
	full := func(string) ([]contextRecord, error) {
		if len(errs) == 0 {
			return records, nil
		}
		dirs, dirErr := beads.SlingContextSearchDirs(townRoot)
		stores := make(map[string]bool, len(dirs))
		for _, dir := range dirs {
			stores[beads.ResolveBeadsDir(dir)] = true
		}
		// Only every store failing fails the read; answering stores with no
		// context still dispatch from their peers.
		if dirErr != nil || len(errs) >= len(stores) {
			return nil, errors.Join(errs...)
		}
		skipped = make([]string, len(errs))
		for i, storeErr := range errs {
			warnf(w, "%s Warning: skipping unreadable sling-context store: %v\n", style.Dim.Render("⚠"), storeErr)
			skipped[i] = storeErr.Error()
		}
		return records, nil
	}
	record := func(townRoot string, started time.Time, found bool) error {
		// A skipped store may hold the only context: never record the scan as empty.
		return beads.RecordSlingContextScan(townRoot, started, found || len(skipped) > 0)
	}
	kept, err := listAllSlingContextRecordsWith(townRoot, time.Now, full, record, w)
	return kept, skipped, err
}

// listAllSlingContextRecordsWith is listAllSlingContextRecords reading through
// scan at now, recording the outcome through record (nil is
// beads.RecordSlingContextScan). Warnings go to w, defaulting to stderr.
func listAllSlingContextRecordsWith(townRoot string, now func() time.Time, scan contextScan, record contextScanRecorder, w io.Writer) ([]contextRecord, error) {
	if record == nil {
		record = beads.RecordSlingContextScan
	}
	started := now()
	empty, skipErr := beads.SlingContextScanIsEmpty(townRoot, started)
	if skipErr == nil && empty {
		return nil, nil
	}
	// An unreadable stamp or marker falls through to the full scan: the skip
	// may only rest on evidence that was read. The read is reported rather than
	// swallowed, so a runtime directory the daemon cannot read is visible; one
	// town hears it once per scan ceiling rather than on every heartbeat.
	if skipErr != nil && slingContextScanWarnings.shouldWarn(townRoot, started, beads.SlingContextScanMaxAge) {
		warnf(w, "%s Warning: reading the sling-context scan state failed; reading every database: %v\n", style.Dim.Render("⚠"), skipErr)
	}
	records, err := scan(townRoot)
	if err != nil {
		// A scan that failed says nothing about what is scheduled, so it leaves
		// the marker as it was rather than recording an answer it did not get.
		return nil, err
	}
	if err := record(townRoot, started, len(records) > 0); err != nil {
		// The scan already answered; a marker it could not write only costs the
		// next scan its skip, so it never fails this one.
		warnf(w, "%s Warning: could not record the sling-context scan: %v\n", style.Dim.Render("⚠"), err)
	}
	return records, nil
}

// scanAllSlingContextRecords reads every open sling context from every
// database, without the heartbeat's skip. The operator surfaces and the
// `gt scheduler` commands use it: a listing must show what is scheduled even
// while the heartbeat would answer from its marker (gt-66e5d).
func scanAllSlingContextRecords(townRoot string) ([]contextRecord, error) {
	recs, err := beads.ListOpenSlingContextRecords(townRoot)
	if err != nil {
		return nil, err
	}
	return contextRecordsFrom(recs), nil
}

// contextRecordsFrom converts the beads package's records to the scheduler's.
func contextRecordsFrom(recs []beads.SlingContextRecord) []contextRecord {
	records := make([]contextRecord, 0, len(recs))
	for _, r := range recs {
		records = append(records, contextRecord{issue: r.Issue, workDir: r.WorkDir, beadsDir: r.BeadsDir})
	}
	return records
}

// contextScan reads every open sling context the town has. nil is the
// production scan, which issues one store read per search dir.
type contextScan func(townRoot string) ([]contextRecord, error)

// contextScanRecorder records a full scan's start and outcome. nil is
// beads.RecordSlingContextScan.
type contextScanRecorder func(townRoot string, startedAt time.Time, found bool) error

// workBeadInfoFetch reads the status of the named work beads, keyed by ID.
// nil is the production batch fetch.
type workBeadInfoFetch func(townRoot string, ids []string) map[string]beadStatusInfo

// contextCloser closes one sling context with a reason. nil writes bd.
type contextCloser func(rec contextRecord, reason string) error

// contextStore is the sling-context surface one dispatch cycle touches: the
// read at the top of the cycle, the closes the cleanup writes against that
// same read, and the work-bead reads that judge it. The zero value is
// production. A cycle builds the value once and hands it to every step, so the
// steps cannot each read the town again.
type contextStore struct {
	scan    contextScan
	partial contextPartialScan
	status  workBeadInfoFetch
	close   contextCloser
	blocked blockedWorkQuery
}

func (s contextStore) readAll(townRoot string, w io.Writer) ([]contextRecord, []string, error) {
	if s.partial != nil {
		records, errs := s.partial(townRoot)
		return listAllSlingContextRecordsScan(townRoot, records, errs, w)
	}
	if s.scan != nil {
		recs, err := s.scan(townRoot)
		return recs, nil, err
	}
	return listAllSlingContextRecords(townRoot, w)
}

// readAllFresh reads every database without the heartbeat's skip. The operator
// listing uses it so the answer is read now rather than from a scan marker
// (gt-66e5d).
func (s contextStore) readAllFresh(townRoot string) ([]contextRecord, error) {
	if s.scan != nil {
		return s.scan(townRoot)
	}
	return scanAllSlingContextRecords(townRoot)
}

func (s contextStore) workBeadInfo(townRoot string, ids []string) map[string]beadStatusInfo {
	if s.status != nil {
		return s.status(townRoot, ids)
	}
	return batchFetchBeadInfoByIDs(townRoot, ids)
}

func (s contextStore) closeContext(rec contextRecord, reason string) error {
	if s.close != nil {
		return s.close(rec, reason)
	}
	return beads.CloseSlingContext(beadsForContextRecord(rec), rec.issue.ID, reason)
}

// blockedQuery is the read behind listBlockedWorkBeadIDStatesWithRunner: nil
// is the production `bd blocked` per beads database.
func (s contextStore) blockedQuery() blockedWorkQuery {
	if s.blocked != nil {
		return s.blocked
	}
	return runBlockedWorkQuery
}

// cycleContexts is one dispatch cycle's view of the open sling contexts: it
// reads them once, lets the cleanup close the stale ones against that same
// read, and assesses what survives. The read is shared, so a cycle costs one
// sling-context scan (one store read per search dir) rather than one scan per
// step (gt-pjcpb).
//
// Staleness is bounded by the cycle and nothing else: a context opened after
// this read is not seen until the next cycle, and a context this cycle's
// cleanup closed is gone from every step after it.
func cycleContexts(townRoot string, cleanup bool, store contextStore, w io.Writer) ([]assessment, error) {
	assessments, _, err := cycleContextsReporting(townRoot, cleanup, store, w)
	return assessments, err
}

// cycleContextsReporting is cycleContexts also returning the unreachable stores.
func cycleContextsReporting(townRoot string, cleanup bool, store contextStore, w io.Writer) ([]assessment, []string, error) {
	contexts, skipped, err := store.readAll(townRoot, w)
	if err != nil {
		if cleanup {
			return nil, skipped, fmt.Errorf("cleaning stale scheduler contexts: %w", err)
		}
		return nil, skipped, err
	}
	if cleanup {
		contexts = closeStaleContexts(townRoot, contexts, store, w)
	}
	assessments, blockedErr := assessScheduledContexts(townRoot, contexts, store, w)
	return assessments, skipped, blockedErr
}

// closeStaleContexts closes the invalid, circuit-broken and stale contexts of
// one cycle's read and returns the records that survive, which is what the
// rest of that cycle reads.
//
// A close that fails keeps its context in the result: the store still has it
// open, so reporting the cycle without it would hide a context the cleanup
// could not reach. The failure is logged once with the context id, and the
// next cycle retries the close.
func closeStaleContexts(townRoot string, contexts []contextRecord, store contextStore, w io.Writer) []contextRecord {
	kept := make([]contextRecord, 0, len(contexts))

	// First pass: close invalid and circuit-broken contexts, collect work bead IDs
	// that need status checks for stale detection.
	var staleCheckContexts []contextRecord
	var staleCheckFields []*capacity.SlingContextFields
	for _, ctx := range contexts {
		fields := beads.ParseSlingContextFields(ctx.issue.Description)
		if fields == nil {
			if err := store.closeContext(ctx, "invalid-context"); err != nil {
				warnCloseFailure(w, ctx, "invalid-context", err)
				kept = append(kept, ctx)
			}
			continue
		}
		if fields.DispatchFailures >= MaxDispatchFailures {
			if err := store.closeContext(ctx, "circuit-broken"); err != nil {
				warnCloseFailure(w, ctx, "circuit-broken", err)
				kept = append(kept, ctx)
			}
			continue
		}
		staleCheckContexts = append(staleCheckContexts, ctx)
		staleCheckFields = append(staleCheckFields, fields)
	}

	if len(staleCheckContexts) == 0 {
		return kept
	}

	// Collect work bead IDs to fetch
	workBeadIDs := make([]string, 0, len(staleCheckFields))
	for _, fields := range staleCheckFields {
		workBeadIDs = append(workBeadIDs, fields.WorkBeadID)
	}

	// Batch-fetch work bead info for only the specific IDs we need
	workBeadInfo := store.workBeadInfo(townRoot, workBeadIDs)

	// Second pass: close contexts whose work beads are stale.
	// Note: in_progress is intentionally excluded — the work bead is being
	// actively worked, and bd ready won't return it, so the dispatch query
	// already prevents re-dispatch. The context stays open until the polecat
	// finishes and the bead transitions to closed/tombstone.
	for i, ctx := range staleCheckContexts {
		fields := staleCheckFields[i]
		info, found := workBeadInfo[fields.WorkBeadID]
		if found && (info.Status == "hooked" || info.Status == "closed" || info.Status == "tombstone") {
			if err := store.closeContext(ctx, "stale-work-bead"); err != nil {
				warnCloseFailure(w, ctx, "stale-work-bead", err)
				kept = append(kept, ctx)
			}
			continue
		}
		kept = append(kept, ctx)
	}
	return kept
}

// warnCloseFailure reports a close the cleanup could not make: once, naming
// the context that is still open in the store.
func warnCloseFailure(w io.Writer, rec contextRecord, reason string, err error) {
	warnf(w, "%s Warning: failed to close sling context %s (%s): %v\n",
		style.Dim.Render("⚠"), rec.issue.ID, reason, err)
}

// assessScheduledContexts judges the given sling contexts against their work
// beads: does the bead still exist, is it blocked, is a blocker's merge
// request still open, and may it dispatch. It reads no contexts of its own;
// its caller passes the one read of the cycle, and store answers the work-bead
// reads. w takes the warnings.
func assessScheduledContexts(townRoot string, contexts []contextRecord, store contextStore, w io.Writer) ([]assessment, error) {
	if len(contexts) == 0 {
		return nil, nil
	}

	candidates := make([]assessment, 0, len(contexts))
	workBeadIDs := make([]string, 0, len(contexts))
	for _, ctx := range contexts {
		fields := beads.ParseSlingContextFields(ctx.issue.Description)
		if fields == nil || fields.WorkBeadID == "" || fields.TargetRig == "" {
			continue
		}
		if fields.DispatchFailures >= MaxDispatchFailures {
			continue
		}
		candidates = append(candidates, assessment{context: ctx, fields: fields})
		workBeadIDs = append(workBeadIDs, fields.WorkBeadID)
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		fi := candidates[i].fields
		fj := candidates[j].fields
		if fi.EnqueuedAt != fj.EnqueuedAt {
			return fi.EnqueuedAt < fj.EnqueuedAt
		}
		return candidates[i].context.issue.ID < candidates[j].context.issue.ID
	})

	workBeadInfo := store.workBeadInfo(townRoot, workBeadIDs)
	blockedWorkIDs, blockedUnknownIDs, blockedErr := listBlockedWorkBeadIDStatesWithRunner(townRoot, workBeadIDs, store.blockedQuery(), w)
	mergePendingWorkIDs := listUnmergedBlockedWorkBeadIDs(townRoot, workBeadIDs, workBeadInfo, w)

	seenWork := make(map[string]bool)
	assessments := make([]assessment, 0, len(candidates))
	for _, candidate := range candidates {
		workBeadID := candidate.fields.WorkBeadID
		if seenWork[workBeadID] {
			continue
		}
		seenWork[workBeadID] = true

		info, found := workBeadInfo[workBeadID]
		candidate.info = info
		candidate.found = found
		candidate.blocked = blockedWorkIDs[workBeadID]
		candidate.blockedUnknown = blockedUnknownIDs[workBeadID]
		_, candidate.mergePending = mergePendingWorkIDs[workBeadID]
		candidate.mergePendingMR = mergePendingWorkIDs[workBeadID]
		candidate.ready = isScheduledWorkBeadMergeReady(workBeadID, info, found, blockedWorkIDs, blockedUnknownIDs, mergePendingWorkIDs)
		assessments = append(assessments, candidate)
	}

	return assessments, blockedErr
}

// readySlingContextsFromAssessments projects the ready assessments onto the
// beads a dispatch cycle can take.
func readySlingContextsFromAssessments(w io.Writer, assessments []assessment) []capacity.PendingBead {
	var result []capacity.PendingBead
	for _, a := range assessments {
		if !a.ready {
			continue
		}
		workLabels := a.info.Labels
		if capacity.IsMessagingBead(workLabels) {
			warnf(w, "%s dispatch_skip reason=messaging_label bead=%s labels=%v\n",
				style.Dim.Render("○"), a.fields.WorkBeadID, workLabels)
			continue
		}

		result = append(result, capacity.PendingBead{
			ID:              a.context.issue.ID,
			WorkBeadID:      a.fields.WorkBeadID,
			Title:           a.info.Title,
			TargetRig:       a.fields.TargetRig,
			Description:     a.context.issue.Description,
			Labels:          workLabels,
			Context:         a.fields,
			ContextWorkDir:  a.context.workDir,
			ContextBeadsDir: a.context.beadsDir,
		})
	}

	return result
}

func contextInfosFromAssessments(assessments []assessment) []ContextInfo {
	var result []ContextInfo
	for _, a := range assessments {
		bead, ok := contextInfoFromWork(a.context.issue.Title, a.fields, a.info, a.found, a.ready)
		if !ok {
			continue
		}
		bead.MergePending = a.mergePending
		bead.BlockerMR = a.mergePendingMR
		result = append(result, bead)
	}

	return result
}

func contextInfoFromWork(ctxTitle string, fields *capacity.SlingContextFields, info beadStatusInfo, found, ready bool) (ContextInfo, bool) {
	if fields == nil {
		return ContextInfo{}, false
	}
	title := ctxTitle
	status := "open"
	if found {
		title = info.Title
		status = info.Status
		if status == string(beads.IssueStatusHooked) || status == "closed" || status == "tombstone" {
			return ContextInfo{}, false
		}
	}
	return ContextInfo{
		ID:        fields.WorkBeadID,
		Title:     title,
		Status:    status,
		TargetRig: fields.TargetRig,
		Blocked:   !ready,
	}, true
}

// batchFetchBeadInfoByIDs returns a map of bead ID → status+title+labels for
// specific beads. Uses `bd show` with multiple IDs per rig directory instead of
// fetching all beads. This avoids the O(minutes) latency of
// `bd list --all --json --limit=0` on large repos.
func batchFetchBeadInfoByIDs(townRoot string, ids []string) map[string]beadStatusInfo {
	result := make(map[string]beadStatusInfo)
	if len(ids) == 0 {
		return result
	}

	requestedIDs := uniqueNonEmptyIDs(ids)
	idsByBeadsDir := groupBeadIDsByResolvedBeadsDir(townRoot, requestedIDs)
	for beadsDir, groupedIDs := range idsByBeadsDir {
		// Use Beads wrapper to get proper BEADS_DIR resolution, --allow-stale,
		// and BEADS_DOLT_PORT translation (matching how all other bd-invoking
		// functions work). Route IDs directly instead of trying every beads dir;
		// scheduler status/list/run sit on operator hot paths, and repeated bd show
		// fanout dominates latency in large towns.
		infos, err := fetchBeadStatuses(beadsDir, groupedIDs)
		if err != nil {
			continue
		}
		for id, info := range infos {
			result[id] = info
		}
	}

	for _, id := range requestedIDs {
		if _, found := result[id]; found {
			continue
		}
		info, err := fetchBeadStatusOne(beads.ResolveBeadsDirForID(filepath.Join(townRoot, ".beads"), id), id)
		if err != nil {
			continue
		}
		result[id] = info
	}
	return result
}

// fetchBeadStatuses reads the status, title, labels and declared dependencies
// of the given beads from one beads database.
func fetchBeadStatuses(beadsDir string, ids []string) (map[string]beadStatusInfo, error) {
	c := beads.NewWithBeadsDir(filepath.Dir(beadsDir), beadsDir)
	issues, err := c.ShowMultiple(ids)
	if err != nil {
		return nil, err
	}
	result := make(map[string]beadStatusInfo, len(issues))
	for id, issue := range issues {
		result[id] = beadStatusInfo{
			Status:       issue.Status,
			Title:        issue.Title,
			Labels:       issue.Labels,
			Dependencies: issue.Dependencies,
		}
	}
	return result, nil
}

// fetchBeadStatusOne reads one bead, reporting a missing bead as an error
// rather than an empty answer: the callers of this path are guards that must
// refuse a bead they cannot see.
func fetchBeadStatusOne(beadsDir, id string) (beadStatusInfo, error) {
	infos, err := fetchBeadStatuses(beadsDir, []string{id})
	if err != nil {
		return beadStatusInfo{}, err
	}
	info, ok := infos[id]
	if !ok {
		return beadStatusInfo{}, fmt.Errorf("bead %s not found in %s", id, beadsDir)
	}
	return info, nil
}

func uniqueNonEmptyIDs(ids []string) []string {
	result := make([]string, 0, len(ids))
	seen := make(map[string]bool)
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	return result
}

func groupBeadIDsByResolvedBeadsDir(townRoot string, ids []string) map[string][]string {
	townBeadsDir := filepath.Join(townRoot, ".beads")
	idsByBeadsDir := make(map[string][]string)
	seen := make(map[string]bool)
	for _, id := range ids {
		if id == "" {
			continue
		}
		beadsDir := beads.ResolveBeadsDirForID(townBeadsDir, id)
		key := beadsDir + "\x00" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		idsByBeadsDir[beadsDir] = append(idsByBeadsDir[beadsDir], id)
	}
	return idsByBeadsDir
}

// blockedWorkQuery answers which beads one database reports blocked. It is
// the test seam for the read below, whose production value is
// runBlockedWorkQuery.
type blockedWorkQuery func(beadsDir string, groupedIDs []string) ([]*beads.Issue, error)

// blockedReader is the store surface the blocked read needs: bd's blocked
// cache has no Client verb, so this pins the one call to the typed method.
type blockedReader interface {
	Blocked() ([]*beads.Issue, error)
}

func runBlockedWorkQuery(beadsDir string, _ []string) ([]*beads.Issue, error) {
	// Use the Beads wrapper to get proper BEADS_DIR resolution, --allow-stale,
	// and BEADS_DOLT_PORT translation. bd's blocked cache is the authority a
	// dependency walk would only approximate, so this stays the one read the
	// scheduler makes outside Client.
	var store blockedReader = beads.NewWithBeadsDir(filepath.Dir(beadsDir), beadsDir)
	return store.Blocked()
}

// listBlockedWorkBeadIDStatesWithRunner reads `bd blocked` once per beads
// database. A query that fails marks its whole group unknown rather than
// ready: an unreadable blocked list must not release a blocked bead.
func listBlockedWorkBeadIDStatesWithRunner(townRoot string, workBeadIDs []string, query blockedWorkQuery, w io.Writer) (map[string]bool, map[string]bool, error) {
	blockedIDs := make(map[string]bool)
	blockedUnknownIDs := make(map[string]bool)
	idsByBeadsDir := groupBeadIDsByResolvedBeadsDir(townRoot, workBeadIDs)
	failCount := 0
	var lastErr error
	for beadsDir, groupedIDs := range idsByBeadsDir {
		blockedBeads, err := query(beadsDir, groupedIDs)
		if err != nil {
			failCount++
			lastErr = err
			markBlockedUnknown(blockedUnknownIDs, groupedIDs)
			warnf(w, "%s Warning: bd blocked failed for %s: %v\n",
				style.Dim.Render("⚠"), filepath.Dir(beadsDir), err)
			continue
		}
		for _, blocked := range blockedBeads {
			if blocked != nil && blocked.ID != "" {
				blockedIDs[blocked.ID] = true
			}
		}
	}
	if failCount == len(idsByBeadsDir) && failCount > 0 {
		return blockedIDs, blockedUnknownIDs, fmt.Errorf("all %d bd blocked queries failed (last: %w)", failCount, lastErr)
	}
	return blockedIDs, blockedUnknownIDs, nil
}

func markBlockedUnknown(blockedUnknownIDs map[string]bool, ids []string) {
	for _, id := range ids {
		if id != "" {
			blockedUnknownIDs[id] = true
		}
	}
}

func isScheduledWorkBeadReady(workBeadID string, info beadStatusInfo, found bool, blockedWorkIDs, blockedUnknownIDs map[string]bool) bool {
	return isScheduledWorkBeadMergeReady(workBeadID, info, found, blockedWorkIDs, blockedUnknownIDs, nil)
}

// isScheduledWorkBeadMergeReady is isScheduledWorkBeadReady plus the
// merge-aware dependency gate (gt-0r0z).
//
// `bd blocked` answers "is this bead blocked?" from bead STATUS alone: a
// blocker that a polecat closed at MR-creation time reads as satisfied even
// while its work is still sitting in the merge queue. mergePendingWorkIDs
// carries the missing distinction — it maps a work bead to the open merge
// request of a blocker that has been submitted but has not landed, and any
// entry here holds the bead back. A nil or empty map is the ordinary case and
// behaves exactly like the status-only check.
func isScheduledWorkBeadMergeReady(workBeadID string, info beadStatusInfo, found bool, blockedWorkIDs, blockedUnknownIDs map[string]bool, mergePendingWorkIDs map[string]string) bool {
	if !found || blockedWorkIDs[workBeadID] || blockedUnknownIDs[workBeadID] {
		return false
	}
	if _, pending := mergePendingWorkIDs[workBeadID]; pending {
		return false
	}
	return info.Status == "open"
}

// openMRIndexLookup returns the open merge requests of one beads database,
// indexed by the source issue they were submitted for.
type openMRIndexLookup func(beadsDir string) (map[string]*beads.Issue, error)

func runOpenMRIndexLookup(beadsDir string) (map[string]*beads.Issue, error) {
	c := beads.NewWithBeadsDir(filepath.Dir(beadsDir), beadsDir)
	return beads.OpenMRsBySourceIssue(c)
}

// listUnmergedBlockedWorkBeadIDs returns the work beads that must not dispatch
// yet because a blocking dependency has been submitted but not landed. The map
// value is the open merge-request bead holding the dependency back, which is
// what the worker is told about its starting context.
//
// This is the merge-aware half of dispatch readiness (gt-0r0z). It is
// deliberately cheap in the common case: a work bead with no dependencies, or
// whose blockers are all still open, needs no merge-queue lookup at all, so if
// nothing in the batch has a closed blocking dependency NO query is issued and
// the batch dispatches on exactly the timing it had before this feature
// existed.
func listUnmergedBlockedWorkBeadIDs(townRoot string, workBeadIDs []string, infos map[string]beadStatusInfo, w io.Writer) map[string]string {
	return listUnmergedBlockedWorkBeadIDsWithLookup(townRoot, workBeadIDs, infos, runOpenMRIndexLookup, w)
}

func listUnmergedBlockedWorkBeadIDsWithLookup(townRoot string, workBeadIDs []string, infos map[string]beadStatusInfo, lookup openMRIndexLookup, w io.Writer) map[string]string {
	held := make(map[string]string)
	if len(workBeadIDs) == 0 {
		return held
	}

	// Pass 1: which blockers read as resolved by status? Only those can be
	// "closed but unmerged". A blocker still open is handled by `bd blocked`
	// and never needs a merge-queue lookup.
	blockers := make([]string, 0)
	seenBlocker := make(map[string]bool)
	for _, id := range uniqueNonEmptyIDs(workBeadIDs) {
		info, ok := infos[id]
		if !ok {
			continue
		}
		probe := &beads.Issue{ID: id, Dependencies: info.Dependencies}
		for _, blockerID := range beads.CandidateMergeAwareBlockerIDs(probe) {
			if seenBlocker[blockerID] {
				continue
			}
			seenBlocker[blockerID] = true
			blockers = append(blockers, blockerID)
		}
	}
	if len(blockers) == 0 {
		return held
	}

	// Pass 2: one merge-request index per beads database the blockers live in.
	// A failure here is reported but NOT fatal: the merge-aware gate fails open.
	// Failing closed would turn a transient Dolt hiccup into a town-wide
	// dispatch stall — a new failure class — whereas a missed gate merely
	// reproduces the pre-existing behavior. The warning keeps it visible, and
	// criterion 5 still tells the worker its dependency's true state.
	openMRs := make(map[string]*beads.Issue)
	for beadsDir := range groupBeadIDsByResolvedBeadsDir(townRoot, blockers) {
		index, err := lookup(beadsDir)
		if err != nil {
			warnf(w, "%s Warning: merge-aware dependency check unavailable for %s: %v\n",
				style.Dim.Render("⚠"), filepath.Dir(beadsDir), err)
			continue
		}
		for source, mr := range index {
			if _, ok := openMRs[source]; !ok {
				openMRs[source] = mr
			}
		}
	}

	// Pass 3: classify each candidate work bead against that index.
	for _, id := range uniqueNonEmptyIDs(workBeadIDs) {
		info, ok := infos[id]
		if !ok {
			continue
		}
		probe := &beads.Issue{ID: id, Dependencies: info.Dependencies}
		unmerged := beads.UnmergedBlockerIDs(probe, openMRs)
		if len(unmerged) == 0 {
			continue
		}
		mrID := ""
		if mr := openMRs[unmerged[0]]; mr != nil {
			mrID = mr.ID
		}
		held[id] = mrID
	}
	return held
}
