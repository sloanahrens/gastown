package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

var (
	archiveRequestFile = filepath.Join(maintTestDir, ArchiveRequestFileName)
	archiveResultFile  = filepath.Join(maintTestDir, ArchiveResultFileName)
)

func newTestArchiveRequest(files MaintFiles, clock Clock) *ArchiveRequest {
	return &ArchiveRequest{Dir: maintTestDir, Files: files, Clock: clock}
}

// The archive request uses its own file pair: a maintenance request and result
// already in the directory are neither read nor cleared.
func TestArchiveRequestWritesOnlyItsOwnPair(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	clock := newFakeMaintClock(maintTestStart())
	putMaintJSON(t, files, maintRequestFile, RequestFile{RunID: "run-maintenance", At: maintTestStart()})
	putMaintJSON(t, files, maintResultFile, MaintenanceResult{RunID: "run-maintenance", Outcome: "completed"})

	if err := newTestArchiveRequest(files, clock).Request("run-archive"); err != nil {
		t.Fatalf("Request: %v", err)
	}

	entry, ok := files.entry(archiveRequestFile)
	if !ok {
		t.Fatal("the archive request file was not created")
	}
	if !strings.Contains(string(entry.data), "run-archive") {
		t.Errorf("archive request = %s, want run-archive", entry.data)
	}
	if _, ok := files.entry(maintRequestFile); !ok {
		t.Errorf("the maintenance request was removed by an archive request")
	}
	if _, ok := files.entry(maintResultFile); !ok {
		t.Errorf("the maintenance result was cleared by an archive request")
	}
	if _, ok := files.entry(archiveResultFile); ok {
		t.Errorf("a result file was written by the request")
	}
}

// Two archive requests do not overwrite each other: the exclusive create keeps
// the first, and the second is refused by run id.
func TestArchiveRequestIsExclusive(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	clock := newFakeMaintClock(maintTestStart())
	req := newTestArchiveRequest(files, clock)
	if err := req.Request("run-first"); err != nil {
		t.Fatalf("first Request: %v", err)
	}

	if err := req.Request("run-second"); err == nil {
		t.Fatal("a second archive request for another run id was accepted")
	} else if !strings.Contains(err.Error(), "run-first") {
		t.Errorf("error = %v, want it to name the waiting run", err)
	}
	if entry, ok := files.entry(archiveRequestFile); !ok || !strings.Contains(string(entry.data), "run-first") {
		t.Errorf("the first request was overwritten: %q", entry.data)
	}

	if err := req.Request("run-first"); err != nil {
		t.Errorf("a repeated request for the same run id: %v", err)
	}
}

// Wait returns the daemon's archive results, and reports failed for anything
// that does not answer this run.
func TestArchiveRequestWait(t *testing.T) {
	t.Parallel()

	t.Run("the daemon's result", func(t *testing.T) {
		t.Parallel()
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		files.put(archiveResultFile, []byte(`{"run_id":"run-archive","outcome":"completed","detail":"hq: archived"}`), 0o600)

		got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, "run-archive", maintTestTimeout, maintTestPoll)
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if got.Outcome != "completed" || got.Detail != "hq: archived" {
			t.Errorf("result = %+v, want the archive result", got)
		}
	})

	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())

		got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, "run-archive", maintTestTimeout, maintTestPoll)
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if got.Outcome != "failed" || !strings.Contains(got.Detail, ArchiveResultFileName) {
			t.Errorf("result = %+v, want failed naming %s", got, ArchiveResultFileName)
		}
	})

	t.Run("another run's result", func(t *testing.T) {
		t.Parallel()
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveResultFile, MaintenanceResult{RunID: "run-other", Outcome: "completed"})

		got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, "run-archive", maintTestTimeout, maintTestPoll)
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if got.Outcome != "failed" {
			t.Errorf("result = %+v, want failed for another run's result", got)
		}
	})
}

// The empty run id is refused before any file is touched, as the maintenance
// protocol refuses it.
func TestArchiveRequestEmptyRunID(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	clock := newFakeMaintClock(maintTestStart())
	req := newTestArchiveRequest(files, clock)

	if err := req.Request(""); err == nil {
		t.Error("Request(\"\") returned nil")
	}
	if _, err := req.Wait(context.Background(), clock.sleep, "", maintTestTimeout, maintTestPoll); err == nil {
		t.Error("Wait(\"\") returned nil")
	}
	if entry, ok := files.entry(archiveRequestFile); ok {
		t.Errorf("the refused request wrote %q", entry.data)
	}
}

// A request file that exists but cannot be read is an error rather than a new
// request, so a run never writes over the file it could not see.
func TestArchiveRequestUnreadableExisting(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	clock := newFakeMaintClock(maintTestStart())
	files.put(archiveRequestFile, []byte(`{"run_id":"run-other"}`), 0o600)
	boom := errors.New("input/output error")
	files.readErr[archiveRequestFile] = boom

	err := newTestArchiveRequest(files, clock).Request("run-archive")
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the read error", err)
	}
}

// The failure branches requestCycle shares with the maintenance request, held
// on the archive pair. The unreadable and malformed existing request branches
// are TestArchiveRequestUnreadableExisting and
// TestArchiveRequestCorruptRequestFileNamesTheFileToRemove.
func TestArchiveRequestFailureBranches(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		seed func(t *testing.T, files *fakeMaintFiles)
		want string
	}{
		{
			name: "stale result cannot be removed",
			seed: func(_ *testing.T, files *fakeMaintFiles) {
				files.removeErr[archiveResultFile] = errors.New("permission denied")
			},
			want: "clear stale archive result",
		},
		{
			name: "request file cannot be created",
			seed: func(_ *testing.T, files *fakeMaintFiles) {
				files.createErr[archiveRequestFile] = errors.New("disk full")
			},
			want: "create archive request",
		},
		{
			name: "stale result and the request cannot be removed",
			seed: func(_ *testing.T, files *fakeMaintFiles) {
				files.removeErr[archiveResultFile] = errors.New("permission denied")
				files.removeErr[archiveRequestFile] = errors.New("permission denied")
			},
			want: "release request",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := newFakeMaintFiles()
			tt.seed(t, files)
			err := newTestArchiveRequest(files, newFakeMaintClock(maintTestStart())).Request(maintTestRunID)
			if err == nil {
				t.Fatalf("Request returned nil, want an error naming %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not name %q", err, tt.want)
			}
		})
	}
}

func TestArchiveRequestSameRunIsIdempotentAndAForeignRunIsRefused(t *testing.T) {
	t.Parallel()

	t.Run("same run id", func(t *testing.T) {
		t.Parallel()
		files := newFakeMaintFiles()
		start := maintTestStart()
		clock := newFakeMaintClock(start)
		req := newTestArchiveRequest(files, clock)
		if err := req.Request(maintTestRunID); err != nil {
			t.Fatalf("first Request: %v", err)
		}
		first, ok := files.entry(archiveRequestFile)
		if !ok {
			t.Fatalf("first Request did not create %s", archiveRequestFile)
		}
		clock.now = start.Add(time.Minute)
		if err := req.Request(maintTestRunID); err != nil {
			t.Fatalf("second Request for the same run: %v", err)
		}
		second, ok := files.entry(archiveRequestFile)
		if !ok {
			t.Fatalf("second Request removed %s", archiveRequestFile)
		}
		if !bytes.Equal(second.data, first.data) {
			t.Errorf("second Request rewrote the request file: %q, want %q", second.data, first.data)
		}
	})

	t.Run("foreign run id", func(t *testing.T) {
		t.Parallel()
		files := newFakeMaintFiles()
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: "other-run", At: maintTestStart()})
		err := newTestArchiveRequest(files, newFakeMaintClock(maintTestStart())).Request(maintTestRunID)
		if err == nil {
			t.Fatal("Request over another run's request returned nil")
		}
		if !strings.Contains(err.Error(), "other-run") {
			t.Errorf("error %q does not name the run that holds the request", err)
		}
		if entry, ok := files.entry(archiveRequestFile); !ok || !bytes.Contains(entry.data, []byte("other-run")) {
			t.Errorf("Request overwrote the other run's request file")
		}
	})
}

func TestArchiveRequestKeepsAnotherRunsResult(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	start := maintTestStart()
	putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: "other-run", At: start})
	putMaintJSON(t, files, archiveResultFile, MaintenanceResult{
		RunID:   "other-run",
		Outcome: "completed",
		At:      start,
		Detail:  "the other run's cycle",
	})
	before, ok := files.entry(archiveResultFile)
	if !ok {
		t.Fatalf("seed did not write %s", archiveResultFile)
	}

	err := newTestArchiveRequest(files, newFakeMaintClock(start)).Request(maintTestRunID)
	if err == nil {
		t.Fatal("Request over another run's request returned nil")
	}
	if !strings.Contains(err.Error(), "other-run") {
		t.Errorf("error %q does not name the run that holds the request", err)
	}
	after, ok := files.entry(archiveResultFile)
	if !ok {
		t.Fatalf("Request removed the other run's result file %s", archiveResultFile)
	}
	if !bytes.Equal(after.data, before.data) || after.mode != before.mode {
		t.Errorf("Request changed the other run's result file: got %q mode %o, want %q mode %o", after.data, after.mode, before.data, before.mode)
	}
}

// The archive request writes its own file and clears a result the daemon left
// from an earlier archive run, as the maintenance request does for its pair.
func TestArchiveRequestClearsAStaleResult(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	start := maintTestStart()
	putMaintJSON(t, files, archiveResultFile, MaintenanceResult{
		RunID:   "earlier-run",
		Outcome: "completed",
		At:      start.Add(-time.Hour),
	})

	if err := newTestArchiveRequest(files, newFakeMaintClock(start)).Request("run-archive"); err != nil {
		t.Fatalf("Request: %v", err)
	}

	entry, ok := files.entry(archiveRequestFile)
	if !ok {
		t.Fatalf("request file %s was not created", archiveRequestFile)
	}
	if entry.mode != 0o600 {
		t.Errorf("request file mode = %o, want 600", entry.mode)
	}
	var req RequestFile
	if err := json.Unmarshal(entry.data, &req); err != nil {
		t.Fatalf("parse request file: %v", err)
	}
	if req.RunID != "run-archive" {
		t.Errorf("request run id = %q, want %q", req.RunID, "run-archive")
	}
	if !req.At.Equal(start) {
		t.Errorf("request At = %v, want the clock's %v", req.At, start)
	}
	if _, ok := files.entry(archiveResultFile); ok {
		t.Errorf("stale result file %s survived Request", archiveResultFile)
	}
}

// A malformed archive request file is reported with the file to remove, not
// overwritten or read as absent.
func TestArchiveRequestCorruptRequestFileNamesTheFileToRemove(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	files.put(archiveRequestFile, []byte("{"), 0o600)

	err := newTestArchiveRequest(files, newFakeMaintClock(maintTestStart())).Request("run-archive")
	if err == nil {
		t.Fatal("Request over a malformed request file returned nil")
	}
	if !strings.Contains(err.Error(), archiveRequestFile) {
		t.Errorf("error %q does not name %s", err, archiveRequestFile)
	}
	if !strings.Contains(err.Error(), "remove") {
		t.Errorf("error %q does not say to remove the file", err)
	}
	if entry, ok := files.entry(archiveRequestFile); !ok || !bytes.Equal(entry.data, []byte("{")) {
		t.Errorf("Request changed the malformed request file instead of reporting it")
	}
}

// A clock time JSON cannot carry fails the encode before any file is written.
func TestArchiveRequestRefusesATimeThatCannotBeEncoded(t *testing.T) {
	t.Parallel()
	files := newFakeMaintFiles()
	// time.Time cannot encode a year outside [0,9999], which is the one way
	// encoding the request can fail.
	clock := newFakeMaintClock(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))

	err := newTestArchiveRequest(files, clock).Request("run-archive")
	if err == nil {
		t.Fatal("Request with an unencodable time returned nil")
	}
	if !strings.Contains(err.Error(), "encode archive request") {
		t.Errorf("error %q does not name the encode", err)
	}
	if _, ok := files.entry(archiveRequestFile); ok {
		t.Errorf("Request wrote a request file for a time it could not encode")
	}
}

func TestArchiveWaitMissingOrForeignResultIsFailed(t *testing.T) {
	t.Parallel()
	foreign := MaintenanceResult{RunID: "other-run", Outcome: "completed", At: maintTestStart()}
	for _, tt := range []struct {
		name     string
		foreign  *MaintenanceResult
		wantLies []string
	}{
		{"no result file", nil, []string{"without writing " + ArchiveResultFileName}},
		{"result for another run", &foreign, []string{"other-run", maintTestRunID}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				files := newFakeMaintFiles()
				clock := newFakeMaintClock(maintTestStart())
				putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: clock.now})
				clock.onSleep = func(n int) {
					if n != 1 {
						return
					}
					if err := files.Remove(archiveRequestFile); err != nil {
						t.Fatalf("remove request: %v", err)
					}
					if tt.foreign != nil {
						putMaintJSON(t, files, archiveResultFile, *tt.foreign)
					}
				}
				got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
				if err != nil {
					t.Fatalf("Wait: %v", err)
				}
				if got.Outcome != "failed" {
					t.Errorf("Outcome = %q, want %q", got.Outcome, "failed")
				}
				for _, lie := range tt.wantLies {
					if !strings.Contains(got.Detail, lie) {
						t.Errorf("Detail = %q, want it to name %q", got.Detail, lie)
					}
				}
			})
		})
	}
}

func TestArchiveWaitRefusesAnUnreadableOrMalformedResult(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		seed       func(t *testing.T, files *fakeMaintFiles)
		wantDetail string
	}{
		{"unreadable result", func(t *testing.T, files *fakeMaintFiles) {
			putMaintJSON(t, files, archiveResultFile, MaintenanceResult{RunID: maintTestRunID, Outcome: "completed"})
			files.readErr[archiveResultFile] = errors.New("input/output error")
		}, "read archive result"},
		{"malformed result", func(_ *testing.T, files *fakeMaintFiles) {
			files.put(archiveResultFile, []byte("{"), 0o600)
		}, "parse archive result"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				files := newFakeMaintFiles()
				tt.seed(t, files)
				clock := newFakeMaintClock(maintTestStart())
				got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
				if err != nil {
					t.Fatalf("Wait: %v", err)
				}
				if got.Outcome != "failed" || !strings.Contains(got.Detail, tt.wantDetail) {
					t.Errorf("Wait = %+v, want failed naming %q", got, tt.wantDetail)
				}
			})
		})
	}
}

func TestArchiveWaitTimeoutIsDeferredAndLeavesTheRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		start := maintTestStart()
		clock := newFakeMaintClock(start)
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: start})
		got, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		want := MaintenanceResult{Outcome: "deferred", Detail: "the daemon did not finish in time"}
		if got != want {
			t.Errorf("Wait = %+v, want %+v", got, want)
		}
		if _, ok := files.entry(archiveRequestFile); !ok {
			t.Errorf("request file %s was removed on timeout", archiveRequestFile)
		}
		if sleepsWant := int(maintTestTimeout / maintTestPoll); len(clock.sleeps) != sleepsWant {
			t.Errorf("Wait slept %d times, want %d", len(clock.sleeps), sleepsWant)
		}
		if waited := clock.now.Sub(start); waited != maintTestTimeout {
			t.Errorf("Wait waited %v, want %v", waited, maintTestTimeout)
		}
	})
}

func TestArchiveWaitRefusesAnUnreadableRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: clock.now})
		files.readErr[archiveRequestFile] = errors.New("input/output error")
		_, err := newTestArchiveRequest(files, clock).Wait(context.Background(), clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if err == nil || !strings.Contains(err.Error(), "read archive request") {
			t.Fatalf("Wait = %v, want an error naming the request read", err)
		}
	})
}

// Wait reports the context error before its first poll: a canceled context is
// not answered with a request poll or a result read.
func TestArchiveWaitCancelledBeforeTheFirstPoll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: clock.now})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := newTestArchiveRequest(files, clock)

		_, err := req.Wait(ctx, clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait error = %v, want context.Canceled", err)
		}
		if len(clock.sleeps) != 0 {
			t.Errorf("Wait slept %d times after cancellation, want 0", len(clock.sleeps))
		}
	})
}

// A canceled context wins over a result the daemon already wrote: the wait
// reports the context error, not the result.
func TestArchiveWaitCancelledWithAResultAvailableReturnsTheContextError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveResultFile, MaintenanceResult{RunID: maintTestRunID, Outcome: "completed"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := newTestArchiveRequest(files, clock)

		_, err := req.Wait(ctx, clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait error = %v, want context.Canceled even though a result file exists", err)
		}
	})
}

// A context canceled between two polls is reported by the sleep that follows
// it, not swallowed into another poll.
func TestArchiveWaitCancelledDuringASleepReturnsTheContextError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: clock.now})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		clock.onSleep = func(int) { cancel() }
		req := newTestArchiveRequest(files, clock)

		_, err := req.Wait(ctx, clock.sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait error = %v, want context.Canceled", err)
		}
	})
}

// The sleep's own error reaches the caller instead of being read as another
// poll.
func TestArchiveWaitReturnsASleepError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := newFakeMaintFiles()
		clock := newFakeMaintClock(maintTestStart())
		putMaintJSON(t, files, archiveRequestFile, RequestFile{RunID: maintTestRunID, At: clock.now})
		sentinel := errors.New("sleep failed")
		// The sleep advances the clock so a Wait that ignored the error would
		// reach its timeout and fail, not poll forever.
		sleep := func(_ context.Context, d time.Duration) error {
			clock.now = clock.now.Add(d)
			return sentinel
		}
		req := newTestArchiveRequest(files, clock)

		_, err := req.Wait(context.Background(), sleep, maintTestRunID, maintTestTimeout, maintTestPoll)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Wait error = %v, want %v", err, sentinel)
		}
	})
}
