package townreboot

import (
	"context"
	"errors"
	"testing"
)

func TestPodCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, line, want string
		ok               bool
	}{
		{"dev form", "gt version d4cb00d29 (dev: d4cb00d29)", "d4cb00d29", true},
		{"branch form", "gt version 1.2 (dev: main@abc1234)", "abc1234", true},
		{"trailing newline", "gt version 1.2 (dev: main@abc1234)\n", "abc1234", true},
		{"no parentheses", "gt version d4cb00d29", "", false},
		{"no colon inside", "gt version 1.2 (dev)", "", false},
		{"empty commit", "gt version 1.2 (dev: main@)", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := podCommit(tt.line); got != tt.want || ok != tt.ok {
				t.Errorf("podCommit(%q) = %q, %v; want %q, %v", tt.line, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestCommitsAgree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, native, pod string
		want              bool
	}{
		{"same", "d4cb00d29", "d4cb00d29", true},
		{"native longer", "d4cb00d29abc", "d4cb00d29", true},
		{"pod longer", "d4cb00d29", "d4cb00d29abc", true},
		{"differ", "1465e623", "d4cb00d29", false},
		{"empty native", "", "d4cb00d29", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := commitsAgree(tt.native, tt.pod); got != tt.want {
				t.Errorf("commitsAgree(%q, %q) = %v, want %v", tt.native, tt.pod, got, tt.want)
			}
		})
	}
}

func TestNativeVersionCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, native, out, detail string
		err                       error
		noRunner, ok              bool
	}{
		{"same", "d4cb00d29", "gt version 1.2 (dev: d4cb00d29)", "gt-native d4cb00d29 matches the pod's d4cb00d29", nil, false, true},
		{"nil runner", "d4cb00d29", "", "no runner configured", nil, true, false},
		{"exec error", "d4cb00d29", "", "exec gt version in the daemon pod: unreachable", errors.New("unreachable"), false, false},
		{"unparseable", "d4cb00d29", "gt version 1.2", "the daemon pod's gt version line names no commit", nil, false, false},
		{"differs", "1465e623", "gt version 1.2 (dev: d4cb00d29)", "gt-native 1465e623 differs from the daemon pod's d4cb00d29: rebuild gt-native when the pod is newer, or wait for the roll when gt-native is newer", nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := func(context.Context, string, ...string) ([]byte, error) { return []byte(tt.out), tt.err }
			if tt.noRunner {
				run = nil
			}
			row := RunAll(context.Background(), []Check{NativeVersionCheck(run, tt.native)})[0]
			if row.OK != tt.ok || row.Detail != tt.detail || (!row.OK && row.Fix != nativeRebuildFix) {
				t.Errorf("row %+v, want ok %v, detail %q, fix nativeRebuildFix", row, tt.ok, tt.detail)
			}
		})
	}
}
