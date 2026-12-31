package presubmit

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const callSrc = `package app

func Load() error {
	f, err := Open()
	if err != nil {
		return err
	}
	return f.Close()
}

func Size() int {
	return len(x)
}

func Empty() error {
	return nil
}

func Lit() {
	f := func() (int, error) {
		return 1, f.Close()
	}
	_ = f
}
`

// TestCallReturns lists the unjudged return-call sites and the refusal rows.
func TestCallReturns(t *testing.T) {
	t.Parallel()
	errRead := errors.New("read failed")
	tests := []struct {
		name     string
		diff     string
		cover    string
		srcs     map[string]string
		nested   func(string) bool
		excluded func(string) bool
		want     []CallSite
		wantErr  bool
	}{
		{
			name:  "a driven return of a call is a site",
			diff:  addDiff(appPath, 8, "\treturn f.Close()"),
			cover: coverOf(appCoverPath + ":8.2,8.18 1 1"),
			srcs:  map[string]string{appPath: callSrc},
			want:  []CallSite{{Path: appPath, Line: 8, Text: "return f.Close()", Driven: true}},
		},
		{
			name:  "an undriven return of a call is a site",
			diff:  addDiff(appPath, 8, "\treturn f.Close()"),
			cover: coverOf(appCoverPath + ":8.2,8.18 1 0"),
			srcs:  map[string]string{appPath: callSrc},
			want:  []CallSite{{Path: appPath, Line: 8, Text: "return f.Close()", Driven: false}},
		},
		{
			name:  "a function literal returning (int, error) is a site",
			diff:  addDiff(appPath, 21, "\t\treturn 1, f.Close()"),
			cover: coverOf(appCoverPath + ":21.3,21.23 1 0"),
			srcs:  map[string]string{appPath: callSrc},
			want:  []CallSite{{Path: appPath, Line: 21, Text: "return 1, f.Close()", Driven: false}},
		},
		{
			name:  "a function whose last result is not error has no site",
			diff:  addDiff(appPath, 12, "\treturn len(x)"),
			cover: coverOf(appCoverPath + ":12.2,12.15 1 0"),
			srcs:  map[string]string{appPath: callSrc},
		},
		{
			name:  "an error return errorReturn judges has no site",
			diff:  addDiff(appPath, 6, "\t\treturn err"),
			cover: coverOf(appCoverPath + ":6.3,6.13 1 0"),
			srcs:  map[string]string{appPath: callSrc},
		},
		{
			name:  "a returned non-call has no site",
			diff:  addDiff(appPath, 16, "\treturn nil"),
			cover: coverOf(appCoverPath + ":16.2,16.12 1 0"),
			srcs:  map[string]string{appPath: callSrc},
		},
		{
			name:  "a test file has no site",
			diff:  addDiff("internal/app/app_test.go", 8, "\treturn f.Close()"),
			cover: coverOf(testModule + "/internal/app/app_test.go:8.2,8.18 1 0"),
			srcs:  map[string]string{"internal/app/app_test.go": callSrc},
		},
		{
			name:   "a nested path has no site and is not read",
			diff:   addDiff("nested/x.go", 8, "\treturn f.Close()"),
			cover:  coverOf(testModule + "/nested/x.go:8.2,8.18 1 0"),
			nested: func(p string) bool { return strings.HasPrefix(p, "nested/") },
		},
		{
			name:     "an excluded path has no site and is not read",
			diff:     addDiff(appPath, 8, "\treturn f.Close()"),
			cover:    coverOf(appCoverPath + ":8.2,8.18 1 0"),
			excluded: func(p string) bool { return p == appPath },
		},
		{
			name:    "a read failure is an error",
			diff:    addDiff(appPath, 8, "\treturn f.Close()"),
			cover:   coverOf(appCoverPath + ":8.2,8.18 1 0"),
			wantErr: true,
		},
		{
			name:    "a source that does not parse is an error",
			diff:    addDiff(appPath, 8, "\treturn f.Close()"),
			cover:   coverOf(appCoverPath + ":8.2,8.18 1 0"),
			srcs:    map[string]string{appPath: "package app\nfunc {"},
			wantErr: true,
		},
		{
			name:    "a profile that does not parse is an error",
			diff:    addDiff(appPath, 8, "\treturn f.Close()"),
			cover:   "not a profile\n",
			srcs:    map[string]string{appPath: callSrc},
			wantErr: true,
		},
		{
			name:    "an unreadable diff is an error",
			diff:    "@@ nonsense @@\n",
			cover:   coverOf(),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			read := func(p string) ([]byte, error) {
				s, ok := tt.srcs[p]
				if !ok {
					return nil, fmt.Errorf("read %s: %w", p, errRead)
				}
				return []byte(s), nil
			}
			got, err := CallReturns(strings.NewReader(tt.diff), strings.NewReader(tt.cover), testModule, read, tt.nested, tt.excluded)
			if tt.wantErr {
				if err == nil {
					t.Fatal("CallReturns accepted input it cannot read")
				}
				return
			}
			if err != nil {
				t.Fatalf("CallReturns: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("sites = %#v, want %#v", got, tt.want)
			}
		})
	}
}
