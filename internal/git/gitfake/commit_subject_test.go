package gitfake

import (
	"strings"
	"testing"
)

// A handle outside a repository has no commit to read, so CommitSubject
// answers no subject and the not-a-repository error.
func TestCommitSubjectOutsideARepository(t *testing.T) {
	t.Parallel()
	h := New().Open(t.TempDir()).(*handle)

	subject, err := h.CommitSubject("HEAD")

	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("CommitSubject = %q, %v; want the not-a-repository error", subject, err)
	}
	if subject != "" {
		t.Errorf("CommitSubject = %q, want no subject with the error", subject)
	}
}

// A revision the repository does not hold has no subject, and CommitSubject
// names it as an unknown revision.
func TestCommitSubjectOfAnUnknownRevision(t *testing.T) {
	t.Parallel()
	h := operationCheckout(t)

	subject, err := h.CommitSubject(strings.Repeat("1", 40))

	if err == nil || !strings.Contains(err.Error(), "unknown revision") {
		t.Fatalf("CommitSubject = %q, %v; want the unknown-revision error", subject, err)
	}
	if subject != "" {
		t.Errorf("CommitSubject = %q, want no subject with the error", subject)
	}
}
