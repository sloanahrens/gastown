package squashrehearsal

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// scratchMarker prefixes the marker database the overseer creates in the restored copy.
const scratchMarker = "squash_scratch_"

// ProveScratch proves over the open connection that the server is the scratch
// one. It sends exactly one statement, SHOW DATABASES, and passes only when a
// record's first value is squash_scratch_<token>.
func ProveScratch(ctx context.Context, ex doltsquash.Exec, token string) error {
	rows, err := ex.Exec(ctx, "SHOW DATABASES")
	if err != nil {
		return fmt.Errorf("prove scratch: SHOW DATABASES: %w", err)
	}
	want := scratchMarker + token
	for _, record := range rows.Data {
		if len(record) > 0 && record[0] == want {
			return nil
		}
	}
	return fmt.Errorf("prove scratch: no database %q on the server", want)
}
