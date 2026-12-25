package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/overseer"
)

var overseerNow = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

func TestOverseerLogRefusesAnUnknownKindAndListsTheAllowedOnes(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var out bytes.Buffer

	err := overseerLog(&out, town, "tinker", "did a thing", "", overseerNow)
	if err == nil {
		t.Fatal("an unknown kind was accepted")
	}
	for _, k := range overseer.Kinds() {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("the refusal %q does not list %q", err, k)
		}
	}
	if _, statErr := os.Stat(overseer.JournalPath(town)); statErr == nil {
		t.Error("a refused kind wrote the journal")
	}
	if out.Len() != 0 {
		t.Errorf("a refused kind printed %q", out.String())
	}
}

func TestOverseerLogWritesOneJSONLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var out bytes.Buffer

	if err := overseerLog(&out, town, "hold", "parked gt-abc\nuntil the question closes", "gt-abc", overseerNow); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(overseer.JournalPath(town))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("journal = %q, want exactly one line", raw)
	}
	var line map[string]string
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatalf("the line is not JSON: %v", err)
	}
	want := map[string]string{
		"ts": "2026-10-15T12:00:00Z", "kind": "hold",
		"text": "parked gt-abc until the question closes", "bead": "gt-abc",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("line[%q] = %q, want %q", k, line[k], v)
		}
	}
}

func TestOverseerBeatWritesTheHeartbeat(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var out bytes.Buffer

	if err := overseerBeat(&out, town, "idle", "overseer-1", overseerNow); err != nil {
		t.Fatal(err)
	}
	hb, have, err := overseer.ReadHeartbeat(town)
	if err != nil || !have {
		t.Fatalf("ReadHeartbeat = %+v, %v, %v", hb, have, err)
	}
	if !hb.TS.Equal(overseerNow) || hb.State != "idle" || hb.Session != "overseer-1" {
		t.Errorf("heartbeat = %+v", hb)
	}

	if err := overseerBeat(&out, town, "asleep", "", overseerNow); err == nil || !strings.Contains(err.Error(), "working") {
		t.Errorf("an unknown state = %v, want a refusal listing the states", err)
	}
	if after, _, _ := overseer.ReadHeartbeat(town); after.State != "idle" {
		t.Errorf("a refused beat replaced the heartbeat: %+v", after)
	}
}

// The commands are on the tree under gt overseer, and the flags the docs name
// are there.
func TestOverseerCommandsAreRegistered(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"beat", "log"} {
		c := lookupCommand(rootCmd, []string{"overseer", name})
		if c == nil {
			t.Fatalf("gt overseer %s is not registered", name)
		}
		if c.Name() != name {
			t.Errorf("gt overseer %s resolves to %q", name, c.Name())
		}
	}
	if overseerBeatCmd.Flags().Lookup("state") == nil || overseerLogCmd.Flags().Lookup("bead") == nil {
		t.Error("gt overseer beat --state or gt overseer log --bead is missing")
	}
}

// A working beat is refused while attention items are unacknowledged or
// escalations are open, and the refusal names them; the heartbeat stays as it
// was. The readers are passed in, so the test needs no beads; the heartbeat it checks is a file
// in a temp town.
func TestOverseerBeatRefusesWorkingWhileItemsAreOpen(t *testing.T) {
	t.Parallel()
	open := func(keys []string, escalations int) overseerOpenWork {
		return overseerOpenWork{
			items:       func(string) ([]string, error) { return keys, nil },
			escalations: func(string) (int, error) { return escalations, nil },
			running:     func(string) (int, error) { return 0, nil },
			backlog:     func(string) (int, error) { return 0, nil },
		}
	}

	town := t.TempDir()
	var out bytes.Buffer
	busy := open([]string{"escalation:hq-a", "risk:gt-b:1"}, 1)
	if err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, busy); err == nil {
		t.Fatal("a working beat with open items was recorded")
	} else {
		for _, want := range []string{"2 unacked attention item(s)", "1 open escalation(s)", "escalation:hq-a", "risk:gt-b:1"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal = %q, want it to name %q", err, want)
			}
		}
	}
	if hb, have, _ := overseer.ReadHeartbeat(town); have {
		t.Errorf("a refused working beat wrote a heartbeat: %+v", hb)
	}

	// Other states are not refused: an idle overseer may still record itself.
	if err := overseerBeatWith(&out, town, overseer.StateIdle, "overseer", overseerNow, busy); err != nil {
		t.Errorf("an idle beat with open items was refused: %v", err)
	}

	// Once everything is triaged, working is recorded.
	if err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, open(nil, 0)); err != nil {
		t.Errorf("a working beat with nothing open was refused: %v", err)
	}

	// A reader that fails refuses the beat instead of recording it.
	broken := overseerOpenWork{
		items:       func(string) ([]string, error) { return nil, errors.New("unreadable") },
		escalations: func(string) (int, error) { return 0, nil },
		running:     func(string) (int, error) { return 0, nil },
		backlog:     func(string) (int, error) { return 0, nil },
	}
	if err := overseerBeatWith(&out, t.TempDir(), overseer.StateWorking, "overseer", overseerNow, broken); err == nil || !strings.Contains(err.Error(), "reading attention") {
		t.Errorf("a failing attention reader = %v, want a refusal naming it", err)
	}
}

// TestOverseerBeatRefusesStalledTown refuses a stalled town and a read error (gt-3dqemn).
func TestOverseerBeatRefusesStalledTown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		running int
		backlog int
		runErr  error
		backErr error
		want    []string
	}{
		{name: "no seat and a backlog", backlog: 4, want: []string{"0 polecat seat(s) running", "4 unit(s) of backlog"}},
		{name: "seats running with a backlog", running: 2, backlog: 4},
		{name: "no seat and an empty backlog"},
		{name: "running read error", runErr: errors.New("reading running seats: seats unreadable"), backErr: errors.New("backlog read before running"), want: []string{"gt overseer beat: reading running seats: seats unreadable"}},
		{name: "backlog read error", backErr: errors.New("board unreadable"), want: []string{"gt overseer beat: reading the backlog", "board unreadable"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			open := overseerOpenWork{
				items:       func(string) ([]string, error) { return nil, nil },
				escalations: func(string) (int, error) { return 0, nil },
				running:     func(string) (int, error) { return tt.running, tt.runErr },
				backlog:     func(string) (int, error) { return tt.backlog, tt.backErr },
			}
			town := t.TempDir()
			err := overseerBeatWith(&bytes.Buffer{}, town, overseer.StateWorking, "overseer", overseerNow, open)
			_, have, _ := overseer.ReadHeartbeat(town)
			if (err != nil) != (len(tt.want) > 0) {
				t.Fatalf("beat error = %v, want error = %v", err, len(tt.want) > 0)
			}
			if have == (len(tt.want) > 0) {
				t.Fatalf("heartbeat written = %v, want %v", have, len(tt.want) == 0)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %q, want it to name %q", err, want)
				}
			}
		})
	}
}

// liveWithFakeSeats keeps the live attention and escalation readers and gives the seat and backlog
// readers fakes. A working beat that clears the first two checks reaches those readers, and the
// production ready board runs bd, which a unit test cannot fake (gt-3dqemn).
func liveWithFakeSeats(live overseerOpenWork) overseerOpenWork {
	live.running = func(string) (int, error) { return 2, nil }
	live.backlog = func(string) (int, error) { return 4, nil }
	return live
}

// TestOverseerBeatLiveReadersRefuseWorkingAgainstATown runs the production attention and escalation
// readers, the attention file and the bead plane's escalation count, against a temp town and an
// in-memory bead client, so the wiring liveOverseerOpenWork builds is tested without a bd process
// (gt-4tbmv).
func TestOverseerBeatLiveReadersRefuseWorkingAgainstATown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	db := beadsfake.New()
	live := liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return db }))
	var out bytes.Buffer
	acked := overseerNow

	// An unacknowledged item is refused and named, quoted; an acknowledged one is not counted.
	writeItems := func(items ...attention.Item) {
		t.Helper()
		if err := attention.WriteState(town, attention.State{Updated: overseerNow, Items: items}); err != nil {
			t.Fatalf("writing the attention state: %v", err)
		}
	}
	writeItems(attention.Item{Key: "risk:gt-b:1"}, attention.Item{Key: "red-main:gastown:internal/cmd", AckedAt: &acked})
	err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live)
	if err == nil || !strings.Contains(err.Error(), `"risk:gt-b:1"`) || strings.Contains(err.Error(), "red-main") {
		t.Fatalf("working with an unacked item = %v, want a refusal naming only the unacked key", err)
	}

	// A daemon-raised escalation is in the bead plane and as an esc: item: it is named once.
	db.Seed(beads.Issue{ID: "hq-esc1", Status: "open", Labels: []string{"gt:escalation"}})
	writeItems(attention.Item{Key: "esc:hq-esc1"})
	err = overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live)
	if err == nil || !strings.Contains(err.Error(), "0 open escalation(s) with no attention item") || !strings.Contains(err.Error(), `"esc:hq-esc1"`) {
		t.Fatalf("working with an escalation listed as an item = %v, want it named once, as an item", err)
	}

	// Everything triaged and no escalation open: working is recorded.
	writeItems(attention.Item{Key: "esc:hq-esc1", AckedAt: &acked})
	if err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() }))); err != nil {
		t.Fatalf("working with nothing open = %v, want the heartbeat recorded", err)
	}
	if _, have, _ := overseer.ReadHeartbeat(town); !have {
		t.Error("the working beat with nothing open wrote no heartbeat")
	}
}

// TestOverseerRefusalQuotesEachKey: keys are printed quoted, so a key with a newline or a quote
// cannot break the refusal's lines (gt-4tbmv).
func TestOverseerRefusalQuotesEachKey(t *testing.T) {
	t.Parallel()
	open := overseerOpenWork{
		items:       func(string) ([]string, error) { return []string{"risk:gt-b:1\nforged line"}, nil },
		escalations: func(string) (int, error) { return 0, nil },
		running:     func(string) (int, error) { return 0, nil },
		backlog:     func(string) (int, error) { return 0, nil },
	}
	var out bytes.Buffer
	err := overseerBeatWith(&out, t.TempDir(), overseer.StateWorking, "overseer", overseerNow, open)
	if err == nil || strings.Contains(err.Error(), "\nforged line") || !strings.Contains(err.Error(), `"risk:gt-b:1\nforged line"`) {
		t.Fatalf("refusal = %v, want the key quoted so its newline cannot start a line", err)
	}
}

// TestOverseerBeatLiveReaderCountsAcksFromAcksJSON: an item acknowledged in acks.json is not
// counted, though the daemon leaves its state item unacked; the rest are refused by key. A corrupt
// acks.json refuses the beat, since the acks cannot be read (gt-smdcj).
func TestOverseerBeatLiveReaderCountsAcksFromAcksJSON(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	live := liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() }))
	var out bytes.Buffer

	if err := attention.WriteState(town, attention.State{Updated: overseerNow, Items: []attention.Item{
		{Key: "risk:gt-a:1"}, {Key: "risk:gt-b:1"}, {Key: "red-main:gastown:internal/cmd"},
	}}); err != nil {
		t.Fatalf("writing the attention state: %v", err)
	}
	if err := attention.WriteAcks(town, attention.Acks{Acks: []attention.Ack{
		{Key: "risk:gt-a:1", At: overseerNow}, {Key: "red-main:gastown:internal/cmd", At: overseerNow},
	}}); err != nil {
		t.Fatalf("writing acks.json: %v", err)
	}
	err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live)
	if err == nil || !strings.Contains(err.Error(), "1 unacked attention item(s)") ||
		!strings.Contains(err.Error(), `"risk:gt-b:1"`) || strings.Contains(err.Error(), "risk:gt-a:1") ||
		strings.Contains(err.Error(), "red-main") {
		t.Fatalf("working with 2 of 3 items acked in acks.json = %v, want only risk:gt-b:1 refused", err)
	}

	// Every item acked: the beat is recorded.
	if err := attention.WriteAcks(town, attention.Acks{Acks: []attention.Ack{
		{Key: "risk:gt-a:1", At: overseerNow}, {Key: "risk:gt-b:1", At: overseerNow}, {Key: "red-main:gastown:internal/cmd", At: overseerNow},
	}}); err != nil {
		t.Fatalf("writing acks.json: %v", err)
	}
	if err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live); err != nil {
		t.Fatalf("working with every item acked = %v, want the heartbeat recorded", err)
	}

	// An unreadable acks.json refuses rather than counting or hiding items.
	if err := os.WriteFile(attention.AcksPath(town), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("corrupting acks.json: %v", err)
	}
	err = overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live)
	if err == nil || !strings.Contains(err.Error(), "reading acks") || !strings.Contains(err.Error(), "acks.json") {
		t.Fatalf("working with a corrupt acks.json = %v, want a refusal naming the acks file", err)
	}
}

// TestOverseerBeatMissingAcksCountsEveryItem: with no acks.json yet, every item is unacked and is
// named in the refusal (gt-smdcj).
func TestOverseerBeatMissingAcksCountsEveryItem(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	live := liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() })
	if err := attention.WriteState(town, attention.State{Updated: overseerNow, Items: []attention.Item{
		{Key: "risk:gt-a:1"}, {Key: "risk:gt-b:1"},
	}}); err != nil {
		t.Fatalf("writing the attention state: %v", err)
	}
	var out bytes.Buffer
	err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live)
	if err == nil || !strings.Contains(err.Error(), "2 unacked attention item(s)") ||
		!strings.Contains(err.Error(), `"risk:gt-a:1"`) || !strings.Contains(err.Error(), `"risk:gt-b:1"`) {
		t.Fatalf("working with no acks.json = %v, want both items named as unacked", err)
	}
}

// TestOverseerBeatCountsAnAckedAtAsAcked: a state item that carries acked_at, with no entry in
// acks.json, is not listed as unacked (gt-smdcj).
func TestOverseerBeatCountsAnAckedAtAsAcked(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	live := liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() }))
	acked := overseerNow
	if err := attention.WriteState(town, attention.State{Updated: overseerNow, Items: []attention.Item{
		{Key: "risk:gt-a:1", AckedAt: &acked},
	}}); err != nil {
		t.Fatalf("writing the attention state: %v", err)
	}
	if err := attention.WriteAcks(town, attention.Acks{}); err != nil {
		t.Fatalf("writing acks.json: %v", err)
	}
	var out bytes.Buffer
	if err := overseerBeatWith(&out, town, overseer.StateWorking, "overseer", overseerNow, live); err != nil {
		t.Fatalf("working with an item acked only by acked_at = %v, want the heartbeat recorded", err)
	}
}

// TestOverseerBeatEscalationAckDecidesWhetherItCounts: only a needed-human ack on
// esc:<id>, as the newest history line, stops an open escalation counting (gt-okd3d1).
func TestOverseerBeatEscalationAckDecidesWhetherItCounts(t *testing.T) {
	t.Parallel()
	esc := attention.Item{Key: "esc:hq-esc1", Kind: attention.KindEscalation}
	ackAs := func(d attention.Disposition) func(string) error {
		return func(town string) error { return attention.AcknowledgeItem(town, esc, overseerNow, d) }
	}
	tests := []struct {
		name     string
		ack      func(town string) error
		wantBeat bool
	}{
		{name: "needed-human", ack: ackAs(attention.DispositionNeededHuman), wantBeat: true},
		{name: "noise", ack: ackAs(attention.DispositionNoise)},
		{name: "needed-human then noise", ack: func(town string) error {
			if err := ackAs(attention.DispositionNeededHuman)(town); err != nil {
				return err
			}
			if err := attention.WriteAcks(town, attention.Acks{}); err != nil {
				return err
			}
			return ackAs(attention.DispositionNoise)(town)
		}},
		{name: "no disposition on the history line", ack: func(town string) error {
			line, err := json.Marshal(attention.AckRecord{TS: overseerNow, Key: esc.Key, Kind: esc.Kind})
			if err != nil {
				return err
			}
			if err := attention.WriteAcks(town, attention.Acks{Acks: []attention.Ack{{Key: esc.Key, At: overseerNow}}}); err != nil {
				return err
			}
			return os.WriteFile(attention.AcksHistoryPath(town), append(line, '\n'), 0o644)
		}},
		{name: "unacked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "hq-esc1", Status: "open", Labels: []string{"gt:escalation"}})
			if tt.ack != nil {
				if err := tt.ack(town); err != nil {
					t.Fatalf("acking hq-esc1: %v", err)
				}
			}
			live := liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return db }))
			err := overseerBeatWith(&bytes.Buffer{}, town, overseer.StateWorking, "overseer", overseerNow, live)
			_, have, _ := overseer.ReadHeartbeat(town)
			if tt.wantBeat {
				if err != nil || !have {
					t.Fatalf("working beat = %v (heartbeat written %v), want it recorded", err, have)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "1 open escalation(s) with no attention item") || have {
				t.Fatalf("working beat = %v (heartbeat written %v), want the escalation counted and the beat refused", err, have)
			}
		})
	}
}

// TestCountOpenEscalationsRefusesAnUnreadableAckFile: an acks.json or history
// file that cannot be read is an error, not a count (gt-okd3d1).
func TestCountOpenEscalationsRefusesAnUnreadableAckFile(t *testing.T) {
	t.Parallel()
	esc := attention.Item{Key: "esc:hq-esc1", Kind: attention.KindEscalation}
	breaks := map[string]func(town string) error{
		"acks.json": func(town string) error {
			return os.WriteFile(attention.AcksPath(town), []byte("{not json"), 0o644)
		},
		"acks-history.jsonl": func(town string) error {
			if err := os.Remove(attention.AcksHistoryPath(town)); err != nil {
				return err
			}
			return os.Mkdir(attention.AcksHistoryPath(town), 0o755)
		},
	}
	for name, breakFile := range breaks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := attention.AcknowledgeItem(town, esc, overseerNow, attention.DispositionNeededHuman); err != nil {
				t.Fatal(err)
			}
			if err := breakFile(town); err != nil {
				t.Fatal(err)
			}
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "hq-esc1", Status: "open", Labels: []string{"gt:escalation"}})
			if n, err := countOpenEscalations(db, town); err == nil {
				t.Errorf("countOpenEscalations = %d with an unreadable %s, want an error", n, name)
			}
		})
	}
}

// TestLiveOverseerOpenWorkWiresTheRunningReader: the live open-work struct
// carries the stalled-town seat reader wired to the production seat scan, so a
// town whose rigs config cannot be read is refused, not answered with a zero
// (gt-zqzouj).
func TestLiveOverseerOpenWorkWiresTheRunningReader(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	live := liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() })

	_, err := live.running(town)
	if err == nil || !strings.Contains(err.Error(), "reading running seats") || !strings.Contains(err.Error(), "loading rigs config for the seat snapshot") {
		t.Fatalf("live running reader = %v, want the production seat reader's refusal", err)
	}
}

// TestLiveOverseerOpenWorkWiresTheBacklogReader: the live open-work struct
// carries the stalled-town backlog reader wired to the production board and
// counter, so a town whose settings cannot be read is refused (gt-zqzouj).
func TestLiveOverseerOpenWorkWiresTheBacklogReader(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := filepath.Join(town, "settings", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, `{`)
	live := liveOverseerOpenWork(func(string) beads.Client { return beadsfake.New() })

	_, err := live.backlog(town)
	if err == nil || !strings.Contains(err.Error(), "reading the ready board") || !strings.Contains(err.Error(), "loading town settings") {
		t.Fatalf("live backlog reader = %v, want the production board reader's refusal", err)
	}
}

// TestOverseerBeatEscalationNeededHumanExemptionIsNoWiderThanTheAck: only a
// needed-human ack on esc:<id>, recorded in a readable history, stops an open
// escalation counting. Every other ack, and a history that cannot be read,
// still refuses a working beat (gt-bi095i).
func TestOverseerBeatEscalationNeededHumanExemptionIsNoWiderThanTheAck(t *testing.T) {
	t.Parallel()
	const escKey = "esc:hq-esc1"
	esc := attention.Item{Key: escKey, Kind: attention.KindEscalation}
	ack := func(key string, d attention.Disposition) func(string) error {
		return func(town string) error {
			return attention.AcknowledgeItem(town, attention.Item{Key: key, Kind: attention.KindEscalation}, overseerNow, d)
		}
	}
	tests := []struct {
		name string
		set  func(town string) error
		want string
	}{
		{name: "fixed-by-overseer", set: ack(escKey, attention.DispositionFixedByOverseer), want: "1 open escalation(s)"},
		{name: "noise", set: ack(escKey, attention.DispositionNoise), want: "1 open escalation(s)"},
		{name: "needed-human under another key", set: ack("esc:hq-other", attention.DispositionNeededHuman), want: "1 open escalation(s)"},
		{name: "acked in acks.json with no history line", set: func(town string) error {
			return attention.WriteAcks(town, attention.Acks{Acks: []attention.Ack{{Key: escKey, At: overseerNow}}})
		}, want: "1 open escalation(s)"},
		{name: "unacked state item", set: func(town string) error {
			return attention.WriteState(town, attention.State{Updated: overseerNow, Items: []attention.Item{esc}})
		}, want: `"esc:hq-esc1"`},
		{name: "unreadable ack history", set: func(town string) error {
			if err := attention.AcknowledgeItem(town, esc, overseerNow, attention.DispositionNeededHuman); err != nil {
				return err
			}
			if err := os.Remove(attention.AcksHistoryPath(town)); err != nil {
				return err
			}
			return os.Mkdir(attention.AcksHistoryPath(town), 0o755)
		}, want: "counting escalations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "hq-esc1", Status: "open", Labels: []string{"gt:escalation"}})
			if err := tt.set(town); err != nil {
				t.Fatalf("preparing the ack: %v", err)
			}
			live := liveWithFakeSeats(liveOverseerOpenWork(func(string) beads.Client { return db }))
			err := overseerBeatWith(&bytes.Buffer{}, town, overseer.StateWorking, "overseer", overseerNow, live)
			_, have, _ := overseer.ReadHeartbeat(town)
			if err == nil || !strings.Contains(err.Error(), tt.want) || have {
				t.Fatalf("working beat = %v (heartbeat written %v), want a refusal naming %q", err, have, tt.want)
			}
		})
	}
}
