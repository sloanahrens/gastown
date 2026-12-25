package beads_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// detachClient interposes on Show and Update as another process's bd update does.
type detachClient struct {
	beads.Client
	shows     int
	updates   []beads.UpdateOptions
	revMode   string
	showErrAt int
	update    func(beads.Client, string, beads.UpdateOptions) error
}

func (c *detachClient) Show(id string) (*beads.Issue, error) {
	c.shows++
	if c.shows == c.showErrAt {
		return nil, errShow
	}
	is, err := c.Client.Show(id)
	if err == nil {
		switch c.revMode {
		case "nil":
			is.Revision = nil
		case "zero":
			zero := int64(0)
			is.Revision = &zero
		}
	}
	return is, err
}

func (c *detachClient) Update(id string, opts beads.UpdateOptions) error {
	c.updates = append(c.updates, opts)
	return c.update(c.Client, id, opts)
}

var errShow = errors.New("show failed")

// seededPinned seeds pinned gt-pin with attachment fields.
func seededPinned(f *beadsfake.Fake) string {
	f.Seed(beads.Issue{ID: "gt-pin", Title: "pinned", Status: beads.StatusPinned,
		Description: "attached_molecule: gt-mol-1\nattached_at: 2026-10-25T20:00:00Z\n\nbody"})
	return "gt-pin"
}

// TestDetachMoleculeWithAuditKeepsAnEditMadeBetweenReadAndWrite: an edit made
// after the detach's read survives while the attachment fields are gone.
func TestDetachMoleculeWithAuditKeepsAnEditMadeBetweenReadAndWrite(t *testing.T) {
	t.Parallel()
	f := beadsfake.New()
	id := seededPinned(f)
	const rework = "## Rework\n- keep this edit"
	edited := false
	c := &detachClient{Client: f, update: func(inner beads.Client, id string, opts beads.UpdateOptions) error {
		if !edited {
			edited = true
			cur, err := inner.Show(id)
			if err != nil {
				return err
			}
			desc := cur.Description + "\n\n" + rework
			if err := inner.Update(id, beads.UpdateOptions{Description: &desc}); err != nil {
				return err
			}
		}
		return inner.Update(id, opts)
	}}
	if _, err := beads.DetachMoleculeWithAudit(c, id, beads.DetachOptions{Operation: "burn"}); err != nil {
		t.Fatalf("DetachMoleculeWithAudit: %v", err)
	}
	after, err := f.Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !strings.Contains(after.Description, rework) || beads.ParseAttachmentFields(after) != nil || len(c.updates) != 2 {
		t.Errorf("after = %q, writes %d; want the rework edit, no attachment fields, 2 writes", after.Description, len(c.updates))
	}
}

// TestDetachMoleculeWithAuditWriteRefusals: guard refusal stops after 3 writes;
// other errors return at once; a re-read without attachments writes nothing.
func TestDetachMoleculeWithAuditWriteRefusals(t *testing.T) {
	t.Parallel()
	errStore := errors.New("store down")
	for _, tc := range []struct {
		name       string
		showErrAt  int
		stripped   bool
		updateErr  error
		wantErr    error
		wantWrites int
	}{
		{"every guard refused stops after 3 writes", 0, false, beads.ErrGuardNotHeld, beads.ErrGuardNotHeld, 3},
		{"non-guard error is not retried", 0, false, errStore, errStore, 1},
		{"re-read error after refusal", 2, false, beads.ErrGuardNotHeld, errShow, 1},
		{"re-read without attachments writes nothing", 0, true, beads.ErrGuardNotHeld, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := beadsfake.New()
			id := seededPinned(f)
			c := &detachClient{Client: f, showErrAt: tc.showErrAt, update: func(inner beads.Client, id string, _ beads.UpdateOptions) error {
				if tc.stripped {
					cur, err := inner.Show(id)
					if err != nil {
						return err
					}
					desc := beads.SetAttachmentFields(cur, nil)
					if err := inner.Update(id, beads.UpdateOptions{Description: &desc}); err != nil {
						return err
					}
				}
				return tc.updateErr
			}}
			if _, err := beads.DetachMoleculeWithAudit(c, id, beads.DetachOptions{}); !errors.Is(err, tc.wantErr) || len(c.updates) != tc.wantWrites {
				t.Fatalf("detach = %v after %d writes; want %v after %d", err, len(c.updates), tc.wantErr, tc.wantWrites)
			}
		})
	}
}

// TestDetachMoleculeWithAuditSendsNoGuardWithoutUsableRevision: nil or 0 rev sends no guard.
func TestDetachMoleculeWithAuditSendsNoGuardWithoutUsableRevision(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"nil", "zero"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := beadsfake.New()
			id := seededPinned(f)
			c := &detachClient{Client: f, revMode: mode, update: beads.Client.Update}
			if _, err := beads.DetachMoleculeWithAudit(c, id, beads.DetachOptions{}); err != nil {
				t.Fatalf("DetachMoleculeWithAudit: %v", err)
			}
			if len(c.updates) != 1 || c.updates[0].IfRevision != nil {
				t.Errorf("updates = %+v, want one write with nil IfRevision", c.updates)
			}
		})
	}
}

// TestFakeRevisionGuard: the fake's revision is never 0, changes on every
// Update, and a stale IfRevision writes nothing with ErrGuardNotHeld.
func TestFakeRevisionGuard(t *testing.T) {
	t.Parallel()
	f := beadsfake.New()
	is, err := f.Create(beads.CreateOptions{Title: "rev"})
	if err != nil || is.Revision == nil || *is.Revision == 0 {
		t.Fatalf("Create = %+v, %v; want a non-zero revision", is, err)
	}
	first := *is.Revision
	title := "first edit"
	if err := f.Update(is.ID, beads.UpdateOptions{Title: &title, IfRevision: &first}); err != nil {
		t.Fatalf("fresh guard: %v", err)
	}
	after, err := f.Show(is.ID)
	if err != nil || after.Revision == nil || *after.Revision == first || *after.Revision == 0 {
		t.Fatalf("Show = %+v, %v; want a changed non-zero revision", after, err)
	}
	stale := "stale edit"
	err = f.Update(is.ID, beads.UpdateOptions{Title: &stale, IfRevision: &first})
	got, showErr := f.Show(is.ID)
	if !errors.Is(err, beads.ErrGuardNotHeld) || showErr != nil || got.Title != title || *got.Revision != *after.Revision {
		t.Errorf("stale guard = %v, show %v, title %q rev %d; want ErrGuardNotHeld and no write", err, showErr, got.Title, *got.Revision)
	}
}

// TestRevisionGuardArgvAndDecode: Show decodes a revision past float64 exactly,
// RevisionGuard nil-hides 0, and Update sends --if-revision=<n> only when guarded.
func TestRevisionGuardArgvAndDecode(t *testing.T) {
	t.Parallel()
	const huge = int64(-6272386023739677187)
	var argv []string
	b := beads.New(t.TempDir(), beads.WithRunner(func(_ context.Context, args []string) ([]byte, []byte, error) {
		if args[0] == "show" {
			return []byte(`[{"id":"gt-r","title":"r","revision":-6272386023739677187}]`), nil, nil
		}
		argv = args
		return nil, nil, nil
	}))
	got, err := b.Show("gt-r")
	if err != nil || got.Revision == nil || *got.Revision != huge || got.RevisionGuard() == nil || *got.RevisionGuard() != huge {
		t.Fatalf("Show revision = %+v, %v; want exact %d", got, err, huge)
	}
	for _, r := range []*int64{nil, new(int64)} {
		if (&beads.Issue{Revision: r}).RevisionGuard() != nil {
			t.Errorf("RevisionGuard(%v) is non-nil, want nil", r)
		}
	}
	if (*beads.Issue)(nil).RevisionGuard() != nil {
		t.Error("RevisionGuard on a nil issue is non-nil, want nil")
	}
	status := "open"
	if err := b.Update("gt-r", beads.UpdateOptions{Status: &status, IfRevision: got.RevisionGuard()}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !slices.Contains(argv, "--if-revision=-6272386023739677187") {
		t.Errorf("argv = %q, want the if-revision word", argv)
	}
	if err := b.Update("gt-r", beads.UpdateOptions{Status: &status}); err != nil {
		t.Fatalf("Update without guard: %v", err)
	}
	if slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, "--if-revision") }) {
		t.Errorf("nil IfRevision sent a guard: %q", argv)
	}
}
