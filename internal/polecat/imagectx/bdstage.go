package imagectx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

// StageBD stages only the pinned bd into the absolute directory out: bin/bd
// built at pin.Commit and bd.commit holding that sha, leaving other files there.
func StageBD(ctx context.Context, out string, pin daemonimage.Pin, s Seams) (string, error) {
	if s.Run == nil || s.Git == nil || s.GitEnv == nil || s.Go == nil {
		return "", errors.New("imagectx: a run, git, git-env and go seam are all needed to stage bd")
	}
	if pin.Name != "bd" {
		return "", fmt.Errorf("imagectx: the bd pin is named %q, want bd", pin.Name)
	}
	if !fullSHA.MatchString(pin.Commit) {
		return "", fmt.Errorf("imagectx: the bd pin commit %q is not a full 40-character sha", pin.Commit)
	}
	if !filepath.IsAbs(out) {
		return "", fmt.Errorf("imagectx: the output directory %q is not absolute", out)
	}
	if err := os.MkdirAll(filepath.Join(out, "bin"), 0o755); err != nil {
		return "", fmt.Errorf("imagectx: cannot make the bin directory in %s: %w", out, err)
	}
	commit, err := buildBD(ctx, Inputs{Out: out, BD: pin}, s, gitEnv(s.environ()))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(out, "bd.commit"), []byte(commit+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("imagectx: cannot write bd.commit: %w", err)
	}
	return commit, nil
}
