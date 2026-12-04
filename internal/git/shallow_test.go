package git

import "testing"

// IsShallow reads rev-parse --is-shallow-repository: "true" and "false" are
// the answer; any other output and any failed run are errors, never a quiet
// "not shallow".
func TestIsShallow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		answer  reply
		want    bool
		wantErr bool
	}{
		{name: "shallow", answer: ok("true\n"), want: true},
		{name: "full", answer: ok("false\n"), want: false},
		{name: "repository unreadable", answer: fail(128, "fatal: not a git repository"), wantErr: true},
		{name: "answer is neither true nor false", answer: ok("maybe\n"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{
				"rev-parse --is-shallow-repository": tt.answer,
			})
			g := &Git{workDir: t.TempDir(), exec: s.run}

			got, err := g.IsShallow()
			if (err != nil) != tt.wantErr {
				t.Fatalf("IsShallow error = %v, want an error: %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("IsShallow = %v, want %v", got, tt.want)
			}
		})
	}
}
