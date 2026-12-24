package daemon

// The outbox poll (docs/plans/2026-11-14-no-bead-access-plan.md, O4): a
// sandbox seat writes its outbox as it runs, and the seat-end copy-out reads it
// only when the seat ends. The poll gives the seat's escalation request a second
// route to the host while the seat still runs, so a seat blocked on a HELP does
// not wait for its own end to be heard (gt-0hkj0c).
//
// One tick reads each running seat's outbox through the in-sandbox exec the
// seat-end copy-out reads it through, and hands what it finds to the filing
// seam: the read outbox is validated as the seat end validates it, and the
// escalation request it carries is filed as the seat (gt-nvii5d, gt-dq4ce6).
// A request an earlier tick already filed is skipped by its content hash, which
// the poll also keeps in a small file under the town's .runtime so a restarted
// daemon does not file it again (gt-0ghqvp).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

const (
	// outboxPollPatrol is the patrol's name in daemon.patrols, in
	// daemon.container_off and in the daemon audit table.
	outboxPollPatrol = "outbox_poll"

	// outboxPollTickTimeout bounds one tick, so a read that hangs frees the
	// patrol's single-flight guard at a known point. The per-seat read keeps its
	// own bound inside it.
	outboxPollTickTimeout = 2 * time.Minute

	// outboxPollSeatTimeout bounds one seat's read, so a wedged gateway call
	// costs its own seat and not the tick. One read prints two small files, and
	// it is the bound the seat-end copy-out gives the same files (gt-c6tofd).
	outboxPollSeatTimeout = 30 * time.Second

	// outboxPollJoinWait bounds how long Run waits for a tick still running
	// after the ticker stopped. A tick left past it finishes its own bounded
	// read, and the next start needs nothing it read.
	outboxPollJoinWait = 10 * time.Second

	// outboxPollFileCap is the most one outbox file may be, in bytes: the cap
	// the seat-end copy-out holds the same file to (gt-c6tofd), so the poll
	// hands nothing that copy would refuse.
	outboxPollFileCap = 512 << 10

	// outboxPollReadMax is the most bytes one seat's read may print. The read
	// script asks the sandbox for at most outboxPollFileCap+1 bytes of each
	// file, so this bounds what the exec buffers even when a seat writes a
	// larger file; the markers and the end marker take a few dozen bytes more.
	outboxPollReadMax = 2*(outboxPollFileCap+1) + 512

	// outboxPollEndMarker closes one seat's read, so a read cut short is an
	// error and never the empty answer of a seat that wrote no outbox.
	outboxPollEndMarker = "@@ end @@"

	// The read's marker shape: each file is reported between these, followed
	// by its bytes when present. The read script and the tests both format a
	// marker from these, so a change to the shape is one change.
	outboxPollMarkerOpen  = "@@ "
	outboxPollMarkerClose = " @@"
	// outboxPollPresentFormat is one present marker: the file's name and its
	// byte count in decimal. The count frames the bytes that follow, so neither
	// file's content can pass for a marker.
	outboxPollPresentFormat = outboxPollMarkerOpen + "%s present %s" + outboxPollMarkerClose + "\n"
	// outboxPollAbsentFormat is one absent marker: the file the seat did not
	// write.
	outboxPollAbsentFormat = outboxPollMarkerOpen + "%s absent" + outboxPollMarkerClose + "\n"
)

// outboxPollSandboxOutboxDir is where a no-bead-access seat writes its outbox
// inside its sandbox: outbox.Dir under the sandbox's root /sandbox
// (gt-1m0kb), the same directory session.CopySandboxSeatOutbox reads after the
// seat ends. The poll runs while the seat still writes there.
const outboxPollSandboxOutboxDir = "/sandbox/" + outbox.Dir

// outboxPollTickFunc is one tick: the read of every running seat's outbox and
// the hand-off to the filing seam, or the error that ended it. The daemon calls
// it once for each tick it runs, and it must return when ctx is done, so the
// tick's bound frees the patrol's single-flight guard.
type outboxPollTickFunc func(ctx context.Context) error

// outboxPollExec runs one command inside a sandbox: the method set of
// *sandbox.CLI's Exec, the seam the seat-end copy-out reads an outbox through.
type outboxPollExec interface {
	Exec(ctx context.Context, name string, env map[string]string, argv []string, stdin []byte) (stdout, stderr []byte, err error)
}

// outboxPollRequest is one outbox a tick read from a running seat: the seat its
// sandbox record names and the two files the seat wrote, byte for byte. The
// bytes are the sandbox's claim and nothing here validates them: the filing
// seam holds them to outbox.Validate against Bead before it files anything
// (gt-dq4ce6).
type outboxPollRequest struct {
	// Seat is the sandbox name the read addressed: the record's session.
	Seat string
	Rig  string
	// Polecat is the seat's polecat name, the identity the request is filed
	// under.
	Polecat string
	// Bead is the bead the request is filed under, which result.json's bead_id
	// must match: the one the sandbox record names, else the one its intent
	// record says the seat was slung on (gt-s8n6ck).
	Bead string
	// Result is result.json's bytes and Notes is notes.md's; Notes is nil when
	// the seat wrote no notes.
	Result []byte
	Notes  []byte
}

// outboxPollFileFunc files one request a tick read (gt-dq4ce6). An error is
// logged and the other seats' requests are still filed.
type outboxPollFileFunc func(ctx context.Context, req outboxPollRequest) error

// outboxPollFiling returns the production filing seam a tick hands its reads
// to: the same validation and the same escalation path the seat end runs, so a
// read outbox is filed exactly as the seat-end copy-out would file it
// (gt-dq4ce6). A nil seam refuses the whole tick: a read nothing files would be
// dropped, and the seat keeps no second copy of it.
func (d *Daemon) outboxPollFiling() outboxPollFileFunc {
	h := &patrolScanHost{d: d, openRecoveryBeads: d.openRecoveryBeads}
	return h.fileOutboxPollRequest
}

// fileOutboxPollRequest files one request a tick read. The read outbox is held
// to outbox.Validate against the bead its record names, and the escalation
// request it carries is filed through outbox.Apply as the seat: the same pair
// the seat-end apply uses, so an outbox the seat end would refuse files nothing
// here either (gt-5rmlks, gt-dq4ce6).
//
// Only the escalation is applied. The seat is still running, and its end is the
// one place its notes, ticks, findings and status are written; a poll that
// wrote them here would write them twice.
//
// An escalation above LOW also records the seat's stop in its intent record
// (gt-8a9g4q). A read the validator refuses, and an escalation the store refuses,
// are returned for the tick to log with the seat named, and nothing is filed for
// them. They are not recorded as filed either, so the next tick reads the seat
// again and tries again while its record lives (gt-0ghqvp). A stop the record
// refuses is logged here and the request still finishes: the escalation is
// already filed, and returning the error would leave the request unrecorded, so
// the next tick would file the same escalation again. A daemon that dies between
// the escalation's write and the stop's loses neither: the request is recorded as
// filed only after the stop is recorded (gt-0ghqvp), so the next tick hands it
// over again, its escalate path writes no second escalation for it, and records
// the stop then.
//
// The store's escalate is outboxPollEscalate. A readable raised record goes
// through seatEndEscalate, which records the key it files so the seat end skips
// the same request (gt-f9wbc8); an unreadable one does not block the poll's
// filing (gt-b9xyqw).
func (h *patrolScanHost) fileOutboxPollRequest(_ context.Context, req outboxPollRequest) error {
	decoded, err := outbox.Validate(req.Result, req.Notes, req.Bead)
	if err != nil {
		return err
	}
	if decoded.Escalation == nil {
		return nil
	}
	seat := h.seat(req.Rig, req.Polecat)
	store := &seatOutboxStore{bd: h.recoveryBeads(), escalate: h.outboxPollEscalate}
	// Apply writes the parts of the result it carries, so this one carries the
	// escalation alone. StatusDone is the status on which Apply writes no
	// status: the seat still runs, and its end sets it.
	carried := outbox.Result{Status: outbox.StatusDone, Escalation: decoded.Escalation}
	// The poll calls this once per request content: readAndFile skips a request
	// an earlier tick filed (gt-0ghqvp), so this runs again only for a request
	// whose content changed, or for one an earlier filing refused.
	if err := outbox.Apply(store, req.Bead, outbox.Seat{Actor: seat.Address(), Worker: seat.Name}, "", carried, outbox.OriginTip{}); err != nil {
		return err
	}
	if !escalationStopsSeat(seatEscalationSeverity(decoded.Escalation.Text)) {
		return nil
	}
	// A no-change follow-up closes its bead at its seat end instead of stopping
	// its seat, so its stop is not recorded (gt-yrohw3). The bead is read only
	// for such an escalation; a failed read is logged and the stop recorded.
	if strings.HasPrefix(strings.TrimSpace(decoded.Escalation.Text), "NO CHANGE NEEDED") {
		issue, err := h.recoveryBeads().Show(req.Bead)
		if err != nil {
			h.d.logger.Printf("outbox_poll: seat %s: its bead %s cannot be read, so the stop of its escalation is recorded: %v", req.Seat, req.Bead, err)
		} else if seatEndNoChangeReason(issue, decoded) != "" {
			return nil
		}
	}
	if err := h.recordEscalationStop(req.Rig, req.Polecat, req.Bead, h.d.clk().Now()); err != nil {
		h.d.logger.Printf("outbox_poll: seat %s: the escalation is filed, but the seat's stop is not recorded: %v; the escalation is not filed again", req.Seat, err)
	}
	return nil
}

// outboxPollEscalate files an escalation request the poll read. An unreadable
// raised record does not stop it filing: the record only says what an earlier
// route raised, so the escalation is filed through fileSeatEscalation, which
// still skips an escalation of the same request that is open, and the unreadable
// record is logged. A record that reads goes through seatEndEscalate, the path
// the seat end runs, so a request either route raised is raised once (gt-b9xyqw).
func (h *patrolScanHost) outboxPollEscalate(beadID, actor, text string) error {
	key := notify.FingerprintLabel(seatEscalationKey(beadID, text))
	if _, err := h.d.outboxPollFiledRecord(h.town()).hasRaised(key); err != nil {
		h.d.logger.Printf("outbox_poll: the raised record cannot be read, so the escalation about %s is filed, skipping only an escalation of it that is open: %v", beadID, err)
		return h.fileSeatEscalation(beadID, actor, text)
	}
	return h.seatEndEscalate(beadID, actor, text)
}

// escalationStopsSeat reports whether an escalation at severity stops its seat:
// every level above LOW does, in the priority order config.ValidSeverities gives.
func escalationStopsSeat(severity string) bool {
	levels := config.ValidSeverities()
	return slices.Index(levels, severity) > slices.Index(levels, config.SeverityLow)
}

// errOutboxPollNoFilingSeam is the tick's refusal when no filing seam is
// wired. A poll the daemon runs always has one, so this is a poll built
// without one; triggerOutboxPoll logs it once rather than once per interval.
var errOutboxPollNoFilingSeam = errors.New("no filing seam is wired, so no seat is read")

// outboxPoll is one tick's reader: the town whose sandbox records name the
// running seats, the exec that reads each outbox, and the filing seam the
// reads are handed to. intentRead answers the intent record of a seat whose
// sandbox record names no bead. filed is the poll's record of the requests it
// has already filed, by content hash (gt-0ghqvp).
type outboxPoll struct {
	townRoot string
	exec     outboxPollExec
	file     outboxPollFileFunc
	filed    *outboxPollFiled
	logger   *log.Logger
	timeout  time.Duration
	// intentRead answers the intent record a sling records a seat's bead on,
	// for a record that names none; tests replace it.
	intentRead func(rig, polecat string) (intent.Record, error)
}

// newOutboxPoll returns the poll a tick runs. A zero timeout is
// outboxPollSeatTimeout. A poll with a town root keeps the requests it files
// in that town's .runtime, and a poll without one reads no seat at all.
func newOutboxPoll(townRoot string, exec outboxPollExec, file outboxPollFileFunc, logger *log.Logger, timeout time.Duration) *outboxPoll {
	if timeout <= 0 {
		timeout = outboxPollSeatTimeout
	}
	poll := &outboxPoll{townRoot: townRoot, exec: exec, file: file, logger: logger,
		timeout: timeout, intentRead: outboxPollIntentRead(townRoot)}
	if townRoot != "" {
		poll.filed = newOutboxPollFiled(outboxPollFiledPath(townRoot))
	}
	return poll
}

// outboxPollIntentRead reads the intent record a sling writes a seat's bead
// on, keyed by the seat its rig and polecat make (gt-s8n6ck).
func outboxPollIntentRead(townRoot string) func(rig, polecat string) (intent.Record, error) {
	return func(rig, polecat string) (intent.Record, error) {
		return intent.Read(townRoot, supervisor.IntentSeat(supervisor.SeatFor(rig, constants.RolePolecat, polecat)))
	}
}

// liveOutboxPoll returns the poll a tick runs in production: every running
// seat's outbox read through the gateway's openshell CLI, which is the exec the
// seat-end copy-out reads through, and each read filed through the seat end's
// own validation and escalation path.
func (d *Daemon) liveOutboxPoll() *outboxPoll {
	var townRoot string
	if d.config != nil {
		townRoot = d.config.TownRoot
	}
	poll := newOutboxPoll(townRoot, &sandbox.CLI{}, d.outboxPollFiling(), d.logger, outboxPollSeatTimeout)
	if townRoot != "" {
		poll.filed = d.outboxPollFiledRecord(townRoot)
	}
	return poll
}

// outboxPollFiledRecord returns the record of filed requests the daemon keeps for
// townRoot, built on first use. The poll is built for every tick, so a record
// built per poll forgets, at the next tick, a request whose record file could
// not be written, and files it again each tick for as long as the write fails
// (a full disk, a read-only .runtime/outbox-poll). A record that failed to read
// its file is replaced by a new one, so a read failure lasts one tick and not
// the daemon's life; a restart still reads the file (gt-93p10b).
func (d *Daemon) outboxPollFiledRecord(townRoot string) *outboxPollFiled {
	d.outboxPollFiledMu.Lock()
	defer d.outboxPollFiledMu.Unlock()
	if rec := d.outboxPollFiledByRoot[townRoot]; rec != nil && !rec.readFailed() {
		return rec
	}
	rec := newOutboxPollFiled(outboxPollFiledPath(townRoot))
	if d.outboxPollFiledByRoot == nil {
		d.outboxPollFiledByRoot = make(map[string]*outboxPollFiled)
	}
	d.outboxPollFiledByRoot[townRoot] = rec
	return rec
}

// tick reads every running seat's outbox once and hands each one it finds to
// the filing seam. A failure of the whole read — no town root, no exec seam, no
// filing seam, no record of what it has filed that it can read, a registry that
// cannot be listed — is the tick's error and no seat is read. One exception: a
// filed record that does not parse is set aside and the seats are read with an
// empty record, so one corrupt file does not stop every running seat's HELP
// (gt-djco51). One seat's failure is logged and skipped: one wedged sandbox says
// nothing about the rest.
func (p *outboxPoll) tick(ctx context.Context) error {
	if p.townRoot == "" {
		return errors.New("no town root, so no seat is read")
	}
	if p.exec == nil {
		return errors.New("no exec seam, so no seat is read")
	}
	if p.file == nil {
		return errOutboxPollNoFilingSeam
	}
	if p.filed == nil {
		return errors.New("no record of the requests the poll filed, so no seat is read")
	}
	loadErr := p.filed.load()
	logf := func(format string, args ...any) {
		if p.logger != nil {
			p.logger.Printf(format, args...)
		}
	}
	// A poll that cannot read what it filed cannot tell a new request from one
	// it already filed, so it reads no seat: filing everything again is the
	// duplicate the poll exists to avoid, and the seat end still files the
	// outbox when the seat ends. A record that does not parse is the one
	// exception: it is set aside and the seats are read with an empty record,
	// because a HELP is filed loud and never blocked (gt-djco51).
	if loadErr != nil {
		if !errors.Is(loadErr, errOutboxPollFiledDoesNotParse) {
			return loadErr
		}
		path := p.filed.path
		setAside := path + ".unparsed"
		if err := os.Rename(path, setAside); err != nil {
			return fmt.Errorf("setting aside the poll's unparsable filed requests %s as %s: %w", path, setAside, err)
		}
		logf("outbox_poll: the poll's filed requests in %s do not parse, so the tick set the file aside as %s and reads the seats with an empty record: an escalation the file recorded may be raised once more", path, setAside)
		// The next live poll replaces the daemon's failed record when it reads it.
		p.filed = newOutboxPollFiled(path)
	}
	seats, err := outboxPollSeats(p.townRoot)
	if err != nil {
		return err
	}
	read := make(map[string]struct{}, len(seats))
	for _, seat := range seats {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seat.err != nil {
			logf("outbox_poll: seat %s: its outbox is not read: %v", seat.name, seat.err)
			continue
		}
		read[seat.rec.Session] = struct{}{}
		p.readAndFile(ctx, seat.rec, logf)
	}
	// A seat the tick no longer reads because its record is gone loses its entry.
	p.filed.retainFailures(read)
	return nil
}

// readAndFile reads one seat's outbox and hands it to the filing seam, unless
// a tick already filed this exact request. A bead the seat's record names, or
// its intent record answers, is the bead the request is filed under; a lookup
// that fails files nothing and is logged with the seat and the reason. A read
// that fails or does not parse, and a filing the seam refuses, are logged with
// the seat named and change nothing else: the next tick reads the seat again
// while its record lives. A refused request is not recorded as filed, so that
// next tick tries it again.
func (p *outboxPoll) readAndFile(ctx context.Context, rec session.SandboxRecord, logf func(string, ...any)) {
	text, err := p.readOutbox(ctx, rec.Session)
	if err != nil {
		logf("outbox_poll: seat %s: its outbox is not read: %v; the next tick reads it again", rec.Session, err)
		return
	}
	read, err := parseOutboxPollRead(text)
	if err != nil {
		logf("outbox_poll: seat %s: its outbox is not read: %v; the next tick reads it again", rec.Session, err)
		return
	}
	if !read.resultOK {
		// A seat that wrote notes and no result has no request yet; its notes
		// stay in the sandbox for the seat-end copy-out, as they do for a seat
		// that ends now (gt-s4gfph).
		if read.notesOK {
			logf("outbox_poll: seat %s: its outbox holds %s but no %s, so nothing is filed", rec.Session, outbox.NotesFile, outbox.ResultFile)
		}
		return
	}
	// The record's bead may be absent on a record written before the field
	// existed, so the request is filed under the bead outboxPollBead answers.
	bead, err := outboxPollBead(rec, p.intentRead)
	if err != nil {
		p.filed.recordFailure(rec.Session, rec.WorkBead, err)
		logf("outbox_poll: seat %s: its request is not filed: %v", rec.Session, err)
		return
	}
	req := outboxPollRequest{
		Seat:    rec.Session,
		Rig:     rec.Rig,
		Polecat: rec.Polecat,
		Bead:    bead,
		Result:  read.result,
		Notes:   read.notes,
	}
	hash := outboxPollRequestHash(req)
	filed, err := p.filed.has(hash)
	if err != nil {
		logf("outbox_poll: seat %s: its outbox is not filed: %v", rec.Session, err)
		return
	}
	if filed {
		return
	}
	if err := p.file(ctx, req); err != nil {
		p.filed.recordFailure(rec.Session, req.Bead, err)
		logf("outbox_poll: seat %s: its outbox is not filed: %v", rec.Session, err)
		return
	}
	p.filed.clearFailure(rec.Session)
	// The request is filed; recording it is what keeps the next tick, and a
	// restarted daemon, from filing it again. A record that cannot be written is
	// logged, and the request still counts as filed for the daemon's life: the
	// daemon's record holds it in memory across ticks, and the file is rewritten
	// whole on the next record. A restarted daemon, whose file was never written,
	// files it again.
	if err := p.filed.record(hash); err != nil {
		logf("outbox_poll: seat %s: its request is filed and counts as filed for the daemon's life, but the poll could not record it, so a restarted daemon files it again: %v", rec.Session, err)
	}
}

// readOutbox runs one seat's outbox read under the poll's per-seat bound. The
// name has been validated by outboxPollSeats, so it reaches the seam as an
// argument of the exec and nowhere else.
func (p *outboxPoll) readOutbox(ctx context.Context, seat string) ([]byte, error) {
	seatCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	stdout, _, err := p.exec.Exec(seatCtx, seat, nil, outboxPollReadArgv(), nil)
	if err != nil {
		return nil, err
	}
	return stdout, nil
}

// outboxPollSeat is one sandbox record to read: the seat whose record it is,
// and the error that keeps it from being read.
type outboxPollSeat struct {
	name string
	rec  session.SandboxRecord
	err  error
}

// outboxPollSeats lists the town's sandbox records in file name order, which
// are its running seats: a record is removed when its seat ends. A missing
// registry directory is a town that never ran a sandbox — no seats and no
// error. A registry that cannot be listed is an error, so a tick that cannot
// look never reports the same empty answer as a town with no seat.
func outboxPollSeats(townRoot string) ([]outboxPollSeat, error) {
	dir := session.SandboxRegistryDir(townRoot)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing the sandbox records in %s: %w", dir, err)
	}
	var seats []outboxPollSeat
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".json")
		rec, found, err := session.ReadSandboxRecord(townRoot, name)
		if err != nil {
			seats = append(seats, outboxPollSeat{name: name, err: err})
			continue
		}
		if !found {
			// Another process removed the record between the listing and the
			// read: the seat has ended, so there is no outbox to read.
			continue
		}
		if err := outboxPollSeatProblem(name, rec); err != nil {
			seats = append(seats, outboxPollSeat{name: name, err: err})
			continue
		}
		seats = append(seats, outboxPollSeat{name: rec.Session, rec: rec})
	}
	return seats, nil
}

// outboxPollSeatProblem reports why rec, read from the record file name, is not
// a seat a tick may read or file for. The session name becomes the exec's
// argument and the rig and polecat become the identity the request is filed
// under, so each is refused before it reaches either. A record that names no
// bead is read: the bead is looked up from its intent record instead
// (gt-s8n6ck).
func outboxPollSeatProblem(name string, rec session.SandboxRecord) error {
	if rec.Session == "" {
		return errors.New("the record names no seat")
	}
	if !session.ValidSandboxSessionName(rec.Session) {
		return fmt.Errorf("seat name %q is not a sandbox name", rec.Session)
	}
	if rec.Session != name {
		return fmt.Errorf("the record names seat %q, not the %q of its file", rec.Session, name)
	}
	if err := polecat.CheckSandboxSeatNames(rec.Rig, rec.Polecat); err != nil {
		return err
	}
	return nil
}

// outboxPollReadArgv is the argv one seat's outbox read runs: a shell that
// prints a marker line for each of the seat's two outbox files — naming the
// file, and for a file the seat wrote, its true byte count and then at most
// outboxPollFileCap+1 of its bytes — and closes with the end marker. The count
// frames the bytes, so a notes.md that holds marker text cannot pass for the
// end of the read; the cap bounds what the exec buffers even when the seat
// wrote a larger file, and a file over the cap is refused by its count. A seat
// that wrote no outbox prints only the end marker.
func outboxPollReadArgv() []string {
	dir := outboxPollSandboxOutboxDir
	capPlusOne := strconv.Itoa(outboxPollFileCap + 1)
	// The format constants end in a newline character; a newline inside a
	// single-quoted string is part of the format printf prints.
	script := "D='" + dir + "'\n" +
		"if test -d \"$D\"; then\n" +
		"for f in " + outbox.ResultFile + " " + outbox.NotesFile + "; do\n" +
		"if test -f \"$D/$f\"; then\n" +
		"printf '" + outboxPollPresentFormat + "' \"$f\" \"$(wc -c < \"$D/$f\")\"\n" +
		"head -c " + capPlusOne + " \"$D/$f\"\n" +
		"else\n" +
		"printf '" + outboxPollAbsentFormat + "' \"$f\"\n" +
		"fi\n" +
		"done\n" +
		"fi\n" +
		"printf '" + outboxPollEndMarker + "\\n'\n"
	return []string{"sh", "-c", script}
}

// outboxPollRead is what one seat's read found: each outbox file's bytes and
// whether the seat wrote it.
type outboxPollRead struct {
	result   []byte
	resultOK bool
	notes    []byte
	notesOK  bool
}

// parseOutboxPollRead reads the stdout of outboxPollReadArgv. The sandbox
// chooses those bytes, so a read larger than outboxPollReadMax, a line that is
// not a marker, a file the outbox does not hold, a file reported twice, a
// marker that is neither present nor absent, a marker that names no byte count,
// a byte count that is not a whole number under the cap, content shorter than
// its count, a read without its end marker, and bytes after the end marker are
// each an error: never a shorter read reported as the seat's outbox.
func parseOutboxPollRead(out []byte) (outboxPollRead, error) {
	if len(out) > outboxPollReadMax {
		return outboxPollRead{}, fmt.Errorf("the read is %d bytes, more than the %d-byte bound two capped outbox files take", len(out), outboxPollReadMax)
	}
	var read outboxPollRead
	seen := make(map[string]bool, 2)
	for i := 0; ; {
		end := bytes.IndexByte(out[i:], '\n')
		if end < 0 {
			return outboxPollRead{}, errors.New("the read ends inside a marker line")
		}
		line := string(out[i : i+end])
		i += end + 1
		if line == outboxPollEndMarker {
			if i != len(out) {
				return outboxPollRead{}, fmt.Errorf("the read holds %d bytes after its end marker", len(out)-i)
			}
			break
		}
		name, size, present, err := parseOutboxPollMarker(line)
		if err != nil {
			return outboxPollRead{}, err
		}
		if seen[name] {
			return outboxPollRead{}, fmt.Errorf("the read reports %s twice", name)
		}
		seen[name] = true
		if !present {
			continue
		}
		if size > outboxPollFileCap {
			return outboxPollRead{}, fmt.Errorf("%s is %d bytes, more than the %d-byte cap the poll reads", name, size, outboxPollFileCap)
		}
		if size > int64(len(out)-i) {
			return outboxPollRead{}, fmt.Errorf("%s is %d bytes, and the read holds %d", name, size, len(out)-i)
		}
		content := out[i : i+int(size)]
		i += int(size)
		if name == outbox.ResultFile {
			read.result, read.resultOK = content, true
		} else {
			read.notes, read.notesOK = content, true
		}
	}
	// The script prints a marker for each of the two files once it has found
	// the outbox directory, and neither for a seat that wrote no outbox.
	switch len(seen) {
	case 0:
		return read, nil
	case 2:
		return read, nil
	default:
		return outboxPollRead{}, errors.New("the read names one outbox file and not the other")
	}
}

// parseOutboxPollMarker reads one marker line: the outbox file it names,
// whether the seat wrote it, and the byte count that frames its content.
func parseOutboxPollMarker(line string) (name string, size int64, present bool, err error) {
	rest, ok := strings.CutPrefix(line, outboxPollMarkerOpen)
	if !ok {
		return "", 0, false, errors.New("the read holds a line that is not a marker")
	}
	rest, ok = strings.CutSuffix(rest, outboxPollMarkerClose)
	if !ok {
		return "", 0, false, fmt.Errorf("the read holds a marker that does not end in %q", outboxPollMarkerClose)
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || (fields[0] != outbox.ResultFile && fields[0] != outbox.NotesFile) {
		return "", 0, false, errors.New("the read holds a marker that names no outbox file")
	}
	name = fields[0]
	if len(fields) < 2 {
		return "", 0, false, fmt.Errorf("the read's marker for %s is not in the outbox's shape", name)
	}
	switch fields[1] {
	case "absent":
		if len(fields) != 2 {
			return "", 0, false, fmt.Errorf("the read's marker for %s is not in the outbox's shape", name)
		}
		return name, 0, false, nil
	case "present":
		if len(fields) != 3 {
			return "", 0, false, fmt.Errorf("the read's marker for %s names no byte count", name)
		}
		n, parseErr := strconv.ParseInt(fields[2], 10, 64)
		if parseErr != nil || n < 0 {
			return "", 0, false, fmt.Errorf("the read's marker for %s names no byte count", name)
		}
		return name, n, true, nil
	default:
		return "", 0, false, fmt.Errorf("the read's marker for %s is neither present nor absent", name)
	}
}

// startOutboxPollTicker makes the outbox poll's own ticker whether or not the
// patrol is on, so a reload that switches it on runs from the next tick; a tick
// while it is off does nothing, since the tick checks isPatrolActive (gt-0hkj0c).
// The ticker runs at the block's interval, read once here, so a changed setting
// takes effect at the next daemon start; a refused interval starts nothing and
// is logged (gt-779u7t).
func (d *Daemon) startOutboxPollTicker() (<-chan time.Time, func()) {
	var block *config.OutboxPollConfig
	if cfg := d.patrol(); cfg != nil && cfg.Patrols != nil {
		block = cfg.Patrols.OutboxPoll
	}
	every, err := block.IntervalDuration()
	if err != nil {
		d.logger.Printf("outbox_poll patrol not started: %v", err)
		return nil, nil
	}
	newTicker := d.newOutboxPollTicker
	if newTicker == nil {
		return d.patrolTicker(outboxPollPatrol, every)
	}
	ticks, stop := newTicker(every)
	if d.isPatrolActive(outboxPollPatrol) {
		d.logger.Printf("Outbox poll ticker started (interval %v)", every)
	}
	return ticks, stop
}

// startOutboxPollTick runs one poll on its own goroutine, so a read that waits
// on the gateway holds that goroutine rather than the main select loop, which
// carries the heartbeat and every other patrol. A tick that arrives while the
// previous one still runs is skipped and logged, since two polls at once would
// read the same seat rows twice.
func (d *Daemon) startOutboxPollTick() {
	if !d.outboxPollRunning.CompareAndSwap(false, true) {
		d.logger.Printf("outbox_poll: previous tick still running, skipping")
		return
	}
	d.outboxPollCycles.Add(1)
	go func() {
		defer d.outboxPollCycles.Done()
		defer d.outboxPollRunning.Store(false)
		defer d.recoverPatrolPanic("outbox_poll")
		d.triggerOutboxPoll()
	}()
}

// triggerOutboxPoll runs one tick under outboxPollTickTimeout: the daemon's
// seam when it has one, and the live poll over the town's running seats
// otherwise. A town that turned the patrol off since the ticker started reads
// nothing, and a tick that fails is logged rather than read as a quiet tick.
//
// A tick with no filing seam is the one failure logged once: a poll built
// without one refuses every interval, and a line every interval would say the
// same thing. Every other failure is logged as it happens.
func (d *Daemon) triggerOutboxPoll() {
	if !d.isPatrolActive(outboxPollPatrol) {
		return
	}
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, outboxPollTickTimeout)
	defer cancel()
	tick := d.outboxPollTick
	if tick == nil {
		tick = d.liveOutboxPoll().tick
	}
	err := tick(ctx)
	if err == nil {
		d.recordPatrolRun(&patrolLastRunMemory{}, outboxPollPatrol, d.clk().Now())
		return
	}
	if errors.Is(err, errOutboxPollNoFilingSeam) {
		d.outboxPollNoSeamOnce.Do(func() {
			d.logger.Printf("outbox_poll: %v; the patrol says this once", err)
		})
		return
	}
	d.logger.Printf("outbox_poll: %v", err)
}

// stopOutboxPollPatrol stops the patrol's ticker and joins the tick it may have
// running, bounded, so Run's return leaves no tick reading the town after the
// daemon is gone. A tick still running at the bound is logged and left: its
// read is bounded by outboxPollTickTimeout, and a shutdown does not wait for
// one.
func (d *Daemon) stopOutboxPollPatrol(stop func()) {
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() {
		d.outboxPollCycles.Wait()
		close(done)
	}()
	bound := d.outboxPollJoinWait
	if bound <= 0 {
		bound = outboxPollJoinWait
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		d.logger.Printf("outbox_poll: a tick is still running %s after the ticker stopped; Run leaves without it", bound)
	}
}

// outboxPollFiledPath is the file a poll records the requests it has filed in:
// <town>/.runtime/outbox-poll/filed.json. It sits in the town's runtime rather
// than in its bead store because it is the daemon's own memory of what it
// already did, not a record about the town (gt-0ghqvp).
func outboxPollFiledPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "outbox-poll", "filed.json")
}

// outboxPollRequestHash is the content hash one request is deduped by: the seat
// and the identity the request is filed under, and the bytes of the two outbox
// files the seat wrote. Each field is length-prefixed, so no two different
// requests can spell the same hash by moving a byte from one field into the
// next. A seat that changes either file has written a different request, and a
// seat that writes the same bytes again has not.
func outboxPollRequestHash(req outboxPollRequest) string {
	h := sha256.New()
	fields := [][]byte{[]byte(req.Seat), []byte(req.Rig), []byte(req.Polecat), []byte(req.Bead), req.Result, req.Notes}
	for _, field := range fields {
		h.Write([]byte(strconv.Itoa(len(field)) + ":"))
		h.Write(field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// outboxPollFiledFile is the file's shape: every request hash the poll has
// filed, as lowercase hex, and every raised escalation key, each in sorted
// order. A file with no "raised" key loads with no raised keys.
type outboxPollFiledFile struct {
	Filed  []string `json:"filed"`
	Raised []string `json:"raised,omitempty"`
}

// outboxPollUnfiled is one seat's filing failures: its bead, the latest cause,
// and the count of ticks in a row that failed to file its request (gt-ap1bd6).
type outboxPollUnfiled struct {
	Seat, Bead, Cause string
	Count             int
}

// outboxPollFailureCause is err's text as one line, cut to 300 bytes on a rune boundary.
func outboxPollFailureCause(err error) string {
	text := strings.ReplaceAll(err.Error(), "\n", " ")
	if len(text) <= 300 {
		return text
	}
	cut := 300
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// outboxPollFiled is the poll's record of the requests it has filed, by content
// hash: the set in memory, and the file under the town's .runtime that carries
// it to a poll built later, which is how a restarted daemon skips what an
// earlier one filed (gt-0ghqvp).
//
// The poll is built for each tick it runs, so the memory serves the seats of
// one tick; the file is what an earlier tick, and a restarted daemon, reads.
// A town runs one daemon, which is the file's only writer. The file holds one
// 64-character hash per distinct request content the poll filed and is never
// pruned: a seat's outbox usually changes a few times while it runs, and each
// change is a request of its own.
type outboxPollFiled struct {
	path string

	mu     sync.Mutex
	loaded bool
	err    error
	hashes map[string]struct{}
	raised map[string]struct{}
	// failMu guards unfiled, the per-seat failures kept in memory on this record and never written to the file.
	failMu  sync.Mutex
	unfiled map[string]outboxPollUnfiled
}

// errOutboxPollFiledDoesNotParse marks a record whose bytes do not parse: the
// tick sets it aside and reads the seats with an empty record, while a record
// that cannot be read refuses the tick (gt-djco51).
var errOutboxPollFiledDoesNotParse = errors.New("do not parse")

// newOutboxPollFiled returns the record of one poll's filed requests, reading
// path when it is first asked.
func newOutboxPollFiled(path string) *outboxPollFiled {
	return &outboxPollFiled{path: path, unfiled: make(map[string]outboxPollUnfiled)}
}

// load reads the file into memory, once. A file that is not there is a poll
// that has filed nothing yet; a file that cannot be read or does not parse is
// an error, never an empty set: a poll that forgot what it filed would file
// every request again. The failure is remembered for the record's life, so a
// tick's read costs at most one attempt.
func (f *outboxPollFiled) load() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loadLocked()
}

func (f *outboxPollFiled) loadLocked() error {
	if f.loaded {
		return f.err
	}
	f.loaded = true
	body, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		f.hashes = make(map[string]struct{})
		f.raised = make(map[string]struct{})
		return nil
	}
	if err != nil {
		f.err = fmt.Errorf("reading the requests the poll has filed, %s: %w", f.path, err)
		return f.err
	}
	var file outboxPollFiledFile
	if err := json.Unmarshal(body, &file); err != nil {
		f.err = fmt.Errorf("the poll's filed requests in %s: %w: %v", f.path, errOutboxPollFiledDoesNotParse, err)
		return f.err
	}
	f.hashes = make(map[string]struct{}, len(file.Filed))
	for _, hash := range file.Filed {
		f.hashes[hash] = struct{}{}
	}
	f.raised = make(map[string]struct{}, len(file.Raised))
	for _, key := range file.Raised {
		f.raised[key] = struct{}{}
	}
	return nil
}

// readFailed reports whether the record's file could not be read or parsed. A
// record that has not been asked yet has not failed.
func (f *outboxPollFiled) readFailed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err != nil
}

// recordFailure counts seat's unfiled request by one, with this tick's bead and cause.
func (f *outboxPollFiled) recordFailure(seat, bead string, err error) {
	f.failMu.Lock()
	defer f.failMu.Unlock()
	prev, cause := f.unfiled[seat], outboxPollFailureCause(err)
	f.unfiled[seat] = outboxPollUnfiled{seat, bead, cause, prev.Count + 1}
}

// clearFailure forgets seat's failures: its request filed.
func (f *outboxPollFiled) clearFailure(seat string) {
	f.failMu.Lock()
	defer f.failMu.Unlock()
	delete(f.unfiled, seat)
}

// retainFailures drops the entries of seats the tick did not read.
func (f *outboxPollFiled) retainFailures(read map[string]struct{}) {
	f.failMu.Lock()
	defer f.failMu.Unlock()
	for seat := range f.unfiled {
		if _, ok := read[seat]; !ok {
			delete(f.unfiled, seat)
		}
	}
}

// failures returns the entries sorted by seat, for the attention collector.
func (f *outboxPollFiled) failures() []outboxPollUnfiled {
	f.failMu.Lock()
	defer f.failMu.Unlock()
	out := make([]outboxPollUnfiled, 0, len(f.unfiled))
	for _, entry := range f.unfiled {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seat < out[j].Seat })
	return out
}

// has reports whether hash is a request the poll already filed.
func (f *outboxPollFiled) has(hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.loadLocked(); err != nil {
		return false, err
	}
	_, ok := f.hashes[hash]
	return ok, nil
}

// record remembers hash and writes the whole set back to the file. The hash is
// remembered even when the write fails, so this process does not file the
// request again and the next record's write carries it: a failed write is
// returned for the tick to log, never dropped, and never read as an unrecorded
// request.
func (f *outboxPollFiled) record(hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.loadLocked(); err != nil {
		return err
	}
	f.hashes[hash] = struct{}{}
	return f.writeLocked()
}

// hasRaised reports whether key is an escalation the poll has raised. An
// unreadable file is an error, never false, or the seat end raises it again.
func (f *outboxPollFiled) hasRaised(key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.loadLocked(); err != nil {
		return false, err
	}
	_, ok := f.raised[key]
	return ok, nil
}

// recordRaised remembers key as an escalation request the poll has raised, and
// writes the whole record back, as record does for a hash.
func (f *outboxPollFiled) recordRaised(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.loadLocked(); err != nil {
		return err
	}
	f.raised[key] = struct{}{}
	return f.writeLocked()
}

// writeLocked replaces the file with the sets: a reader sees either the previous
// sets or these, never a half-written file. The directory is the poll's own
// and private, and the file is replaced through atomicfile, which writes a temp
// file beside it and renames it over.
func (f *outboxPollFiled) writeLocked() error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	file := outboxPollFiledFile{Filed: outboxPollSortedSet(f.hashes), Raised: outboxPollSortedSet(f.raised)}
	if err := atomicfile.WriteJSONWithPerm(f.path, file, 0o600); err != nil {
		return fmt.Errorf("writing the poll's filed requests to %s: %w", f.path, err)
	}
	return nil
}

// outboxPollSortedSet lists set's members in sorted order, so the file's bytes
// do not depend on map order.
func outboxPollSortedSet(set map[string]struct{}) []string {
	members := make([]string, 0, len(set))
	for member := range set {
		members = append(members, member)
	}
	sort.Strings(members)
	return members
}
