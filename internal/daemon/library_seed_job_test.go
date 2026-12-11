package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// TestLibraryJobRead pins the Job read: a completed Job answers its applied key
// ("" when unannotated), the states match cacheTrimJobState, and an unreadable Job
// is an error naming it, with no state or key.
func TestLibraryJobRead(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("ab", 32)
	annotated := `{"metadata":{"annotations":{"` + cachevol.LibraryVersionsAnnotation + `":"` + key + `"}},`
	complete := `"status":{"conditions":[{"type":"Complete","status":"True"}]}}`
	active, failed := `"status":{"active":1}}`, `"status":{"failed":1}}`
	for _, tc := range []struct {
		name     string
		reply    cliReply
		canceled bool
		want     cacheTrimJobStateKind
		key      string
		wantErr  string
	}{
		{"complete with the annotation", cliReply{stdout: annotated + complete}, false, cacheTrimJobStateComplete, key, ""},
		{"complete without the annotation", cliReply{stdout: `{"metadata":{},` + complete}, false, cacheTrimJobStateComplete, "", ""},
		{"active with the annotation", cliReply{stdout: annotated + active}, false, cacheTrimJobStateActive, key, ""},
		{"failed with the annotation", cliReply{stdout: annotated + failed}, false, cacheTrimJobStateFailed, key, ""},
		{"a failed read", cliReply{stderr: librarySeedAbsent + "\nthe rest", code: 1}, false, 0, "", "Error from server (NotFound)"},
		{"a canceled context", cliReply{stdout: annotated + active}, true, 0, "", "context canceled"},
		{"a body that does not decode", cliReply{stdout: `{"status":`}, false, 0, "", "decoding the Job"},
		{"a status that is none of the three", cliReply{stdout: annotated + `"status":{"active":0}}`}, false, 0, "", "none of active, failed or complete"},
	} {
		ctx := context.Background()
		if tc.canceled {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
		}
		f := newCacheTrimFixture(t, "", map[string]cliReply{librarySeedStateVerb: tc.reply})
		state, got, err := f.d.libraryJobRead(ctx, "/kubeconfig", cacheTrimNamespace, cachevol.DefaultLibraryJobName)
		if tc.wantErr == "" {
			if err != nil || state != tc.want || got != tc.key {
				t.Errorf("%s: libraryJobRead = %v, %q, %v; want %v, %q, nil", tc.name, state, got, err, tc.want, tc.key)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), cachevol.DefaultLibraryJobName) ||
			strings.Contains(err.Error(), "the rest") || state != 0 || got != "" {
			t.Errorf("%s: libraryJobRead = %v, %q, %v; want no state or key and an error naming the Job and %q", tc.name, state, got, err, tc.wantErr)
		}
	}
}
