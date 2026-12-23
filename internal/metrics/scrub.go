package metrics

import "strings"

// The two Q4 rules (operator ruling, 2026-12-19): the local mango gets no
// config values and no host process names. ScrubbedColumn is the only place
// that decides which columns stay in the pod.
const (
	scrubConfigPrefix = "snap_config_"
	scrubHostPrefix   = "snap_host_"
	scrubHostSuffix   = "_name"
)

// ScrubbedColumn reports whether the named column never leaves the pod.
func ScrubbedColumn(name string) bool {
	return strings.HasPrefix(name, scrubConfigPrefix) ||
		(strings.HasPrefix(name, scrubHostPrefix) && strings.HasSuffix(name, scrubHostSuffix))
}

// WideSnapshotColumn reports whether the named column is in a wide, mostly empty snapshot family.
func WideSnapshotColumn(name string) bool {
	return strings.HasPrefix(name, "snap_resources_res_") || strings.HasPrefix(name, "snap_attention_open_")
}

// ScrubColumns returns the header without the ScrubbedColumn names, in order,
// and copies of the rows without those keys. A row key the header does not
// name is kept, and the inputs are not modified.
func ScrubColumns(header []string, rows []Row) ([]string, []Row) {
	return withoutColumns(header, rows, ScrubbedColumn)
}

// NarrowColumns is ScrubColumns for the WideSnapshotColumn names: narrowing keeps
// a table small, and ScrubbedColumn stays the only rule of what leaves the pod.
func NarrowColumns(header []string, rows []Row) ([]string, []Row) {
	return withoutColumns(header, rows, WideSnapshotColumn)
}

func withoutColumns(header []string, rows []Row, drop func(string) bool) ([]string, []Row) {
	kept := make([]string, 0, len(header))
	dropped := make(map[string]bool)
	for _, name := range header {
		if drop(name) {
			dropped[name] = true
		} else {
			kept = append(kept, name)
		}
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		clean := make(Row, len(row))
		for key, value := range row {
			if !dropped[key] {
				clean[key] = value
			}
		}
		out = append(out, clean)
	}
	return kept, out
}
