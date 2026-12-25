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
		if c.revMode == "nil" {
			is.Revision = nil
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

// TestDetachMoleculeWithAuditSendsNoGuardWithoutRevision: a read with no revision sends no guard.
func TestDetachMoleculeWithAuditSendsNoGuardWithoutRevision(t *testing.T) {
	t.Parallel()
	f := beadsfake.New()
	id := seededPinned(f)
	c := &detachClient{Client: f, revMode: "nil", update: beads.Client.Update}
	if _, err := beads.DetachMoleculeWithAudit(c, id, beads.DetachOptions{}); err != nil {
		t.Fatalf("DetachMoleculeWithAudit: %v", err)
	}
	if len(c.updates) != 1 || c.updates[0].IfRevision != nil {
		t.Errorf("updates = %+v, want one write with nil IfRevision", c.updates)
	}
}

// TestRevisionGuardArgvAndDecode: Show decodes a revision past float64 exactly,
// RevisionGuard keeps every int64 revision including 0, and Update sends
// --if-revision=<n> only when guarded.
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
	if (&beads.Issue{Revision: nil}).RevisionGuard() != nil || (*beads.Issue)(nil).RevisionGuard() != nil {
		t.Error("RevisionGuard without an issue or revision is non-nil, want nil")
	}
	if zero := (&beads.Issue{Revision: new(int64)}).RevisionGuard(); zero == nil || *zero != 0 {
		t.Errorf("RevisionGuard(0) = %v, want a guard on 0", zero)
	}
	status := "open"
	if err := b.Update("gt-r", beads.UpdateOptions{Status: &status, IfRevision: (&beads.Issue{Revision: new(int64)}).RevisionGuard()}); err != nil {
		t.Fatalf("Update at revision 0: %v", err)
	}
	if !slices.Contains(argv, "--if-revision=0") {
		t.Errorf("argv = %q, want --if-revision=0 for revision 0", argv)
	}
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
