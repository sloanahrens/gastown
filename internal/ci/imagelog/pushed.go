package imagelog

import (
	"context"
	"strings"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// ImageReader sizes one pushed image: the manifest of image, a repository
// name, at digest, read from the town's registry against the layer digests an
// earlier image of the same name had.
type ImageReader interface {
	// Sizes sizes image at digest against earlier; a refused manifest returns
	// no figures.
	Sizes(ctx context.Context, image, digest string, earlier []string) (Sizes, error)
}

// earlierImages is the records the ledger already holds when a pass sizes a
// run's images.
type earlierImages []Record

// layersOf answers image's layer digests in the newest record whose run is
// older than runID and whose image holds layers, or nil when no such record
// holds the image: with none, the image's bytes are all new. A record whose
// manifest was refused holds no layers, so it does not replace an older
// record's baseline.
func (e earlierImages) layersOf(image string, runID int64) []string {
	var layers []string
	newest, found := int64(0), false
	for _, rec := range e {
		if rec.RunID >= runID || (found && rec.RunID <= newest) {
			continue
		}
		for _, entry := range rec.Images {
			if entry.Name != image || len(entry.Layers) == 0 {
				continue
			}
			layers, newest, found = entry.Layers, rec.RunID, true
			break
		}
	}
	return layers
}

// sizePushed sizes each image a run's log names as pushed, in the log's order:
// an image named twice is sized once, and a kind the town has no image name for
// is left out. An image whose manifest the registry refuses keeps no figures
// and its error, so one refusal does not hide the other images' figures.
func sizePushed(ctx context.Context, images ImageReader, log string, earlier earlierImages, runID int64) []PushedImage {
	var out []PushedImage
	named := map[string]bool{}
	for _, p := range pushedImages(log) {
		image := imageNameOf(p.kind)
		if image == "" || named[image] {
			continue
		}
		named[image] = true
		entry := PushedImage{Name: image}
		sizes, err := images.Sizes(ctx, image, p.digest, earlier.layersOf(image, runID))
		if err != nil {
			entry.Error = err.Error()
		} else {
			size, newBytes := sizes.Size, sizes.NewBytes
			entry.Size, entry.NewBytes, entry.Layers = &size, &newBytes, sizes.Layers
		}
		out = append(out, entry)
	}
	return out
}

// pushed is one IMAGE line of a run's log: the image kind the workflow pushed
// and the digest it pushed.
type pushed struct{ kind, digest string }

// pushedImages answers the images a job log names as pushed, in the log's
// order: each line of exactly four fields whose first is IMAGE and whose last
// is a valid digest, the workflow's "IMAGE <kind> <tag> <digest>". The tag is
// not read, since the image is sized by its digest; NOIMAGE, a line with a
// malformed digest and any other line names no push.
func pushedImages(log string) []pushed {
	var out []pushed
	for _, l := range readLines(log) {
		fields := strings.Fields(l.Text)
		if len(fields) == 4 && fields[0] == "IMAGE" && imagevalues.ValidDigest(fields[3]) {
			out = append(out, pushed{kind: fields[1], digest: fields[3]})
		}
	}
	return out
}

// imageNameOf maps an IMAGE line's kind to the image's repository name, one of
// imagevalues' constants, which the images workflow holds those names equal to;
// "" is a kind the town has no image name for.
func imageNameOf(kind string) string {
	switch kind {
	case "daemon":
		return imagevalues.DaemonImage
	case "polecat":
		return imagevalues.PolecatImage
	case "bd":
		return imagevalues.BdImage
	}
	return ""
}
