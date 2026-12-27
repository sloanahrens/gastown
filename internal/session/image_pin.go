package session

import (
	"context"
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// newOpenShellBackend is the openshell backend a daemon pod builds: it pins
// the polecat image to the annotation the pod projects into PodPolecatImageFile.
func newOpenShellBackend(townRoot string, p Profile) (Backend, error) {
	return newOpenShellBackendAt(townRoot, p, imagevalues.PodPolecatImageFile)
}

// pinImageRef wraps next so a pulling gateway creates the polecat sandbox by
// the digest recorded in path. A ref that Pinned leaves unchanged (a digest
// ref, another image) needs no file, and neither does a ref when pull is
// false. A file that cannot be read or cannot pin the ref refuses and next is
// not called.
func pinImageRef(path string, next func(ctx context.Context, image string, pull bool) (resolvedImage, error)) func(ctx context.Context, image string, pull bool) (resolvedImage, error) {
	return func(ctx context.Context, image string, pull bool) (resolvedImage, error) {
		if !pull {
			return next(ctx, image, false)
		}
		if unchanged, err := imagevalues.Pinned("", image); err == nil && unchanged == image {
			return next(ctx, image, true)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return resolvedImage{}, fmt.Errorf("the polecat image pin file %s cannot be read: %w; roll the daemon (gt update), which writes the pod's polecat image annotation", path, err)
		}
		pinned, err := imagevalues.Pinned(string(data), image)
		if err != nil {
			return resolvedImage{}, fmt.Errorf("the polecat image pin file %s cannot pin %s: %w; roll the daemon (gt update), which writes the pod's polecat image annotation", path, image, err)
		}
		return next(ctx, pinned, true)
	}
}
