package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

// imagePinsGapPathCount wraps pathCount so an input-list pin is counted over the static
// list plus the gap directories the pin-drift guard's note names (gt-cgndi1), read once
// from the first input-list pin's repository (gt-2zathq). A cmp that cannot read build
// logs keeps pathCount and logs once. No caller yet: the next bead calls it from the tick.
func imagePinsGapPathCount(ctx context.Context, cmp ImagePinCompare, pins []daemonimage.Pin, pathCount PinPathCount, logf func(format string, args ...any)) (PinPathCount, error) {
	i := slices.IndexFunc(pins, func(p daemonimage.Pin) bool {
		return len(daemonimage.PinInputPaths(p.Name)) > 0
	})
	if i < 0 {
		return pathCount, nil
	}
	api, ok := cmp.(imagesLogAPI)
	if !ok {
		logf("image pins: the compare cannot read build logs, so the static input list is counted")
		return pathCount, nil
	}
	owner, repo, err := pinRepo(pins[i])
	if err != nil {
		return nil, fmt.Errorf("image pins: %s pin: reading its input list gap: %w", pins[i].Name, err)
	}
	dirs, err := imagesBuildGapDirs(ctx, api, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("image pins: %s pin: reading its input list gap: %w", pins[i].Name, err)
	}
	return func(url, pin, tip string, paths []string) (int, error) {
		for _, p := range pins {
			if p.URL == url {
				return pathCount(url, pin, tip, daemonimage.PinPathsWithDirs(p.Name, dirs))
			}
		}
		return pathCount(url, pin, tip, paths)
	}, nil
}
