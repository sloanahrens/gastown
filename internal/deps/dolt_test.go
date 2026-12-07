package deps

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseDoltVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		expected string
	}{
		{"dolt version 1.82.4", "1.82.4"},
		{"dolt version 1.82.4\n", "1.82.4"},
		{"dolt version 1.84.0", "1.84.0"},
		{"dolt version 2.0.3", "2.0.3"},
		{"dolt version 2.0.7", "2.0.7"},
		{"dolt version 1.84.0\nWarning: you are on an old version of Dolt. The newest version is 2.0.3.", "1.84.0"},
		{"dolt version 1.0.0", "1.0.0"},
		{"dolt version 10.20.30", "10.20.30"},
		{"some other output", ""},
		{"", ""},
	}

	for _, tt := range tests {
		result := parseDoltVersion(tt.input)
		if result != tt.expected {
			t.Errorf("parseDoltVersion(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

func TestDoltStatusFromOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		output      string
		err         error
		wantStatus  DoltStatus
		wantVersion string
		wantDetail  string
	}{
		{"exec error with output", "permission denied\n", errors.New("exit status 1"), DoltExecFailed, "", "at /x/dolt: permission denied"},
		{"exec error without output", "", errors.New("exit status 2"), DoltExecFailed, "", "at /x/dolt: exit status 2"},
		{"unparseable", "  garbage\n", nil, DoltUnknown, "", "garbage"},
		{"too old", "dolt version " + belowVersion(MinDoltVersion), nil, DoltTooOld, belowVersion(MinDoltVersion), ""},
		{"at minimum", "dolt version " + MinDoltVersion + "\n", nil, DoltOK, MinDoltVersion, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			status, version, detail := doltStatusFromOutput("/x/dolt", []byte(tt.output), tt.err)
			if status != tt.wantStatus || version != tt.wantVersion || detail != tt.wantDetail {
				t.Errorf("doltStatusFromOutput(%q, %v) = %d, %q, %q; want %d, %q, %q", tt.output, tt.err, status, version, detail, tt.wantStatus, tt.wantVersion, tt.wantDetail)
			}
		})
	}
}

func TestCheckDoltVersionBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		run := func(ctx context.Context, path string) ([]byte, error) {
			start := time.Now()
			select {
			case <-ctx.Done():
			case <-t.Context().Done():
			}
			if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("runner's context ended with %v, want context.DeadlineExceeded", err)
			}
			if ended := time.Since(start); ended != 10*time.Second {
				t.Errorf("runner's context ended after %v of fake time, want 10s", ended)
			}
			return nil, ctx.Err()
		}
		status, _, detail := checkDoltVersion(context.Background(), "/x/dolt", run, &bytes.Buffer{})
		if status != DoltExecFailed || detail != "at /x/dolt: context deadline exceeded" {
			t.Errorf("checkDoltVersion = %d, %q; want %d, %q", status, detail, DoltExecFailed, "at /x/dolt: context deadline exceeded")
		}
	})
}

// TestCheckDoltVersionDeadlineAnswer: a deadline-ended run answers with one notice line; every other failed run is silent.
func TestCheckDoltVersionDeadlineAnswer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, output, wantVersion string
		runErr                    error
		wantStatus                DoltStatus
	}{
		{"at minimum", "dolt version " + MinDoltVersion + "\n", MinDoltVersion, nil, DoltOK},
		{"below minimum", "dolt version " + belowVersion(MinDoltVersion) + "\n", belowVersion(MinDoltVersion), nil, DoltTooOld},
		{"no output", "", "", nil, DoltExecFailed},
		{"version line with no newline", "dolt version 2.3.2", "", nil, DoltExecFailed},
		{"failure before the deadline", "permission denied\n", "", errors.New("exit status 1"), DoltExecFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := func(ctx context.Context, path string) ([]byte, error) {
					if tt.runErr != nil {
						return []byte(tt.output), tt.runErr
					}
					select {
					case <-ctx.Done():
					case <-t.Context().Done():
					}
					return []byte(tt.output), ctx.Err()
				}
				var notice bytes.Buffer
				status, version, _ := checkDoltVersion(context.Background(), "/x/dolt", run, &notice)
				want := "dolt version answered " + tt.wantVersion + " but had not exited after 10s; using that answer\n"
				if status != tt.wantStatus || version != tt.wantVersion || (tt.wantVersion == "" && notice.Len() != 0) || (tt.wantVersion != "" && notice.String() != want) {
					t.Errorf("checkDoltVersion = %d, %q, notice %q; want %d, %q, notice %q", status, version, notice.String(), tt.wantStatus, tt.wantVersion, want)
				}
			})
		})
	}
}

func TestMinDoltVersionBoundary(t *testing.T) {
	t.Parallel()
	if CompareVersions("2.0.6", MinDoltVersion) >= 0 {
		t.Fatalf("2.0.6 should be below MinDoltVersion %s", MinDoltVersion)
	}
	if CompareVersions("2.0.7", MinDoltVersion) != 0 {
		t.Fatalf("2.0.7 should equal MinDoltVersion %s", MinDoltVersion)
	}
	if CompareVersions("2.0.8", MinDoltVersion) <= 0 {
		t.Fatalf("2.0.8 should be above MinDoltVersion %s", MinDoltVersion)
	}
}
