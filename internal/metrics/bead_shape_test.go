package metrics

import "testing"

func TestTextShape(t *testing.T) {
	t.Parallel()
	// "### Notes" sits inside Acceptance and must not end it; "## Out of scope"
	// ends it, so the box and bullet under it count zero.
	full := "## Acceptance\n- [ ] test\n### Notes\n- [x] two\n## Constraints\n" +
		"- three\n- internal/metrics/bead_shape.go\n## Out of scope\n- [ ] five\n- four"
	cases := []struct {
		name string
		text string
		want beadTextShape
	}{
		{name: "empty text"},
		{
			name: "no headings",
			text: "no headings here\n- [ ] box\n- internal/metrics/x.go\nrun a test.",
			want: beadTextShape{Characters: 62, FilePaths: 1, PackagePaths: 1, TestMentions: 1},
		},
		{
			name: "bare tokens",
			text: "bead_shape.go internal/metrics",
			want: beadTextShape{Characters: 30, PackagePaths: 1},
		},
		{
			name: "characters are runes",
			text: "é",
			want: beadTextShape{Characters: 1},
		},
		{
			name: "full bead text",
			text: full,
			want: beadTextShape{AcceptanceCheckboxes: 2, ConstraintBullets: 2,
				Characters: 134, FilePaths: 1, PackagePaths: 1, TestMentions: 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := textShape(tc.text); got != tc.want {
				t.Errorf("textShape(%q) = %+v, want %+v", tc.text, got, tc.want)
			}
		})
	}
}
