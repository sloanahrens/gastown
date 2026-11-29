package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/diskmaint/disks"
	"github.com/steveyegge/gastown/internal/diskmaint/growth"
	"github.com/steveyegge/gastown/internal/testutil"
)

// diskMaintGrowthReadings is one pass's readings: the sandbox disk and the
// control disk, each with the bytes its share came from, and the Mac disk,
// which has no ring.
func diskMaintGrowthReadings() []disks.Reading {
	return []disks.Reading{
		{Name: diskMaintDiskColima, UsedPct: 50, UsedBytes: 50, TotalBytes: 100},
		{Name: diskMaintDiskControl, UsedPct: 25, UsedBytes: 25, TotalBytes: 100, AlertOnly: true},
		{Name: diskMaintDiskMac, UsedPct: 10},
	}
}

// diskMaintGrowthRing is the path of a disk's ring under the test town.
func diskMaintGrowthRing(d *Daemon, file string) string {
	return filepath.Join(d.config.TownRoot, ".runtime", "disk-growth", file+".jsonl")
}

// TestDiskMaintGrowthAppendsOneSamplePerDisk: a pass with two kept readings
// appends one sample to each disk's ring, carrying the used and total bytes
// the share came from; a disk with no ring writes nothing.
func TestDiskMaintGrowthAppendsOneSamplePerDisk(t *testing.T) {
	t.Parallel()
	d, _, f := diskMaintTestDaemon(t)
	f.readings = diskMaintGrowthReadings()

	d.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	for file, want := range map[string]growth.Sample{
		"sandbox": {At: diskMaintNow, UsedBytes: 50, TotalBytes: 100},
		"control": {At: diskMaintNow, UsedBytes: 25, TotalBytes: 100},
	} {
		got, err := growth.Read(diskMaintGrowthRing(d, file))
		if err != nil {
			t.Fatalf("reading the %s ring: %v", file, err)
		}
		if len(got) != 1 {
			t.Fatalf("%s ring holds %d samples, want one: %+v", file, len(got), got)
		}
		if !got[0].At.Equal(want.At) || got[0].UsedBytes != want.UsedBytes || got[0].TotalBytes != want.TotalBytes {
			t.Errorf("%s ring sample = %+v, want %+v", file, got[0], want)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(diskMaintGrowthRing(d, "sandbox")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("growth directory holds %d files, want the two kept rings", len(entries))
	}
}

// TestDiskMaintGrowthSpacesSamplesFiveMinutes: a pass inside five minutes of a
// disk's last sample appends nothing for it, and one at exactly five minutes
// appends again.
func TestDiskMaintGrowthSpacesSamplesFiveMinutes(t *testing.T) {
	t.Parallel()
	d, _, f := diskMaintTestDaemon(t)
	f.readings = diskMaintGrowthReadings()
	ctx := context.Background()

	d.readAndApplyDiskAlerts(ctx, diskMaintNow)
	d.readAndApplyDiskAlerts(ctx, diskMaintNow.Add(4*time.Minute))

	got, err := growth.Read(diskMaintGrowthRing(d, "sandbox"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("after a pass at +4m the sandbox ring holds %d samples, want the first one only", len(got))
	}

	d.readAndApplyDiskAlerts(ctx, diskMaintNow.Add(5*time.Minute))

	got, err = growth.Read(diskMaintGrowthRing(d, "sandbox"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("after a pass at +5m the sandbox ring holds %d samples, want two", len(got))
	}
}

// TestDiskMaintGrowthSpacingSurvivesRestart: a daemon that starts with a ring
// whose newest sample is two minutes old appends nothing for that disk on its
// first pass, so a restart does not break the five-minute spacing. The other
// disk, with no ring yet, still appends, which shows the pass ran.
func TestDiskMaintGrowthSpacingSurvivesRestart(t *testing.T) {
	t.Parallel()
	d, _, f := diskMaintTestDaemon(t)
	f.readings = diskMaintGrowthReadings()
	ring := diskMaintGrowthRing(d, "sandbox")
	if err := os.MkdirAll(filepath.Dir(ring), 0o700); err != nil {
		t.Fatal(err)
	}
	prior := diskMaintNow.Add(-2 * time.Minute)
	if err := growth.Append(ring, growth.Sample{At: prior, UsedBytes: 40, TotalBytes: 100}, 0); err != nil {
		t.Fatal(err)
	}

	d.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	got, err := growth.Read(ring)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].At.Equal(prior) {
		t.Fatalf("sandbox ring after a restarted pass = %+v, want only the prior sample at %v", got, prior)
	}
	control, err := growth.Read(diskMaintGrowthRing(d, "control"))
	if err != nil {
		t.Fatal(err)
	}
	if len(control) != 1 {
		t.Fatalf("control ring holds %d samples, want its own one", len(control))
	}
}

// TestDiskMaintGrowthRestartAppendsPastFiveMinutes: a fresh daemon whose ring's
// newest sample is six minutes old appends the pass's sample, so the restart
// seeding does not hold a disk past the five-minute spacing: the ring ends with
// the prior sample and the pass's new one.
func TestDiskMaintGrowthRestartAppendsPastFiveMinutes(t *testing.T) {
	t.Parallel()
	d, _, f := diskMaintTestDaemon(t)
	f.readings = diskMaintGrowthReadings()
	ring := diskMaintGrowthRing(d, "sandbox")
	if err := os.MkdirAll(filepath.Dir(ring), 0o700); err != nil {
		t.Fatal(err)
	}
	prior := diskMaintNow.Add(-6 * time.Minute)
	if err := growth.Append(ring, growth.Sample{At: prior, UsedBytes: 40, TotalBytes: 100}, 0); err != nil {
		t.Fatal(err)
	}

	d.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	got, err := growth.Read(ring)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("sandbox ring after a restarted pass = %+v, want the prior sample and the pass's new one", got)
	}
	if !got[0].At.Equal(prior) {
		t.Errorf("first ring sample at %v, want the prior one at %v", got[0].At, prior)
	}
	want := growth.Sample{At: diskMaintNow, UsedBytes: 50, TotalBytes: 100}
	if !got[1].At.Equal(want.At) || got[1].UsedBytes != want.UsedBytes || got[1].TotalBytes != want.TotalBytes {
		t.Errorf("pass's ring sample = %+v, want %+v", got[1], want)
	}
}

// TestDiskMaintGrowthUnreadableRingStaysDue: a ring whose only line growth.Read
// cannot parse seeds no last-sample time, so the disk is due on its first pass:
// the pass appends one sample to the ring, and the corrupt line is not a reason
// to hold the disk back.
func TestDiskMaintGrowthUnreadableRingStaysDue(t *testing.T) {
	t.Parallel()
	d, _, f := diskMaintTestDaemon(t)
	f.readings = diskMaintGrowthReadings()
	ring := diskMaintGrowthRing(d, "sandbox")
	if err := os.MkdirAll(filepath.Dir(ring), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ring, []byte("not a sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	got, err := growth.Read(ring)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].At.Equal(diskMaintNow) {
		t.Fatalf("sandbox ring after a pass over an unreadable ring = %+v, want one sample at %v", got, diskMaintNow)
	}
}

// TestDiskMaintGrowthSkipsReadingsItCannotUse: a reading that carries an error,
// or names no byte count, appends nothing for its disk, and the other disk's
// reading still appends.
func TestDiskMaintGrowthSkipsReadingsItCannotUse(t *testing.T) {
	t.Parallel()
	cases := map[string]disks.Reading{
		"a reading with an error": {
			Name: diskMaintDiskColima, UsedBytes: 50, TotalBytes: 100,
			Err: errors.New("the connection to the server was refused"),
		},
		"a reading that names no byte count": {
			Name: diskMaintDiskColima, UsedPct: 50,
		},
	}
	for name, colima := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, f := diskMaintTestDaemon(t)
			f.readings = []disks.Reading{colima, {Name: diskMaintDiskControl, UsedBytes: 25, TotalBytes: 100}}

			d.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

			if _, err := os.Stat(diskMaintGrowthRing(d, "sandbox")); !os.IsNotExist(err) {
				t.Fatalf("sandbox ring exists or cannot be checked (%v); want no sample for the unusable reading", err)
			}
			got, err := growth.Read(diskMaintGrowthRing(d, "control"))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 {
				t.Fatalf("control ring holds %d samples, want its own one", len(got))
			}
		})
	}
}

// TestDiskMaintGrowthUnwritableDirectoryKeepsTheAlerts: a growth directory that
// cannot be made logs one line for the pass and raises the same alerts a
// writable one does.
func TestDiskMaintGrowthUnwritableDirectoryKeepsTheAlerts(t *testing.T) {
	t.Parallel()
	readings := []disks.Reading{
		{Name: diskMaintDiskColima, UsedPct: 85, UsedBytes: 85, TotalBytes: 100},
		{Name: diskMaintDiskControl, UsedPct: 85, UsedBytes: 85, TotalBytes: 100, AlertOnly: true},
	}

	blocked, blockedLog, blockedFakes := diskMaintTestDaemon(t)
	runtimeDir := filepath.Join(blocked.config.TownRoot, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A regular file where the growth directory belongs: MkdirAll cannot make it.
	if err := os.WriteFile(filepath.Join(runtimeDir, "disk-growth"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	blockedFakes.readings = readings
	blocked.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	writable, _, writableFakes := diskMaintTestDaemon(t)
	writableFakes.readings = readings
	writable.readAndApplyDiskAlerts(context.Background(), diskMaintNow)

	if n := strings.Count(blockedLog.String(), "growth samples not recorded"); n != 1 {
		t.Fatalf("the unwritable pass logged %d growth lines, want exactly one:\n%s", n, blockedLog.String())
	}
	gotBlocked := diskMaintFingerprints(blockedFakes)
	gotWritable := diskMaintFingerprints(writableFakes)
	if !slices.Equal(gotBlocked, gotWritable) {
		t.Fatalf("alerts with an unwritable growth directory = %v, with a writable one = %v; want the same", gotBlocked, gotWritable)
	}
	want := []string{"diskmaint:colima", "diskmaint:control"}
	if !slices.Equal(gotWritable, want) {
		t.Fatalf("alerts = %v, want %v", gotWritable, want)
	}
}

// TestDiskMaintGrowthLastRingSample: the helper that seeds a restarted daemon's
// last-sample time returns the final sample's time when the ring has one, and
// false, with the zero time, for a missing ring, an empty one and one that
// cannot be read.
func TestDiskMaintGrowthLastRingSample(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	writeRing := func(times ...time.Time) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			t.Helper()
			for _, at := range times {
				if err := growth.Append(path, growth.Sample{At: at, UsedBytes: 1, TotalBytes: 10}, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	cases := map[string]struct {
		ring func(t *testing.T, path string)
		want time.Time
		ok   bool
	}{
		"a ring of three samples returns the third": {
			ring: writeRing(base, base.Add(5*time.Minute), base.Add(10*time.Minute)),
			want: base.Add(10 * time.Minute),
			ok:   true,
		},
		"a missing ring": {},
		"an empty ring": {
			ring: func(t *testing.T, path string) {
				t.Helper()
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		"an unreadable ring": {
			// A directory where the ring file belongs: it opens, but reading it fails.
			ring: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(testutil.PrivateTempDir(t), "sandbox.jsonl")
			if tc.ring != nil {
				tc.ring(t, path)
			}

			got, ok := lastRingSample(path)

			if ok != tc.ok {
				t.Fatalf("lastRingSample ok = %v, want %v (time %v)", ok, tc.ok, got)
			}
			if !got.Equal(tc.want) {
				t.Errorf("lastRingSample time = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDiskMaintGrowthSeedLast: seedDiskGrowthLast sets a disk's last-sample time
// from the final sample of its ring when the disk has no entry yet. An entry
// already there is left alone, and a missing or unreadable ring leaves the disk
// out of last.
func TestDiskMaintGrowthSeedLast(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		ring   func(t *testing.T, path string)
		preset time.Time
		want   time.Time
		ok     bool
	}{
		"a ring with a newest sample seeds the disk": {
			ring: func(t *testing.T, path string) {
				t.Helper()
				for _, at := range []time.Time{base, base.Add(5 * time.Minute)} {
					if err := growth.Append(path, growth.Sample{At: at, UsedBytes: 1, TotalBytes: 10}, 0); err != nil {
						t.Fatal(err)
					}
				}
			},
			want: base.Add(5 * time.Minute),
			ok:   true,
		},
		"an existing entry is left alone": {
			ring: func(t *testing.T, path string) {
				t.Helper()
				if err := growth.Append(path, growth.Sample{At: base.Add(5 * time.Minute), UsedBytes: 1, TotalBytes: 10}, 0); err != nil {
					t.Fatal(err)
				}
			},
			preset: base.Add(time.Minute),
			want:   base.Add(time.Minute),
			ok:     true,
		},
		"a missing ring leaves the disk out": {},
		"an unreadable ring leaves the disk out": {
			// A directory where the ring file belongs: it opens, but reading it fails.
			ring: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := diskMaintTestDaemon(t)
			path := diskMaintGrowthRing(d, "sandbox")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.ring != nil {
				tc.ring(t, path)
			}
			if !tc.preset.IsZero() {
				d.diskGrowth.last = map[string]time.Time{diskMaintDiskColima: tc.preset}
			}

			d.diskGrowth.mu.Lock()
			d.seedDiskGrowthLast(diskMaintDiskColima)
			d.diskGrowth.mu.Unlock()

			got, ok := d.diskGrowth.last[diskMaintDiskColima]
			if ok != tc.ok {
				t.Fatalf("disk has a last-sample time = %v, want %v (time %v)", ok, tc.ok, got)
			}
			if !got.Equal(tc.want) {
				t.Errorf("last-sample time = %v, want %v", got, tc.want)
			}
		})
	}
}

// diskMaintFingerprints is the sorted fingerprints of the escalations a test's
// notifier received.
func diskMaintFingerprints(f *diskMaintFakes) []string {
	var got []string
	for _, e := range f.notify.Escalations() {
		got = append(got, e.Escalation.Fingerprint)
	}
	slices.Sort(got)
	return got
}
