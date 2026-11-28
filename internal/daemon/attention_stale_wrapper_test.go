package daemon

import (
	"context"
	"errors"
	"io/fs"
	"testing"
)

// TestStaleWrapperCollect pins how the collector turns the revision file and
// the town's repository into one item: an absent or empty file is the
// unrecorded item, a behind revision its item, a current one none, and a read
// or judge failure is returned with no item so the tick keeps an earlier one
// (gt-2gh3jz).
func TestStaleWrapperCollect(t *testing.T) {
	t.Parallel()
	const rev = "0123456789abcdef0123456789abcdef01234567"
	const own = "fedcba9876543210fedcba9876543210fedcba98"
	const behindKey = "stale-wrapper:0123456789ab"
	readErr := errors.New("reading the wrapper revision: permission denied")
	judgeErr := errors.New("git cat-file: transient failure")
	revText := func(context.Context) ([]byte, error) { return []byte(rev + "\n"), nil }

	tests := []struct {
		name     string
		read     func(context.Context) ([]byte, error)
		history  *wrapperHistoryFake
		wantErr  error
		wantKey  string // "" wants no item
		wantCall int    // HasObject calls
	}{
		{
			name:    "an absent file is the unrecorded item",
			read:    func(context.Context) ([]byte, error) { return nil, fs.ErrNotExist },
			history: &wrapperHistoryFake{},
			wantKey: "stale-wrapper:unrecorded",
		},
		{
			name:    "an empty file is the unrecorded item",
			read:    func(context.Context) ([]byte, error) { return nil, nil },
			history: &wrapperHistoryFake{},
			wantKey: "stale-wrapper:unrecorded",
		},
		{
			name:     "a behind revision raises its item",
			read:     revText,
			history:  &wrapperHistoryFake{held: true, behind: 2},
			wantKey:  behindKey,
			wantCall: 1,
		},
		{
			name:     "a current revision raises none",
			read:     revText,
			history:  &wrapperHistoryFake{held: true},
			wantCall: 1,
		},
		{
			name:    "a read error is returned with no item",
			read:    func(context.Context) ([]byte, error) { return nil, readErr },
			history: &wrapperHistoryFake{},
			wantErr: readErr,
		},
		{
			name:     "a judge error is returned with no item",
			read:     revText,
			history:  &wrapperHistoryFake{err: judgeErr},
			wantErr:  judgeErr,
			wantCall: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := &staleWrapperCollector{read: tt.read, history: tt.history, own: own}
			items, err := c.collect(t.Context())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("collect error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil && items != nil {
				t.Fatalf("items = %+v, want none with an error", items)
			}
			if tt.wantKey == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
			} else if len(items) != 1 || items[0].Key != tt.wantKey {
				t.Fatalf("items = %+v, want one %q item", items, tt.wantKey)
			}
			if tt.history.calls != tt.wantCall {
				t.Errorf("HasObject calls = %d, want %d", tt.history.calls, tt.wantCall)
			}
		})
	}
}
