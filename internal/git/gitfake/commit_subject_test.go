package gitfake

import (
	"strings"
	"testing"
)

// A handle outside a repository answers no subject and the not-a-repository
// error.
func TestCommitSubjectOutsideARepository(t *testing.T) {
	t.Parallel()
	h := New().Open(t.TempDir()).(*handle)

	subject, err := h.CommitSubject("HEAD")

	if err == nil || !strings.Contains(err.Error(), "not a git repository") || subject != "" {
		t.Fatalf("CommitSubject = %q, %v; want the not-a-repository error and no subject", subject, err)
	}
}

// A revision the repository does not hold answers no subject and the
// unknown-revision error.
func TestCommitSubjectOfAnUnknownRevision(t *testing.T) {
	t.Parallel()
	h := operationCheckout(t)

	subject, err := h.CommitSubject(strings.Repeat("1", 40))

	if err == nil || !strings.Contains(err.Error(), "unknown revision") || subject != "" {
		t.Fatalf("CommitSubject = %q, %v; want the unknown-revision error and no subject", subject, err)
	}
}

// A revision starting with "-" is unknown to the model: an error, no subject.
func TestCommitSubjectOfAnOptionShapedRevision(t *testing.T) {
	t.Parallel()
	h := operationCheckout(t)

	subject, err := h.CommitSubject("--no-such-option")

	if err == nil || subject != "" {
		t.Fatalf("CommitSubject = %q, %v; want an error and no subject", subject, err)
	}
}
