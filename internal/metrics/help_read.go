package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// ReadHelps reads events.jsonl.1 then events.jsonl under <town>/.runtime/attention through env.ReadFile as
// per-bead HELP counts: new escalation lines whose text starts "HELP: ", under the second word with a trailing
// ':' or ',' trimmed; missing files and non-JSON lines are skipped, other read errors return the file name, and text is never kept.
func ReadHelps(env Env) (map[string]int, error) {
	counts := map[string]int{}
	for _, name := range []string{"events.jsonl.1", "events.jsonl"} {
		path := env.Town + "/.runtime/attention/" + name
		data, err := env.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			var ev struct{ Class, Text, State string }
			if json.Unmarshal([]byte(line), &ev) != nil || ev.Class != "escalation" || ev.State != "new" || !strings.HasPrefix(ev.Text, "HELP: ") {
				continue
			}
			f := strings.Fields(ev.Text)
			if len(f) > 1 && strings.TrimRight(f[1], ":,") != "" {
				counts[strings.TrimRight(f[1], ":,")]++
			}
		}
	}
	return counts, nil
}
