package dashboard

import (
	"testing"
	"testing/synctest"
	"time"
)

// Run starts the jobs poller when a reader is wired: a page that connects after
// Run starts reads the job list. The test waits on the read itself, not on the
// page frame, so it stays red when the wiring line in Run goes away while
// pollJobs keeps being tested directly (gt-m1tv32). The short interval is the
// poller's own clock, not a wait in the test: the hub's ticker drives the read
// once a page is watching.
func TestHubRunStartsJobsPoller(t *testing.T) {
	t.Parallel()

	read := make(chan struct{}, 1)
	h := NewHub(Config{
		Jobs: func() *Jobs {
			// Later ticks must not wedge Run's shutdown on a full channel.
			select {
			case read <- struct{}{}:
			default:
			}
			return &Jobs{Rows: []JobRow{{Name: "dolt_gc", State: "ok"}}, Worst: "ok"}
		},
		JobsEvery: time.Millisecond,
	})
	runHub(t, h)

	page, _ := h.Subscribe()
	defer h.Unsubscribe(page)

	wantSignal(t, read, "Run never started the jobs poller: the wired reader was not read")
}

// Run starts no jobs poller for a hub with no jobs reader, and Run still returns
// when ctx ends. The feed poller is the control: its read shows the hub's workers
// ran with a page watching, so a jobs source left unread is one no worker was
// started for rather than one the hub had no chance to read. Deleting the nil
// check in Run starts the jobs worker, which calls the missing reader and panics
// (gt-b0dk1a).
func TestHubRunNilJobsStartsNoPoller(t *testing.T) {
	t.Parallel()

	feedRead := make(chan struct{}, 1)
	h := NewHub(Config{
		Feed: func() []Entry {
			// Later ticks must not wedge Run's shutdown on a full channel.
			select {
			case feedRead <- struct{}{}:
			default:
			}
			return []Entry{{Text: "jobs pane has no reader"}}
		},
		FeedEvery: time.Millisecond,
	})
	runHub(t, h)

	page, _ := h.Subscribe()
	defer h.Unsubscribe(page)

	wantSignal(t, feedRead, "the hub's pollers never ran: the control feed was not read")

	st := h.State()
	if st.Jobs != nil {
		t.Fatalf("a hub with no jobs reader was sent a job list: %+v", st.Jobs)
	}
	if r, ok := st.Reads[SourceJobs]; ok {
		t.Fatalf("a hub with no jobs reader read the jobs source: %+v", r)
	}
}

// Run starts the Dolt poller when a reader is wired: a page that connects after
// Run starts reads the panel, and the test waits on the read itself rather than
// on a page frame, so the Dolt wiring line in Run going away turns it red while
// pollDolt keeps being tested directly (gt-asjuo1). The short interval is the
// poller's own clock, not a wait in the test: the hub reads a wired reader once
// a page is watching.
func TestHubRunStartsDoltPoller(t *testing.T) {
	t.Parallel()

	t.Run("wired reader is read", func(t *testing.T) {
		t.Parallel()

		read := make(chan struct{}, 1)
		h := NewHub(Config{
			Dolt: func() *DoltPanel {
				// Later ticks must not wedge Run's shutdown on a full channel.
				select {
				case read <- struct{}{}:
				default:
				}
				return &DoltPanel{Sections: []DoltSection{{Key: "latency", Title: "Query latency"}}}
			},
			DoltEvery: time.Millisecond,
		})
		runHub(t, h)

		page, _ := h.Subscribe()
		defer h.Unsubscribe(page)

		wantSignal(t, read, "Run never started the Dolt poller: the wired reader was not read")
	})

	// A hub with no Dolt reader starts no Dolt worker. The feed poller is the
	// control: its read shows the hub's workers ran with a page watching, so a
	// Dolt poll left unrecorded is one no worker was started for. The bubble
	// settles that rather than leaving it to timing. The first barrier waits
	// until Run has started every worker and parked it, so the page's wake
	// releases all of them at the same instant; the second joins them once they
	// have run their poll. A Dolt worker started by mistake shows in State.Polls,
	// because runPoll records pollDolt even when pollDolt returns early on its
	// own nil reader; deleting the nil check in Run starts that worker. DoltEvery
	// is a tenth of FeedEvery so a worker released only by the tick path has
	// ticked before the control feed read comes round.
	t.Run("nil reader starts no poller", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			feedRead := make(chan struct{}, 1)
			h := NewHub(Config{
				Feed: func() []Entry {
					// Later ticks must not wedge Run's shutdown on a full channel.
					select {
					case feedRead <- struct{}{}:
					default:
					}
					return []Entry{{Text: "Dolt panel has no reader"}}
				},
				FeedEvery: 10 * time.Millisecond,
				DoltEvery: time.Millisecond,
			})
			runHub(t, h)
			// Run has started every worker it is going to start, so the page
			// below holds each of them on the same wake channel.
			synctest.Wait()

			page, _ := h.Subscribe()
			defer h.Unsubscribe(page)

			wantSignal(t, feedRead, "the hub's pollers never ran: the control feed was not read")
			// The barrier joins every worker the page woke, so a worker started
			// by mistake has run its poll before the state below is read.
			synctest.Wait()

			st := h.State()
			if _, ok := st.Polls["pollDolt"]; ok {
				t.Fatalf("a hub with no Dolt reader ran the Dolt poll: Polls = %+v", st.Polls)
			}
			if st.Dolt != nil {
				t.Fatalf("a hub with no Dolt reader was sent a panel: %+v", st.Dolt)
			}
			if r, ok := st.Reads[SourceDolt]; ok {
				t.Fatalf("a hub with no Dolt reader read the Dolt source: %+v", r)
			}
		})
	})
}
