package cmd

import (
	"bytes"
	"slices"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// planKeepCronJobDoc is a CronJob whose pod template sits in spec.jobTemplate, with the polecat annotation when polecat is set.
func planKeepCronJobDoc(initImage, polecat string) map[string]any {
	template := map[string]any{"spec": map[string]any{
		"initContainers": []any{map[string]any{"name": "trackerbackup-copy", "image": initImage}},
	}}
	if polecat != "" {
		template["metadata"] = map[string]any{"annotations": map[string]any{k8sdaemon.PolecatImageAnnotation: polecat}}
	}
	return map[string]any{"kind": "CronJob", "metadata": map[string]any{"namespace": "gastown", "name": "tracker-backup"},
		"spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{"template": template}}}}
}

// TestPlanKeepLiveImagesCronJob keeps a CronJob's live images inside its spec.jobTemplate.
func TestPlanKeepLiveImagesCronJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rendered map[string]any
		live     map[string]any
		absent   bool
		want     []string // nil: the input comes back with no line
		kept     string   // in the returned body when a line is expected
		dropped  string   // not in the returned body when a line is expected
		err      bool
	}{
		{name: "differs", rendered: planKeepCronJobDoc("trackerbackup-copy:rendered", ""), live: planKeepCronJobDoc("trackerbackup-copy:live", ""), want: []string{"kept the live image: CronJob gastown/tracker-backup initContainers/trackerbackup-copy trackerbackup-copy:live"}, kept: "trackerbackup-copy:live", dropped: "trackerbackup-copy:rendered"},
		{name: "identical", rendered: planKeepCronJobDoc("trackerbackup-copy:rendered", ""), live: planKeepCronJobDoc("trackerbackup-copy:rendered", "")},
		{name: "absent", rendered: planKeepCronJobDoc("trackerbackup-copy:rendered", ""), absent: true},
		{name: "no jobTemplate", rendered: planKeepCronJobDoc("trackerbackup-copy:rendered", ""), live: map[string]any{"kind": "CronJob", "spec": map[string]any{}}, err: true},
		{name: "polecat annotation differs", rendered: planKeepCronJobDoc("trackerbackup-copy:same", "polecat:rendered"), live: planKeepCronJobDoc("trackerbackup-copy:same", "polecat:live"), want: []string{"kept the live image: CronJob gastown/tracker-backup gastown.dev/polecat-image polecat:live"}, kept: "polecat:live", dropped: "polecat:rendered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := planKeepYAML(t, tc.rendered)
			got, lines, err := planKeepLiveImages(body, tc.live, tc.absent)
			if (err != nil) != tc.err || !slices.Equal(lines, tc.want) {
				t.Fatalf("planKeepLiveImages() = %v, %v, want lines %v and an error %v", lines, err, tc.want, tc.err)
			}
			if tc.want == nil && !tc.err && !bytes.Equal(got, body) {
				t.Fatal("planKeepLiveImages() changed the body with no line")
			}
			if tc.want != nil && (!bytes.Contains(got, []byte(tc.kept)) || bytes.Contains(got, []byte(tc.dropped))) {
				t.Fatalf("the plan's bytes did not take the live value %q and drop the rendered %q", tc.kept, tc.dropped)
			}
		})
	}
}
