package cachevol

import (
	"reflect"
	"strings"
	"testing"
)

// libraryInput is an input that builds: the tests vary one field at a time.
func libraryInput() LibraryJobInput {
	return LibraryJobInput{
		Namespace: "gt",
		Image:     "gastown-polecat:dev",
		ClaimName: "gt-cache",
		Proxy:     "http://forgejo:3000/go",
		Modules:   []string{"gt.local/devops", "gt.local/gastown/sdk"},
	}
}

// TestBuildLibraryJobValid pins the valid row: one container runs seed-libs against the writable claim,
// with the proxy and each module as arguments, no retry, and the deadline.
func TestBuildLibraryJobValid(t *testing.T) {
	t.Parallel()
	job, err := BuildLibraryJob(libraryInput())
	if err != nil {
		t.Fatalf("BuildLibraryJob: %v", err)
	}
	pod := job.Spec.Template.Spec
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 {
		t.Fatalf("containers = %d and init = %d, want the one container", len(pod.Containers), len(pod.InitContainers))
	}
	c := pod.Containers[0]
	wantArgs := []string{"--root", SeedCacheRoot, "--proxy", "http://forgejo:3000/go", "--module", "gt.local/devops", "--module", "gt.local/gastown/sdk"}
	if !reflect.DeepEqual(c.Command, []string{HelperPath, "seed-libs"}) || !reflect.DeepEqual(c.Args, wantArgs) {
		t.Errorf("command = %v and args = %v, want seed-libs with %v", c.Command, c.Args, wantArgs)
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].PersistentVolumeClaim == nil || pod.Volumes[0].PersistentVolumeClaim.ClaimName != "gt-cache" || pod.Volumes[0].PersistentVolumeClaim.ReadOnly {
		t.Errorf("volumes = %+v, want the gt-cache claim writable", pod.Volumes)
	}
	if want := []VolumeMount{{Name: "cache", MountPath: SeedCacheRoot}}; !reflect.DeepEqual(c.VolumeMounts, want) {
		t.Errorf("mounts = %+v, want %+v", c.VolumeMounts, want)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit = %v, want 0", job.Spec.BackoffLimit)
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 900 {
		t.Errorf("activeDeadlineSeconds = %v, want 900", job.Spec.ActiveDeadlineSeconds)
	}
}

// TestBuildLibraryJobRefusesEachField has one row per refusal, each changing only the field it names.
func TestBuildLibraryJobRefusesEachField(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(*LibraryJobInput)
		want string
	}{
		{"a name that is not a label", func(in *LibraryJobInput) { in.Name = "gt-cache-libs/1" }, "the library Job name"},
		{"a namespace that is not a label", func(in *LibraryJobInput) { in.Namespace = "gt cache" }, "the library Job namespace"},
		{"no image", func(in *LibraryJobInput) { in.Image = "" }, "the library Job image"},
		{"a claim that is not a label", func(in *LibraryJobInput) { in.ClaimName = "gt_cache" }, "the library Job claim"},
		{"no proxy", func(in *LibraryJobInput) { in.Proxy = "" }, "the library Job proxy is empty"},
		{"a proxy that is not http", func(in *LibraryJobInput) { in.Proxy = "ftp://forgejo/go" }, "the library Job proxy is not an http or https URL"},
		{"a proxy with a user", func(in *LibraryJobInput) { in.Proxy = "http://fill@forgejo:3000/go" }, "the library Job proxy carries a user or password"},
		{"a proxy with a password", func(in *LibraryJobInput) { in.Proxy = "http://:hunter2@forgejo:3000/go" }, "the library Job proxy carries a user or password"},
		{"no modules", func(in *LibraryJobInput) { in.Modules = nil }, "the library Job names no module"},
		{"a module outside gt.local", func(in *LibraryJobInput) { in.Modules = []string{"github.com/x/y"} }, `the library Job module "github.com/x/y"`},
		{"a module with whitespace", func(in *LibraryJobInput) { in.Modules = []string{"gt.local/devops x"} }, `the library Job module "gt.local/devops x"`},
		{"a module with @", func(in *LibraryJobInput) { in.Modules = []string{"gt.local/devops@v1.2.0"} }, `the library Job module "gt.local/devops@v1.2.0"`},
		{"a module that climbs out of gt.local", func(in *LibraryJobInput) { in.Modules = []string{"gt.local/../x"} }, `the library Job module "gt.local/../x"`},
		{"a module with a doubled slash", func(in *LibraryJobInput) { in.Modules = []string{"gt.local//x"} }, `the library Job module "gt.local//x"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := libraryInput()
			tc.edit(&in)
			_, err := BuildLibraryJob(in)
			if err == nil {
				t.Fatalf("BuildLibraryJob builds, want a refusal naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("BuildLibraryJob refused with %q, want it to name %q", err, tc.want)
			}
		})
	}
}
