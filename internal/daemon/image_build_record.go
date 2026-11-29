package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/pincheck"
)

// imageBuildCollect collects one image rig's finished images runs, for example
// imagelog.Collect bound to that rig's Forgejo reads and ledger.
type imageBuildCollect func(rig string) error

// collectImageBuildRecords runs collect once for each of rigs, in order. A rig
// whose collect fails does not stop the next one, and each failure is logged as
// one line naming the rig: the daemon tick has no caller to return it to. A rig
// whose failure repeats is logged once an hour per rig, through the hourly log
// kept in greenRefs, so a persisting failure does not fill the daemon log. A nil
// collect is logged and no rig is tried, so the gap shows in the log.
func (d *Daemon) collectImageBuildRecords(rigs []string, collect imageBuildCollect) {
	if collect == nil {
		d.logger.Println("image build records: no collector, no rig recorded")
		return
	}
	for _, rig := range rigs {
		err := collect(rig)
		if err == nil {
			continue
		}
		if d.greenRefs.due(rig, imageBuildCollectReason, d.clk().Now()) {
			d.logger.Printf("image build records: image rig %s: %v", rig, err)
		}
	}
}

// imageBuildCollectReason keys a rig's collect failure in the hourly log. It is
// its own key, so it never holds back a green ref line for the same rig.
const imageBuildCollectReason = "image build records collect"

// imageBuildImageReader is the reader a rig's collector sizes its runs with:
// each image is read at its digest from the rig's registry, anonymously, and
// only an http registry's host is read over plain http.
func imageBuildImageReader(reg imagevalues.Registry) imagelog.ImageReader {
	return imageBuildSizes{reg: reg, read: imageBuildRead(reg)}
}

// imageBuildRead is the registry a rig's images are read through: an http
// registry's own host is read over plain http, every other host over https.
func imageBuildRead(reg imagevalues.Registry) pincheck.HTTP {
	var plain []string
	if reg.Scheme == "http" {
		plain = []string{reg.Host}
	}
	return pincheck.HTTP{PlainHosts: plain}
}

// imageBuildSizes sizes a pushed image through the rig's registry; read is held
// apart so a test drives Sizes without opening a socket.
type imageBuildSizes struct {
	reg  imagevalues.Registry
	read pincheck.Registry
}

// Sizes reads image at digest from the rig's registry, sized against earlier.
func (s imageBuildSizes) Sizes(ctx context.Context, image, digest string, earlier []string) (imagelog.Sizes, error) {
	return imagelog.ImageSizes(ctx, s.read, s.reg.Ref(image, digest), earlier)
}
