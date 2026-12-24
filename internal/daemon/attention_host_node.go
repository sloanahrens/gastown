package daemon

// The control node's data disk for the host attention rules (gt-x1po96). The
// town-root rule reads the volume the town lives on, and the control-disk
// patrol reads the node's root filesystem (node.fs). Neither reads the volume
// the kubelet evicts on: the image filesystem, which holds the container
// runtime's store and the local-path claims. That figure is node.runtime.imageFs
// in the node's stats summary, read through the control cluster's kubectl, the
// way the cache trims read it; a daemon pod on a one-node control cluster reads
// the pod's own root instead (gt-bzlk5g).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/util"
)

// controlNodeNameReuse is how long the control cluster's node names are reused
// before the next listing. Only the names are held, never a reading: a stale
// node list costs a node until the window ends, and a stale disk reading would
// hide the fill the rules exist to catch (gt-x1po96).
const controlNodeNameReuse = time.Hour

// hostNodeDisk is the control node's image filesystem as the rules read it: the
// node that answered and the volume's usage. The byte counts are kept beside
// the share so the record shows the figures the read took, not a share
// recomputed from them (gt-9bt0of).
type hostNodeDisk struct {
	Node          string
	Disk          hostDisk
	UsedBytes     int64
	CapacityBytes int64
}

// hostNodeRead is one control node's read: its reading, or the error that
// stopped it. Each node is ruled on its own figures, and a node that could not
// be read is its own info item, so one node's failure never withholds another
// node's alarm (gt-x1po96).
type hostNodeRead struct {
	hostNodeDisk
	Err error
}

// nodeStatsImageFs is the part of the kubelet stats summary the node disk
// reading takes: the node's name and the image filesystem its container runtime
// reports. The byte counts stay json.Number, so an absent field is not read as
// a zero count.
type nodeStatsImageFs struct {
	Node struct {
		NodeName string `json:"nodeName"`
		Runtime  *struct {
			ImageFs *struct {
				CapacityBytes  json.Number `json:"capacityBytes"`
				AvailableBytes json.Number `json:"availableBytes"`
			} `json:"imageFs"`
		} `json:"runtime"`
	} `json:"node"`
}

// parseNodeStatsImageFs reads the node's image filesystem from a kubelet stats
// summary. The free space is in GiB, as the town-root rule reads it, and the
// reading itself comes from imageFsDisk, as the pod-root read's does.
//
// A summary without the node's name, without node.runtime.imageFs or without
// either byte count is an error and never a reading: a disk the probe cannot
// measure must not read as an empty one.
func parseNodeStatsImageFs(summary []byte) (hostNodeDisk, error) {
	var stats nodeStatsImageFs
	if err := json.Unmarshal(summary, &stats); err != nil {
		return hostNodeDisk{}, fmt.Errorf("node stats summary: %w", err)
	}
	name := stats.Node.NodeName
	if name == "" {
		return hostNodeDisk{}, errors.New("node stats summary names no node")
	}
	if stats.Node.Runtime == nil || stats.Node.Runtime.ImageFs == nil {
		return hostNodeDisk{}, fmt.Errorf("node %s stats summary names no node.runtime.imageFs", name)
	}
	fs := stats.Node.Runtime.ImageFs
	capacity, err := imageFsBytes(name, "capacityBytes", fs.CapacityBytes)
	if err != nil {
		return hostNodeDisk{}, err
	}
	available, err := imageFsBytes(name, "availableBytes", fs.AvailableBytes)
	if err != nil {
		return hostNodeDisk{}, err
	}
	return imageFsDisk(name, capacity, available)
}

// imageFsDisk builds the reading both node disk sources give for one image
// filesystem's capacity and available bytes: used is capacity less available,
// never a used count either source reports, since only those two figures are
// the volume's. A capacity that is not positive, or an available count outside
// 0 to capacity, is an error and never a reading. Counts are compared before
// any division, as disks.ParseNodeStats does, so 2^53 bytes cannot round over 100.
func imageFsDisk(node string, capacity, available int64) (hostNodeDisk, error) {
	if capacity <= 0 {
		return hostNodeDisk{}, fmt.Errorf("node %s imageFs capacityBytes = %d, want a positive capacity", node, capacity)
	}
	if available < 0 || available > capacity {
		return hostNodeDisk{}, fmt.Errorf("node %s imageFs availableBytes = %d, outside 0 to capacityBytes = %d", node, available, capacity)
	}
	used := capacity - available
	return hostNodeDisk{
		Node: node,
		Disk: hostDisk{
			UsedPct: float64(used) / float64(capacity) * 100,
			FreeGB:  float64(available) / (1 << 30),
		},
		UsedBytes:     used,
		CapacityBytes: capacity,
	}, nil
}

// podRootDisk reads the image filesystem from the pod's own root, an overlay on
// the node's image filesystem: a statfs of "/" gives the capacity and available
// bytes the kubelet's node.runtime.imageFs reports, without the stats summary's
// image list and pod stats. The reading comes from imageFsDisk, as
// parseNodeStatsImageFs's does, so the two sources cannot differ; each
// unmeasurable disk is an error.
func podRootDisk(node string, space func(path string) (*util.DiskSpaceInfo, error)) (hostNodeDisk, error) {
	info, err := space("/")
	if err != nil {
		return hostNodeDisk{}, fmt.Errorf("node %s root filesystem: %w", node, err)
	}
	if info == nil {
		return hostNodeDisk{}, fmt.Errorf("node %s root filesystem: the space read returned no info", node)
	}
	if info.TotalBytes > math.MaxInt64 {
		return hostNodeDisk{}, fmt.Errorf("node %s root filesystem: capacity %d bytes is above the int64 maximum", node, info.TotalBytes)
	}
	capacity := int64(info.TotalBytes)
	if info.AvailableBytes > info.TotalBytes {
		return hostNodeDisk{}, fmt.Errorf("node %s root filesystem: availableBytes = %d, outside 0 to capacityBytes = %d", node, info.AvailableBytes, info.TotalBytes)
	}
	return imageFsDisk(node, capacity, int64(info.AvailableBytes))
}

// imageFsBytes requires a byte count the node's imageFs names, whole and not
// absent.
func imageFsBytes(node, field string, value json.Number) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf("node %s imageFs names no %s", node, field)
	}
	n, err := value.Int64()
	if err != nil {
		return 0, fmt.Errorf("node %s imageFs %s = %q: %w", node, field, value, err)
	}
	return n, nil
}

// controlNodeNames holds the node names last listed through one kubernetes
// context, for controlNodeNameReuse. The attention tick runs one at a time, so
// the mutex only guards against a second caller.
type controlNodeNames struct {
	mu      sync.Mutex
	context string
	names   []string
	listed  time.Time
}

// held returns the names listed through kubeContext that are still inside the
// reuse window at now, or nil when none are held: the context changed, the
// window ended, or nothing was listed.
func (c *controlNodeNames) held(kubeContext string, now time.Time) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.names == nil || c.context != kubeContext || now.Sub(c.listed) >= controlNodeNameReuse {
		return nil
	}
	return c.names
}

// hold keeps the names a listing through kubeContext at now returned.
func (c *controlNodeNames) hold(kubeContext string, names []string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.context, c.names, c.listed = kubeContext, names, now
}

// forget drops the held names, so the next read lists the cluster again.
func (c *controlNodeNames) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = nil
}

// parseControlNodeNames reads the names from kubectl get nodes -o name, one
// node/<name> line each. A line in any other form, or a name that is not a node
// name, is an error, because the name becomes part of a request path. A listing
// with no node is an error too: the nodes whose disk to read are unknown.
func parseControlNodeNames(out []byte) ([]string, error) {
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, ok := strings.CutPrefix(line, "node/")
		if !ok {
			return nil, fmt.Errorf("kubectl get nodes named %q, want a node/name", line)
		}
		if !validSandboxNodeName(name) {
			return nil, fmt.Errorf("kubectl get nodes named %q, which is not a node name", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("the control cluster lists no nodes")
	}
	return names, nil
}

// controlNodeList returns the control cluster's node names through kubeContext,
// reusing the names held inside controlNodeNameReuse or listing once and
// holding them. A listing or parse error is returned unchanged, nothing held.
func (d *Daemon) controlNodeList(ctx context.Context, kubeconfig, kubeContext string, now time.Time) ([]string, error) {
	if names := d.controlNodes.held(kubeContext, now); names != nil {
		return names, nil
	}
	lctx, lcancel := d.hostNodeReadContext(ctx)
	listing, _, err := d.ciCacheTrimKubectlRun(lctx, kubeconfig, kubeContext, "get", "nodes", "-o", "name")
	lcancel()
	if err != nil {
		return nil, fmt.Errorf("listing the control cluster's nodes: %w", err)
	}
	names, err := parseControlNodeNames(listing)
	if err != nil {
		return nil, err
	}
	d.controlNodes.hold(kubeContext, names, now)
	return names, nil
}

// controlNodeDisk reads the control node's image filesystem through the control
// cluster the tier sweep runner names: the same context the CI cache trim
// resolves. A town with no kubernetes runner has no control node and reports
// errHostNodeNotConfigured. The read returns one hostNodeRead per node: a node
// whose summary cannot be read carries its own error, and the other nodes'
// readings are still returned, so each node is ruled on its own figures.
// Only a failed listing fails the whole read.
//
// A daemon running as a pod in a one-node control cluster reads that node from
// the pod's own root instead of its summary; every other case reads each node's
// summary (gt-bzlk5g).
//
// The node names are listed once per controlNodeNameReuse and held between
// ticks; every tick reads each node fresh. A tick in which any node's
// read fails drops the held names, so a node that left the cluster is not read
// again for the rest of the window.
//
// Every kubectl run, the listing and each node's summary, gets its own
// deadline from ctx (hostNodeReadContext): a node that hangs spends only its
// own budget, and the nodes read after it still get theirs.
//
// Nothing the kubectl run printed to stderr enters an error, so a credential or
// a path in it never reaches the queue.
func (d *Daemon) controlNodeDisk(ctx context.Context) ([]hostNodeRead, error) {
	kubeContext, configured, err := ciCacheTrimContext(d.patrol())
	if !configured {
		return nil, errHostNodeNotConfigured
	}
	if err != nil {
		return nil, err
	}
	kubeconfig := diskMaintKubeconfig(d.config.TownRoot, d.diskMaintenanceSeams().getenv)
	now := d.clk().Now()
	names, err := d.controlNodeList(ctx, kubeconfig, kubeContext, now)
	if err != nil {
		return nil, err
	}
	// A daemon pod on a one-node control cluster reads that node's own root (gt-bzlk5g).
	podRoot := d.podMode && len(names) == 1
	reads := make([]hostNodeRead, 0, len(names))
	failed := false
	for _, name := range names {
		var disk hostNodeDisk
		var readErr error
		if podRoot {
			disk, readErr = d.readPodRootDisk(name)
		} else {
			disk, readErr = d.readNodeDisk(ctx, kubeconfig, kubeContext, name)
		}
		if readErr != nil {
			failed = true
			reads = append(reads, hostNodeRead{hostNodeDisk: hostNodeDisk{Node: name}, Err: readErr})
			continue
		}
		reads = append(reads, hostNodeRead{hostNodeDisk: disk})
	}
	if failed {
		d.controlNodes.forget()
	}
	d.recordNodeDiskReads(reads)
	return reads, nil
}

// recordNodeDiskReads writes one pass's readings to the town's node disk
// record, so the next pass can be read against them (gt-9bt0of). A write that
// fails is logged once and changes no rule: the rules decide on the readings
// this pass took.
func (d *Daemon) recordNodeDiskReads(reads []hostNodeRead) {
	now := d.clk().Now()
	entries := make(map[string]nodeDiskEntry, len(reads))
	for _, r := range reads {
		if r.Err != nil {
			entries[r.Node] = nodeDiskEntry{Err: r.Err.Error(), ErrAt: now}
			continue
		}
		usedBytes, capacityBytes := r.UsedBytes, r.CapacityBytes
		entries[r.Node] = nodeDiskEntry{
			UsedPercent:   int(math.Round(r.Disk.UsedPct)),
			UsedBytes:     &usedBytes,
			CapacityBytes: &capacityBytes,
			ReadAt:        now,
		}
	}
	if err := recordNodeDiskIn(d.config.TownRoot, entries, d.diskMaintenanceSeams().nodeDiskFS); err != nil {
		d.logger.Printf("control node disk: the readings were not recorded (%v)", err)
	}
}

// readNodeDisk reads one node's image filesystem: its stats summary through the
// control context, parsed.
//
// A read that fails logs one line with the node, how long the read ran, the
// bound that ended it (gt-23pd25, gt-6sjv94) and the control VM's CPU pressure
// (gt-i702n5), so the next failure says where the time went, which limit cut it
// and the pressure it ran under. A read that succeeds logs nothing.
func (d *Daemon) readNodeDisk(ctx context.Context, kubeconfig, kubeContext, name string) (hostNodeDisk, error) {
	start := d.clk().Now()
	runCtx, cancel := d.hostNodeReadContext(ctx)
	defer cancel()
	summary, _, err := d.ciCacheTrimKubectlRun(runCtx, kubeconfig, kubeContext,
		"get", "--raw", "/api/v1/nodes/"+name+"/proxy/stats/summary")
	if err == nil {
		disk, parseErr := parseNodeStatsImageFs(summary)
		if parseErr == nil {
			return disk, nil
		}
		err = parseErr
	} else {
		err = fmt.Errorf("reading the stats summary: %w", err)
	}
	d.logger.Printf("control node disk %s: the summary read failed after %s (bound: %s, cpu_psi=%s)",
		name, d.clk().Now().Sub(start), nodeDiskReadBound(ctx, runCtx), d.specDispatchCPUPSI())
	return hostNodeDisk{}, err
}

// readPodRootDisk reads the pod's own root as the control node's image
// filesystem, for the one-node cluster the daemon pod runs in (gt-bzlk5g).
// nodeDiskSpace replaces util.GetDiskSpace in a test; nil reads the host
// filesystem. A read that fails logs one line naming the node and returns the
// error, and is never retried through the summary.
func (d *Daemon) readPodRootDisk(name string) (hostNodeDisk, error) {
	space := d.nodeDiskSpace
	if space == nil {
		space = util.GetDiskSpace
	}
	disk, err := podRootDisk(name, space)
	if err != nil {
		d.logger.Printf("control node disk %s: the pod root read failed: %v", name, err)
		return hostNodeDisk{}, err
	}
	return disk, nil
}

// nodeDiskReadBound names the bound that ended a failed node disk read: the
// tick deadline when the caller's context is done, else the read's, else
// neither. The tick is checked first because the run's context derives from it,
// so a tick deadline leaves both done (gt-6sjv94).
func nodeDiskReadBound(tick, read context.Context) string {
	if tick.Err() != nil {
		return "tick deadline"
	}
	if read.Err() != nil {
		return "read deadline"
	}
	return "neither"
}

// hostNodeReadContext bounds one kubectl run of the node-disk read with its own
// attentionHostProbeTimeout from parent. One deadline per run, never one shared
// across the nodes: a node that hangs cannot spend the budget of the nodes read
// after it (gt-x1po96). hostNodeReadContextFn replaces it in a test.
func (d *Daemon) hostNodeReadContext(parent context.Context) (context.Context, context.CancelFunc) {
	if d.hostNodeReadContextFn != nil {
		return d.hostNodeReadContextFn(parent)
	}
	return context.WithTimeout(parent, attentionHostProbeTimeout)
}
