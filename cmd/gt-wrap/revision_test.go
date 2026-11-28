package main

import (
	"reflect"
	"runtime/debug"
	"testing"

	"github.com/steveyegge/gastown/internal/gtwrap"
)

// stampedBuild reports a build whose settings are the ones the case is about.
func stampedBuild(settings ...debug.BuildSetting) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Settings: settings}, true
	}
}

// TestWrapperRevision: the wrapper names the commit it was built from, and an
// unstamped or malformed build is still named.
func TestWrapperRevision(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	kube := kubeConfig{Context: "control", Namespace: "gt", Deployment: "daemon", Container: "daemon"}
	stamped := stampedBuild(debug.BuildSetting{Key: "vcs.revision", Value: commit})
	t.Run("a stamped build gives its revision", func(t *testing.T) {
		t.Parallel()
		if got := buildRevision(stamped); got != commit {
			t.Fatalf("buildRevision = %q, want %q", got, commit)
		}
	})
	t.Run("the target carries a stamped build's revision", func(t *testing.T) {
		t.Parallel()
		if got := kubectlTarget("/town", kube, "gt", stamped).Revision; got != commit {
			t.Fatalf("target revision = %q, want %q", got, commit)
		}
	})
	unknown := []struct {
		name string
		read func() (*debug.BuildInfo, bool)
	}{
		{name: "no build info", read: func() (*debug.BuildInfo, bool) { return nil, false }},
		{name: "nil build info reported present", read: func() (*debug.BuildInfo, bool) { return nil, true }},
		{name: "no vcs.revision", read: stampedBuild(debug.BuildSetting{Key: "vcs.time", Value: commit})},
		{name: "a short revision", read: stampedBuild(debug.BuildSetting{Key: "vcs.revision", Value: commit[:9]})},
		{name: "a revision that is not hex", read: stampedBuild(debug.BuildSetting{Key: "vcs.revision", Value: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"})},
	}
	for _, tc := range unknown {
		t.Run(tc.name+" gives unknown", func(t *testing.T) {
			t.Parallel()
			if got := buildRevision(tc.read); got != unknownRevision {
				t.Fatalf("buildRevision = %q, want %q", got, unknownRevision)
			}
			if got := kubectlTarget("/town", kube, "gt", tc.read).Revision; got != unknownRevision {
				t.Fatalf("target revision = %q, want %q", got, unknownRevision)
			}
		})
	}
	t.Run("the surface builds the target from the reader it holds", func(t *testing.T) {
		t.Parallel()
		built := surfaceReading(stamped).newKubectl("/town", kube, "gt")
		target, ok := built.(gtwrap.Kubectl)
		if !ok {
			t.Fatalf("the kubernetes target is %T, want gtwrap.Kubectl", built)
		}
		if target.Revision != commit {
			t.Fatalf("target revision = %q, want the stamped build's %q", target.Revision, commit)
		}
	})
	t.Run("osSurface holds debug.ReadBuildInfo", func(t *testing.T) {
		t.Parallel()
		got := reflect.ValueOf(osSurface().readBuildInfo).Pointer()
		if want := reflect.ValueOf(debug.ReadBuildInfo).Pointer(); got != want {
			t.Fatalf("osSurface's readBuildInfo is %#x, want debug.ReadBuildInfo at %#x", got, want)
		}
	})
}
