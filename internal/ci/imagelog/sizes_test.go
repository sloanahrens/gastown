package imagelog

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/pincheck"
)

// sizesRegistry answers each ref with its body and the media type the registry
// sends, or its mapped error; it reads no blob.
type sizesRegistry struct {
	manifests map[string]string
	types     map[string]string
	errs      map[string]error
}

func (r sizesRegistry) Manifest(_ context.Context, _, ref string) ([]byte, string, error) {
	if err := r.errs[ref]; err != nil {
		return nil, "", err
	}
	return []byte(r.manifests[ref]), r.types[ref], nil
}

func (sizesRegistry) BlobExists(context.Context, string, string) (bool, error) {
	return false, errors.New("ImageSizes reads no blob")
}

// testDigest is a valid digest of c repeated; testRef is the image at digest c.
func testDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }
func testRef(c string) string    { return "forgejo:3000/bot-registry/mango@" + testDigest(c) }

func imageManifest(layers ...string) string {
	return `{"mediaType":"` + mediaTypeOCIManifest + `","layers":[` + strings.Join(layers, ",") + `]}`
}

func indexManifest(entries ...string) string {
	return `{"mediaType":"` + mediaTypeOCIIndex + `","manifests":[` + strings.Join(entries, ",") + `]}`
}

func layerEntry(d string, size int64) string { return fmt.Sprintf(`{"digest":%q,"size":%d}`, d, size) }

func platformEntry(d, os, arch string) string {
	return fmt.Sprintf(`{"digest":%q,"platform":{"os":%q,"architecture":%q}}`, d, os, arch)
}

// TestImageSizesFollowsAnIndexToLinuxArm64 reads an index whose amd64 child is far
// larger, so reading the wrong child turns it red. The arm64 child names layer a
// twice, which counts once. Dropping the earlier digests, or counting a shared
// layer as new, turns a row red.
func TestImageSizesFollowsAnIndexToLinuxArm64(t *testing.T) {
	t.Parallel()
	reg := sizesRegistry{manifests: map[string]string{
		testDigest("1"): indexManifest(platformEntry(testDigest("2"), "linux", "amd64"), platformEntry(testDigest("3"), "linux", "arm64")),
		testDigest("2"): imageManifest(layerEntry(testDigest("d"), 9000)),
		testDigest("3"): imageManifest(layerEntry(testDigest("a"), 100), layerEntry(testDigest("b"), 250), layerEntry(testDigest("a"), 100), layerEntry(testDigest("c"), 40)),
	}}
	layers := []string{testDigest("a"), testDigest("b"), testDigest("c")}
	cases := []struct {
		name    string
		earlier []string
		want    Sizes
	}{
		{"against an earlier image", []string{testDigest("a"), testDigest("x")}, Sizes{Size: 390, NewBytes: 290, Layers: layers}},
		{"against none", nil, Sizes{Size: 390, NewBytes: 390, Layers: layers}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ImageSizes(context.Background(), reg, testRef("1"), tc.earlier)
			if err != nil {
				t.Fatalf("ImageSizes: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ImageSizes:\n got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// TestImageSizesReadsTheTypeTheRegistryReturns covers OCI's rule that a body may
// omit mediaType: the type the registry answered with then decides the kind. A
// head that reads only the body refuses both rows for having no known type.
func TestImageSizesReadsTheTypeTheRegistryReturns(t *testing.T) {
	t.Parallel()
	arm, child, layer := testDigest("1"), testDigest("2"), testDigest("a")
	img := `{"layers":[` + layerEntry(layer, 7) + `]}`
	idx := `{"manifests":[` + platformEntry(child, "linux", "arm64") + `]}`
	cases := []struct {
		name string
		reg  sizesRegistry
		want Sizes
	}{
		{"image", sizesRegistry{manifests: map[string]string{arm: img}, types: map[string]string{arm: mediaTypeOCIManifest}}, Sizes{Size: 7, NewBytes: 7, Layers: []string{layer}}},
		{"index", sizesRegistry{manifests: map[string]string{arm: idx, child: img}, types: map[string]string{arm: mediaTypeOCIIndex + "; charset=utf-8", child: mediaTypeDockerManifest}}, Sizes{Size: 7, NewBytes: 7, Layers: []string{layer}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ImageSizes(context.Background(), tc.reg, testRef("1"), nil)
			if err != nil {
				t.Fatalf("ImageSizes: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ImageSizes = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestImageSizesRefusesWhatItCannotRead takes each refusal and asserts the error
// and that no figures come back. Dropping any refusal turns its row red.
func TestImageSizesRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	one := func(body string) sizesRegistry {
		return sizesRegistry{manifests: map[string]string{testDigest("1"): body}}
	}
	arm64Index := indexManifest(platformEntry(testDigest("3"), "linux", "arm64"))
	cases := []struct {
		name string
		reg  pincheck.Registry
		ref  string
		want string
	}{
		{"no registry", nil, testRef("1"), "no registry"},
		{"ref that is no digest", one(""), "forgejo:3000/bot-registry/mango:green", "is not host/repo@sha256"},
		{"unreadable manifest", sizesRegistry{errs: map[string]error{testDigest("1"): errors.New("HTTP 500")}}, testRef("1"), "reading the manifest"},
		{"body that does not parse", one("{"), testRef("1"), "does not parse"},
		{"media type that is neither", one(`{"mediaType":"application/json","layers":[]}`), testRef("1"), "not one of the four"},
		{"index with no linux/arm64 entry", one(indexManifest(platformEntry(testDigest("3"), "linux", "amd64"))), testRef("1"), "no linux/arm64 manifest"},
		{"index naming a bad digest", one(indexManifest(platformEntry("sha256:xyz", "linux", "arm64"))), testRef("1"), "not sha256:<64"},
		{"arm64 child unreadable", sizesRegistry{manifests: map[string]string{testDigest("1"): arm64Index}, errs: map[string]error{testDigest("3"): errors.New("HTTP 500")}}, testRef("1"), "reading the manifest"},
		{"arm64 child is an index", sizesRegistry{manifests: map[string]string{testDigest("1"): arm64Index, testDigest("3"): arm64Index}}, testRef("1"), "is an index, not an image"},
		{"image with no layers", one(imageManifest()), testRef("1"), "names no layers"},
		{"layer digest that is no digest", one(imageManifest(layerEntry("sha256:abc", 1))), testRef("1"), "layer digest"},
		{"layer with no size", one(imageManifest(`{"digest":"` + testDigest("a") + `"}`)), testRef("1"), "with no size"},
		{"layer with a negative size", one(imageManifest(layerEntry(testDigest("a"), -5))), testRef("1"), "negative size"},
		{"layer named with two sizes", one(imageManifest(layerEntry(testDigest("a"), 1), layerEntry(testDigest("a"), 2))), testRef("1"), "with sizes 1 and 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ImageSizes(context.Background(), tc.reg, tc.ref, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ImageSizes error = %v, want one containing %q", err, tc.want)
			}
			if got.Size != 0 || got.NewBytes != 0 || got.Layers != nil {
				t.Errorf("ImageSizes returned figures %+v with its error, want none", got)
			}
		})
	}
}
