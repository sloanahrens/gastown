package imagelog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/pincheck"
)

// Sizes: Size is the compressed bytes of the image's layer blobs, each digest
// once; NewBytes is the part whose layers no earlier image had; Layers are the
// digests in manifest order. The config blob is not counted.
type Sizes struct {
	Size, NewBytes int64
	Layers         []string
}

// Manifest media types, as pincheck reads them (its copies are unexported).
const (
	mediaTypeOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// manifestBody is the part of a manifest ImageSizes reads; a nil Size is no size.
type manifestBody struct {
	MediaType string `json:"mediaType"`
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS   string `json:"os"`
			Arch string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
	Layers []struct {
		Digest string `json:"digest"`
		Size   *int64 `json:"size"`
	} `json:"layers"`
}

// ImageSizes reads imageRef (host/repo@sha256:<64 hex>) from reg and sizes it
// against the layer digests of an earlier image; with none, NewBytes equals Size.
// An index is followed to its first linux/arm64 entry. A refusal returns no figures.
func ImageSizes(ctx context.Context, reg pincheck.Registry, imageRef string, earlier []string) (Sizes, error) {
	s, err := sizeImage(ctx, reg, imageRef, earlier)
	if err != nil {
		return Sizes{}, fmt.Errorf("imagelog: %s: %w", imageRef, err)
	}
	return s, nil
}

func sizeImage(ctx context.Context, reg pincheck.Registry, imageRef string, earlier []string) (Sizes, error) {
	if reg == nil {
		return Sizes{}, errors.New("no registry to ask")
	}
	if !imagevalues.ValidRef(imageRef) {
		return Sizes{}, fmt.Errorf("%q is not host/repo@sha256:<64 lowercase hex>", imageRef)
	}
	repo, digest, _ := strings.Cut(imageRef, "@")
	body, isIndex, err := readBody(ctx, reg, repo, digest)
	if err != nil {
		return Sizes{}, err
	}
	if isIndex {
		child, err := arm64Child(body)
		if err != nil {
			return Sizes{}, err
		}
		if !imagevalues.ValidDigest(child) {
			return Sizes{}, fmt.Errorf("the index names %q for linux/arm64, not sha256:<64 lowercase hex>", child)
		}
		body, isIndex, err = readBody(ctx, reg, repo, child)
		if err != nil {
			return Sizes{}, err
		}
		if isIndex {
			return Sizes{}, fmt.Errorf("the linux/arm64 manifest %s is an index, not an image", child)
		}
	}
	return sizesOf(body, earlier)
}

// readBody reads the manifest at ref and reports whether it is an index. A body
// that does not parse, or has a media type of neither kind, is an error: read as
// an image it would count no layers and report a false zero. OCI lets a body
// omit mediaType, so the type the registry answered with stands in for it, as
// pincheck classifies the same answer.
func readBody(ctx context.Context, reg pincheck.Registry, repo, ref string) (manifestBody, bool, error) {
	raw, returned, err := reg.Manifest(ctx, repo, ref)
	if err != nil {
		return manifestBody{}, false, fmt.Errorf("reading the manifest at %s: %w", ref, err)
	}
	var body manifestBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return manifestBody{}, false, fmt.Errorf("the manifest at %s does not parse: %w", ref, err)
	}
	mediaType := normalizedMediaType(body.MediaType, returned)
	switch mediaType {
	case mediaTypeOCIIndex, mediaTypeDockerList:
		return body, true, nil
	case mediaTypeOCIManifest, mediaTypeDockerManifest:
		return body, false, nil
	}
	return manifestBody{}, false, fmt.Errorf("the manifest at %s has media type %q, not one of the four manifest types", ref, mediaType)
}

// normalizedMediaType is the type a body is classified by: the type it declares,
// else the type the registry answered with, parameters stripped.
func normalizedMediaType(declared, returned string) string {
	mediaType := declared
	if strings.TrimSpace(mediaType) == "" {
		mediaType = returned
	}
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	return strings.ToLower(strings.TrimSpace(mediaType))
}

// arm64Child is the digest of the index's first linux/arm64 entry.
func arm64Child(body manifestBody) (string, error) {
	for _, m := range body.Manifests {
		if m.Platform.OS == "linux" && m.Platform.Arch == "arm64" {
			return m.Digest, nil
		}
	}
	return "", errors.New("the index names no linux/arm64 manifest")
}

// sizesOf sums an image's layers. A digest named twice counts once; an invalid
// digest, a missing or negative size, or two sizes for one digest is refused.
func sizesOf(body manifestBody, earlier []string) (Sizes, error) {
	if len(body.Layers) == 0 {
		return Sizes{}, errors.New("the manifest names no layers")
	}
	sizes := map[string]int64{}
	var s Sizes
	for _, l := range body.Layers {
		switch {
		case !imagevalues.ValidDigest(l.Digest):
			return Sizes{}, fmt.Errorf("the manifest names layer digest %q, not sha256:<64 lowercase hex>", l.Digest)
		case l.Size == nil:
			return Sizes{}, fmt.Errorf("the manifest names layer %s with no size", l.Digest)
		case *l.Size < 0:
			return Sizes{}, fmt.Errorf("the manifest names layer %s with a negative size", l.Digest)
		}
		if prev, seen := sizes[l.Digest]; seen {
			if prev != *l.Size {
				return Sizes{}, fmt.Errorf("the manifest names layer %s with sizes %d and %d", l.Digest, prev, *l.Size)
			}
			continue
		}
		sizes[l.Digest] = *l.Size
		s.Layers = append(s.Layers, l.Digest)
	}
	have := map[string]bool{}
	for _, d := range earlier {
		have[d] = true
	}
	for _, d := range s.Layers {
		s.Size += sizes[d]
		if !have[d] {
			s.NewBytes += sizes[d]
		}
	}
	return s, nil
}
