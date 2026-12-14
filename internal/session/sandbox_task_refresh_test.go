package session

import (
	"context"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

const taskBoxesTwo = "## Acceptance\n\n- [ ] one\n- [ ] two\n"
const taskBoxesOne = "## Acceptance\n\n- [ ] one\n"
const taskTickOnly = "## Acceptance\n\n- [x] one\n- [ ] two\n"

type taskRefreshWrite struct{ path, body, mode, script string }
type taskRefreshCase struct {
	name, old, result, text      string
	failRead, failWrite          string
	noRecord, badRecord, wantErr bool
	want                         SandboxTaskRefreshResult
	wantWrites                   []string
}

func taskRefreshRunner(fake *sandbox.Fake, old, result, failRead, failWrite string, writes *[]taskRefreshWrite) sandbox.Runner {
	return func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		out, errOut, err := fake.Runner()(ctx, argv, stdin, env)
		if err != nil {
			return out, errOut, err
		}
		path := argv[len(argv)-1]
		if stdin != nil {
			*writes = append(*writes, taskRefreshWrite{path, string(stdin), argv[len(argv)-2], argv[len(argv)-4]})
		}
		if (stdin != nil && path == failWrite) || (stdin == nil && path == failRead) {
			return nil, nil, context.Canceled
		}
		if stdin != nil {
			return nil, nil, nil
		}
		if path == sandboxTaskPath {
			return []byte(old), nil, nil
		}
		return []byte(result), nil, nil
	}
}

// TestSandboxTaskRefreshIsWired: the exported hook is the openshell implementation,
// and a session with no sandbox record gets nothing written and no error from it.
func TestSandboxTaskRefreshIsWired(t *testing.T) {
	t.Parallel()
	if SandboxTaskRefresher == nil {
		t.Fatal("SandboxTaskRefresher is nil, want the openshell implementation")
	}
	got, err := SandboxTaskRefresher(context.Background(), t.TempDir(), openshellTestSession, taskBoxesOne)
	if err != nil || got != SandboxTaskRefreshNothing {
		t.Errorf("SandboxTaskRefresher with no record = (%v, %v), want (nothing, no error)", got, err)
	}
}

func TestSandboxTaskRefresh(t *testing.T) {
	t.Parallel()
	tests := []taskRefreshCase{
		{name: "box removed clears result boxes", old: taskBoxesTwo, result: "present\n" + `{"bead_id":"gt-1","status":"done","title":"x","ticked_boxes":[1],"acceptance":"- [x] two"}`, text: taskBoxesOne, want: SandboxTaskRefreshBoxesChanged, wantWrites: []string{sandboxResultPath + " 0644 " + sandboxWriteFile + ` {"bead_id":"gt-1","status":"done","title":"x"}`, sandboxTaskPath + " 0444 " + sandboxWriteFile + " " + taskBoxesOne}},
		{name: "description and tick marks only keep result", old: taskBoxesTwo, result: "present\n{}", text: "new description\n\n" + taskTickOnly, want: SandboxTaskRefreshWritten, wantWrites: []string{sandboxTaskPath + " 0444 " + sandboxWriteFile + " new description\n\n" + taskTickOnly}},
		{name: "no sandbox record", text: taskBoxesOne, noRecord: true, want: SandboxTaskRefreshNothing},
		{name: "empty task text", want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "failed result write leaves TASK unwritten", old: taskBoxesTwo, result: "present\n{\"ticked_boxes\":[0]}", text: taskBoxesOne, failWrite: sandboxResultPath, want: SandboxTaskRefreshNothing, wantErr: true, wantWrites: []string{sandboxResultPath + " 0644 " + sandboxWriteFile + " {}"}},
		{name: "failed TASK write", old: taskBoxesTwo, result: "absent\n", text: taskBoxesOne, failWrite: sandboxTaskPath, want: SandboxTaskRefreshNothing, wantErr: true, wantWrites: []string{sandboxTaskPath + " 0444 " + sandboxWriteFile + " " + taskBoxesOne}},
		{name: "malformed old TASK", old: "## Acceptance\n\n- not a box\n", text: taskBoxesOne, want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "TASK read fails", old: taskBoxesTwo, text: taskBoxesOne, failRead: sandboxTaskPath, want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "result read fails", old: taskBoxesTwo, result: "present\n{}", text: taskBoxesOne, failRead: sandboxResultPath, want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "result is not an object", old: taskBoxesTwo, result: "present\nnull", text: taskBoxesOne, want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "result read unrecognized", old: taskBoxesTwo, result: "what\n", text: taskBoxesOne, want: SandboxTaskRefreshNothing, wantErr: true},
		{name: "unreadable record", old: taskBoxesTwo, text: taskBoxesOne, badRecord: true, want: SandboxTaskRefreshNothing, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &sandbox.Fake{}
			b, _ := opsBackend(t, fake, nil)
			if tt.badRecord {
				writeOpenshellFile(t, sandboxRecordPath(b.townRoot, openshellTestSession), "{")
			} else if !tt.noRecord {
				writeOpsRecord(t, b)
			}
			var writes []taskRefreshWrite
			b.cli.Run = taskRefreshRunner(fake, tt.old, tt.result, tt.failRead, tt.failWrite, &writes)
			got, err := refreshSandboxTaskWith(context.Background(), b.townRoot, openshellTestSession, tt.text, func(string, SandboxRecord) *openshellBackend { return b })
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("refresh = (%v, %v), want (%v, error %v)", got, err, tt.want, tt.wantErr)
			}
			if (tt.noRecord || tt.text == "") && len(fake.Calls()) != 0 {
				t.Errorf("openshell calls = %v, want none", fake.Calls())
			}
			var gotWrites []string
			for _, w := range writes {
				gotWrites = append(gotWrites, w.path+" "+w.mode+" "+w.script+" "+w.body)
			}
			if !slices.Equal(gotWrites, tt.wantWrites) {
				t.Errorf("writes = %q, want %q", gotWrites, tt.wantWrites)
			}
			for _, c := range fake.Calls() {
				if tt.want == SandboxTaskRefreshWritten && c[len(c)-1] == sandboxResultPath {
					t.Errorf("unchanged boxes touched result.json: %v", c)
				}
			}
		})
	}
}
