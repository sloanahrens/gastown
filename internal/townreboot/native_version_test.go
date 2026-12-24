package townreboot

import "testing"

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
