package cmd

import (
	"bytes"
	"slices"
	"testing"
)

// planKeepCronJobDoc is a CronJob whose pod template sits in spec.jobTemplate.
func planKeepCronJobDoc(initImage string) map[string]any {
	template := map[string]any{"spec": map[string]any{
		"initContainers": []any{map[string]any{"name": "trackerbackup-copy", "image": initImage}},
	}}
	return map[string]any{"kind": "CronJob", "metadata": map[string]any{"namespace": "gastown", "name": "tracker-backup"},
		"spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{"template": template}}}}
}

// TestPlanKeepLiveImagesCronJob keeps a CronJob's live images inside its spec.jobTemplate.
func TestPlanKeepLiveImagesCronJob(t *testing.T) {
	t.Parallel()
	rendered := planKeepYAML(t, planKeepCronJobDoc("trackerbackup-copy:rendered"))
	for _, tc := range []struct {
		name   string
		live   map[string]any
		absent bool
		want   []string // nil: the input comes back with no line
		err    bool
	}{
		{name: "differs", live: planKeepCronJobDoc("trackerbackup-copy:live"), want: []string{"kept the live image: CronJob gastown/tracker-backup initContainers/trackerbackup-copy trackerbackup-copy:live"}},
		{name: "identical", live: planKeepCronJobDoc("trackerbackup-copy:rendered")},
		{name: "absent", absent: true},
		{name: "no jobTemplate", live: map[string]any{"kind": "CronJob", "spec": map[string]any{}}, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, lines, err := planKeepLiveImages(rendered, tc.live, tc.absent)
			if (err != nil) != tc.err || !slices.Equal(lines, tc.want) {
				t.Fatalf("planKeepLiveImages() = %v, %v, want lines %v and an error %v", lines, err, tc.want, tc.err)
			}
			if tc.want == nil && !tc.err && !bytes.Equal(got, rendered) {
				t.Fatal("planKeepLiveImages() changed the body with no line")
			}
			if tc.want != nil && (bytes.Contains(got, []byte("trackerbackup-copy:rendered")) || !bytes.Contains(got, []byte("trackerbackup-copy:live"))) {
				t.Fatal("the plan's bytes did not take the live CronJob init container image")
			}
		})
	}
}
