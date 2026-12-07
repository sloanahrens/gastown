package attention

import (
	"fmt"
	"strings"
)

// WorkspacePushItems returns one medium bd-gateway-workspace-push item naming
// the first line of lastError, and none when lastError is empty (gt-20kvvn).
func WorkspacePushItems(lastError string) []Item {
	if lastError == "" {
		return nil
	}
	first, _, _ := strings.Cut(lastError, "\n")
	return []Item{{
		Key:      RuleBDGatewayWorkspacePush,
		Kind:     KindBDGatewayWorkspacePush,
		Severity: SeverityMedium,
		Summary:  fmt.Sprintf("bd gateway: workspace push failed: %s", first),
	}}
}
