package git

import (
	"slices"
	"testing"
)

// TestGCPartialClone drives GC over a partial clone and the repositories
// around it. A blob:none clone is gc'd with repack.writeBitmaps=false, because
// a reachability bitmap would cover blobs the clone does not hold; an ordinary
// repository keeps gc --quiet, and a config that cannot be read is an error
// with no gc at all, never a gc with flags for a clone it may not be
// (gt-4rdv2g).
func TestGCPartialClone(t *testing.T) {
	t.Parallel()
	const (
		configGetPromisor = `config --get-regexp ^remote\..*\.promisor$`
		plainGC           = "gc --quiet"
		partialGC         = "-c repack.writeBitmaps=false gc --quiet"
	)
	for _, tt := range []struct {
		name      string
		config    reply
		wantErr   bool
		wantCalls []string
	}{
		{name: "promisor remote", config: ok("remote.origin.promisor true\n"), wantCalls: []string{configGetPromisor, partialGC}},
		{name: "a later remote is the promisor", config: ok("remote.origin.promisor false\nremote.upstream.promisor true\n"), wantCalls: []string{configGetPromisor, partialGC}},
		{name: "promisor false", config: ok("remote.origin.promisor false\n"), wantCalls: []string{configGetPromisor, plainGC}},
		{name: "no promisor setting", config: fail(1, ""), wantCalls: []string{configGetPromisor, plainGC}},
		{name: "empty promisor value", config: ok("remote.origin.promisor\n"), wantCalls: []string{configGetPromisor, plainGC}},
		{name: "unreadable config", config: fail(128, "fatal: bad config line 1 in file config"), wantErr: true, wantCalls: []string{configGetPromisor}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{
				configGetPromisor: tt.config,
				plainGC:           ok(""),
				partialGC:         ok(""),
			})
			g := newTestGit(t, s)

			if err := g.GC(); (err != nil) != tt.wantErr {
				t.Fatalf("GC error = %v, want error %v", err, tt.wantErr)
			}
			if got := s.sent(); !slices.Equal(got, tt.wantCalls) {
				t.Fatalf("git calls = %q, want %q", got, tt.wantCalls)
			}
			s.noUnscripted(t)
		})
	}
}
