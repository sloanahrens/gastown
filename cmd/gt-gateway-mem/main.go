// Command gt-gateway-mem appends the gateway pod's memory rows to the metrics
// files (gt-3ht5y7, gt-17eds5).
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

func main() {}

// run's error starts with the failing step, "read: ", "parse: " or "append: ",
// so the caller's stderr line names the step without choosing it again (gt-17eds5).
func run(dir string, now func() time.Time, read func(ctx context.Context) (string, error)) error {
	text, err := read(context.Background())
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	reading, err := resourcesampler.ParseGatewayCgroup(text)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	t := now()
	for _, row := range resourcesampler.GatewayRows(reading, t) {
		if err := resourcesampler.AppendRow(dir, row, t); err != nil {
			return fmt.Errorf("append: %w", err)
		}
	}
	return nil
}
