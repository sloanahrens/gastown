package mactests

import (
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	t.Parallel()
	const good = "# Mac test list\n\nrun internal/b TestTwo\nheld internal/a TestOne waits on lock file\nrun internal/b TestOne\nrun internal/a TestAlpha\n"
	for _, tc := range []struct {
		name    string
		list    string
		want    []Package
		wantErr string
	}{
		{
			name: "good list is grouped and sorted",
			list: good,
			want: []Package{
				{Dir: "internal/a", Entries: []Entry{{Name: "TestAlpha"}, {Name: "TestOne", Held: "waits on lock file"}}},
				{Dir: "internal/b", Entries: []Entry{{Name: "TestOne"}, {Name: "TestTwo"}}},
			},
		},
		{name: "unknown verb", list: "\n# note\nskip internal/a TestOne\n", wantErr: "line 3"},
		{name: "run missing test name", list: "run internal/a\n", wantErr: "line 1"},
		{name: "run extra field", list: "run internal/a TestOne extra\n", wantErr: "line 1"},
		{name: "held without reason", list: "held internal/a TestOne\n", wantErr: "line 1"},
		{name: "duplicate entry", list: "run internal/a TestOne\nheld internal/a TestOne slow\n", wantErr: "line 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse(tc.list)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Parse() error = %v, want error containing %q", err, tc.wantErr)
				}
				if got != nil {
					t.Errorf("Parse() = %+v on error, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Parse() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
