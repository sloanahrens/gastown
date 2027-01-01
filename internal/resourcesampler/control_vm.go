package resourcesampler

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

// The control VM's row keeps the sandbox VM's readings and parser and changes
// only its identity: the cluster the gate, dispatch and daemon run on.
const (
	controlVMSource = "k8s"
	controlVMClass  = "node"
	controlVMName   = "gt-control"
)

// ControlVMRow builds the control VM's vm row from read, which returns the text
// of one /proc path and must not be nil. A file read fails prints its marker
// with no text, so VMRow nulls the optional readings and refuses a missing stat
// or meminfo.
func ControlVMRow(read func(path string) ([]byte, error), now time.Time, previous *VMReading, workspaces *workspaceid.Map) (Row, VMReading, error) {
	var text strings.Builder
	for _, name := range vmProcFiles {
		fmt.Fprintf(&text, "@@ %s @@\n", name)
		if data, err := read("/proc/" + name); err == nil {
			text.Write(data)
		}
		text.WriteString("\n")
	}
	text.WriteString("@@ end @@\n")
	row, reading, err := VMRow(text.String(), now, previous, workspaces)
	if err != nil {
		return Row{}, VMReading{}, fmt.Errorf("control vm: %w", err)
	}
	cluster := controlVMName
	row.Source, row.Class, row.Name, row.Cluster = controlVMSource, controlVMClass, controlVMName, &cluster
	return row, reading, nil
}
