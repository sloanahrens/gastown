package imagelog

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// pushedReader answers each digest with the figures its layer sizes give,
// counting a layer as new when earlier does not name it; errs refuses a digest.
type pushedReader struct {
	layers map[string][]string // digest -> its layer digests
	bytes  map[string]int64    // layer digest -> its size
	errs   map[string]error    // digest -> the refusal
}

func (r pushedReader) Sizes(_ context.Context, _, digest string, earlier []string) (Sizes, error) {
	if err := r.errs[digest]; err != nil {
		return Sizes{}, err
	}
	have := map[string]bool{}
	for _, d := range earlier {
		have[d] = true
	}
	var s Sizes
	for _, d := range r.layers[digest] {
		s.Layers = append(s.Layers, d)
		s.Size += r.bytes[d]
		if !have[d] {
			s.NewBytes += r.bytes[d]
		}
	}
	return s, nil
}

func int64p(v int64) *int64 { return &v }

// TestSizePushed sizes a log's pushed images. The newest-older row would read
// run 2's layers (the last record seen) or run 7's (newer than the run), and so
// the wrong NewBytes, if layersOf did not keep the newest record older than
// runID. The polecat and bd images there hold no earlier record, so their whole
// size is new. The twice row would hold two entries if a named image were not
// sized once, and an extra entry if a NOIMAGE, a four-field line that is not
// IMAGE, a five-field line, a bare IMAGE or an unknown kind were read as a
// push. The refused row would hold figures for the daemon, or drop the
// polecat's, if the reader's error were not kept on that image alone. The
// refused-newest row would take the refused record's empty layers as the
// baseline if layersOf did not skip a record that holds none. The malformed row
// would hold a daemon figure if a digest were not checked.
func TestSizePushed(t *testing.T) {
	t.Parallel()
	d, p, b := testDigest("1"), testDigest("2"), testDigest("3") // the digests of the pushed images
	la, lb, lc, lx, lp, ly := testDigest("a"), testDigest("b"), testDigest("c"), testDigest("d"), testDigest("e"), testDigest("f")
	layers := func(names ...string) []string { return names }
	sized := func(name string, size, newBytes int64, ls ...string) PushedImage {
		return PushedImage{Name: name, Size: int64p(size), NewBytes: int64p(newBytes), Layers: ls}
	}
	refused := errors.New("reading the manifest: HTTP 500")
	cases := []struct {
		name    string
		log     string
		earlier earlierImages
		reader  pushedReader
		runID   int64
		want    []PushedImage
	}{
		{
			name: "the newest older record of each image",
			log:  "IMAGE daemon green " + d + "\nIMAGE polecat green " + p + "\nIMAGE bd green " + b + "\n",
			earlier: earlierImages{
				{RunID: 4, Images: []PushedImage{{Name: imagevalues.DaemonImage, Layers: layers(lb)}}},
				{RunID: 7, Images: []PushedImage{{Name: imagevalues.DaemonImage, Layers: layers(lc)}}},
				{RunID: 2, Images: []PushedImage{{Name: imagevalues.DaemonImage, Layers: layers(la)}}},
			},
			reader: pushedReader{
				layers: map[string][]string{d: layers(lb, lx), p: layers(lp), b: layers(ly)},
				bytes:  map[string]int64{la: 5, lb: 100, lc: 7, lx: 30, lp: 40, ly: 9},
			},
			runID: 5,
			want: []PushedImage{
				sized(imagevalues.DaemonImage, 130, 30, lb, lx),
				sized(imagevalues.PolecatImage, 40, 40, lp),
				sized(imagevalues.BdImage, 9, 9, ly),
			},
		},
		{
			name: "an image named twice is sized once, a kind with no image left out",
			log: "IMAGE daemon green " + d + "\nIMAGE daemon green " + p + "\n" +
				"NOIMAGE bd green\nIMAGE mango green " + b + "\nNOTIMAGE bd green " + b + "\n" +
				"IMAGE bd green " + b + " extra\nIMAGE\n",
			reader: pushedReader{
				layers: map[string][]string{d: layers(la), p: layers(lb), b: layers(lc)},
				bytes:  map[string]int64{la: 10, lb: 20, lc: 40},
			},
			runID: 5,
			want:  []PushedImage{sized(imagevalues.DaemonImage, 10, 10, la)},
		},
		{
			name: "a refused manifest keeps its error and no figures beside a sized image",
			log:  "IMAGE daemon green " + d + "\nIMAGE polecat green " + p + "\n",
			earlier: earlierImages{
				{RunID: 3, Images: []PushedImage{{Name: imagevalues.PolecatImage, Layers: layers(la)}}},
			},
			reader: pushedReader{
				layers: map[string][]string{p: layers(la, lb)},
				bytes:  map[string]int64{la: 3, lb: 12},
				errs:   map[string]error{d: refused},
			},
			runID: 5,
			want: []PushedImage{
				{Name: imagevalues.DaemonImage, Error: refused.Error()},
				sized(imagevalues.PolecatImage, 15, 12, la, lb),
			},
		},
		{
			name: "a newest older record refused for the image gives way to the older one that holds layers",
			log:  "IMAGE daemon green " + d + "\n",
			earlier: earlierImages{
				{RunID: 3, Images: []PushedImage{{Name: imagevalues.DaemonImage, Layers: layers(la)}}},
				{RunID: 4, Images: []PushedImage{{Name: imagevalues.DaemonImage, Error: refused.Error()}}},
			},
			reader: pushedReader{
				layers: map[string][]string{d: layers(la, lb)},
				bytes:  map[string]int64{la: 5, lb: 12},
			},
			runID: 5,
			want:  []PushedImage{sized(imagevalues.DaemonImage, 17, 12, la, lb)},
		},
		{
			name: "no earlier record leaves the whole size new",
			log:  "IMAGE polecat green " + p + "\n",
			reader: pushedReader{
				layers: map[string][]string{p: layers(lp)},
				bytes:  map[string]int64{lp: 40},
			},
			runID: 5,
			want:  []PushedImage{sized(imagevalues.PolecatImage, 40, 40, lp)},
		},
		{
			name: "a digest that is not sha256 followed by 64 lowercase hex names no push",
			log:  "IMAGE daemon green sha256:abc\nIMAGE polecat green " + p + "\n",
			reader: pushedReader{
				layers: map[string][]string{p: layers(lp)},
				bytes:  map[string]int64{lp: 40},
			},
			runID: 5,
			want:  []PushedImage{sized(imagevalues.PolecatImage, 40, 40, lp)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := sizePushed(context.Background(), tc.reader, tc.log, tc.earlier, tc.runID)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("sizePushed = %+v, want %+v", got, tc.want)
			}
		})
	}
}
