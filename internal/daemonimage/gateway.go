package daemonimage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/polecat/bdbuild"
)

// BDGWPackage is the package the bd gateway image's entrypoint is built from,
// inside the gt checkout. The image runs the real bd as bd
// (docs/design/bd-container.md, Architecture).
const BDGWPackage = "./cmd/bdgw"

// BDShimPackage is the package the tracker shim is built from, inside the gt
// checkout, beside BDGWPackage. BuildGateway builds it from the same commit as
// bdgw, so the two binaries name one revision (gt-x1h99v).
const BDShimPackage = "./cmd/bdshim"

// gwName is the name bdgw takes in b.Out: the one deploy/bd/Dockerfile.bd COPYs.
const gwName = "bdgw"

// shimName is the name bdshim takes in b.Out: the one deploy/bd/Dockerfile.bd
// COPYs to /usr/local/bin/bd, in front of bd.real.
const shimName = "bdshim"

// verbsName is the name the gateway's policy file takes in b.Out: the one
// deploy/bd/Dockerfile.bd COPYs to the path the compose unit's --verbs names.
const verbsName = "verbs.json"

// verbsRelPath is the policy file in the gt checkout, beside the Dockerfile.bd
// whose COPY reads it from the build context.
const verbsRelPath = "deploy/bd/verbs.json"

// BuildGateway writes bdgw and bdshim to b.Out and returns their paths, bdgw
// first. Both are built for linux/arm64 in clean worktrees of b.GTSrc at rev, so
// the gateway and the shim run the code the rev names. The call also stages the
// gateway's policy file, deploy/bd/verbs.json at that commit, beside them, so the
// image's policy and its binaries name the same revision; the image's COPY of
// verbs.json reads only the build context. Staging follows BuildBinaries:
// every refusal comes before the build runs, and a failed call takes back out
// everything it placed, reporting anything it could not.
func (b Builder) BuildGateway(ctx context.Context, rev string) ([]string, error) {
	if b.Run == nil {
		return nil, errors.New("daemonimage: no runner to build the gateway with")
	}
	if b.Git == nil {
		return nil, errors.New("daemonimage: no git to resolve the commits with")
	}
	rev, err := b.checkOutAndRev(rev, "the gateway binary")
	if err != nil {
		return nil, err
	}
	if b.GTSrc == "" {
		return nil, errors.New("daemonimage: no gt source checkout named")
	}
	for _, p := range []struct{ name, dir string }{{"output directory", b.Out}, {"gt source", b.GTSrc}} {
		if err := refuseCanonicalClone(p.name, p.dir); err != nil {
			return nil, err
		}
	}
	gtCommit, err := b.resolve(b.GTSrc, rev)
	if err != nil {
		return nil, err
	}
	// The policy is read at the commit bdgw is built from, not from the
	// working tree, so the image's policy and its binary name one revision. The
	// read comes before anything is staged and before the build runs, so a
	// commit without one is refused with nothing written and no binary built.
	policy, err := b.Git(b.GTSrc, "show", gtCommit+":"+verbsRelPath)
	if err != nil {
		return nil, fmt.Errorf("daemonimage: cannot read the gateway's policy file %s at %s; the image's COPY of verbs.json reads it from the build context: %w", verbsRelPath, gtCommit, err)
	}
	stage, err := os.MkdirTemp(b.Out, ".daemonimage-gateway-")
	if err != nil {
		return nil, fmt.Errorf("daemonimage: cannot stage the gateway binary in %s: %w", b.Out, err)
	}
	defer os.RemoveAll(stage)
	ops := b.fileOps()
	if err := ops.writeFile(filepath.Join(stage, verbsName), policy, 0o444); err != nil {
		return nil, fmt.Errorf("daemonimage: cannot stage %s in %s: %w", verbsName, stage, err)
	}
	env := bdbuild.Env(b.Environ)
	for _, bin := range []binary{
		{name: gwName, src: b.GTSrc, commit: gtCommit, pkg: BDGWPackage},
		{name: shimName, src: b.GTSrc, commit: gtCommit, pkg: BDShimPackage},
	} {
		if err := b.build(ctx, bin, stage, env); err != nil {
			return nil, err
		}
	}
	// Every file is built into stage before the first one moves into b.Out, so a
	// failed build never touches b.Out.
	paths := []string{filepath.Join(b.Out, gwName), filepath.Join(b.Out, shimName)}
	var placed []string
	for _, name := range []string{gwName, shimName, verbsName} {
		path := filepath.Join(b.Out, name)
		if err := ops.rename(filepath.Join(stage, name), path); err != nil {
			err = fmt.Errorf("daemonimage: cannot move %s into %s: %w", name, b.Out, err)
			return nil, takeBackOut(ops, placed, err)
		}
		placed = append(placed, path)
	}
	return paths, nil
}

// takeBackOut removes every file in placed, newest first, and returns err with
// each one the removal could not take back out named, so a failed call never
// reads as a clean refusal over an output directory it left changed.
func takeBackOut(ops fileOps, placed []string, err error) error {
	for i := len(placed) - 1; i >= 0; i-- {
		if undoErr := ops.remove(placed[i]); undoErr != nil && !errors.Is(undoErr, fs.ErrNotExist) {
			err = fmt.Errorf("%w; cannot take %s back out of %s: %w", err, filepath.Base(placed[i]), filepath.Dir(placed[i]), undoErr)
		}
	}
	return err
}
