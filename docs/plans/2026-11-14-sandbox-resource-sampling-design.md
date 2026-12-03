> Status: historical (2026-11). Mostly shipped under gt-mqr10k; the code is `internal/resourcesampler/` (`sandbox_source.go`, `sandbox_vm_source.go`, `seat_peak.go`) and the daemon's `sandbox_sampler` patrol. Those files cite this page by path. Not maintained.

# The sandbox cluster's CPU and memory in town history

## Problem

The resource sampler recorded one source, `host`, and in the daemon pod that reads the pod's own process table, so the cluster where the polecats run was unmeasured: the snapshot's `polecat_vm_cores` and `docker_vm_cores` were null and nothing carried the `gt-sbx` VM's CPU pressure. A missing source is a series that does not exist, not a series that reads zero (the snapshot turns each resources component into `res_<class>_<component>_*` columns).

## What a pod can reach (the finding)

- **Per seat: reachable with no new access.** The gateway relay works, so `openshell sandbox exec -n <sandbox> -- cat <file>` reads the seat's cgroup: `cpu.stat`, `memory.current`, `memory.max`, `cpu.pressure`, `memory.pressure` (`memory.peak` is read once, at the seat's end, see B6). CPU is the delta of `usage_usec` as a percent of one core.
- **Node via `kubectl top node`: not reachable.** The pod has no route to the gt-sbx API server (only the gateway port is published), no credential and no metrics read grant; each is an operator step.
- **VM: not reachable from the pod's own tools.** Its `/proc/pressure/cpu` and `/proc/loadavg` are readable only inside or on the VM.

## Row shape

One `Row` per entity, reusing the host sampler's row with new fields appended after `workspace`: `cluster`, `pressure_cpu_some_pct`, `pressure_mem_some_pct`, `pressure_mem_full_pct`, `load1`. Source and class are `sandbox`; the component is `seat` (rig, polecat and bead from the sandbox record, which now carries `work_bead`), `node` or `vm` (name `gt-sbx`).

- Unknown is null, never zero. A reading that failed writes no row for that entity; a seat whose `memory.current` cannot be read is dropped, because `mem_bytes` is not a pointer.
- `cpu_pct` is percent of one core. A node's capacity gets no column (`mem_limit_bytes` is a container's limit). Only PSI's `avg10` is written, not the monotonic `total=`.
- The snapshot rolls each class and component into four columns, so `res_gt-sbx_sandbox_seat_cpu_max` is the busiest seat, not a cluster total; a total is a sum over the raw rows, which mango reads.

## What was built, and what was not

| Piece | State on main (checked 2026-12-02) |
|---|---|
| B1 new `Row` fields | built (`internal/resourcesampler/sampler.go`) |
| B2a `WorkBead` in the sandbox record | built (`internal/session/sandbox_registry.go`) |
| B2 seat source | built (`sandbox_source.go`) |
| B3 its own patrol | built (the `sandbox_sampler` patrol in `internal/daemon`) |
| B4 VM pressure and load | built differently: `sandbox_vm_source.go` reads the VM's `/proc` files through an exec, not through new `hostprobe` fields (`hostprobe.SchemaVersion` is still 3) |
| B5 node rows from `kubectl top node` | not found on main; it needs the operator steps above |
| B6 per-bead peak row | built (`seat_peak.go`: reads `memory.peak` and `cpu.stat` before the gateway deletes the seat's pod) |

## The failure that matters

A seat's pod is deleted when its session ends, so the sampler reads only live seats and the memory peak comes in the last minutes; rows alone understate what a bead cost unless the peak row is written before the delete (B6). A seat whose exec hangs past the tick is skipped. A stopped series leaves no column and no counter, so a follow-up should carry the source's age into the snapshot, as a stale sampler file does for the whole group (not built).

## Not determined at the time

Whether a sandbox pod's `/proc/stat` names its node, which Mac interface the gateway forwarder binds, how the overseer read the VM's pressure by hand, and whether anything still runs `scripts/resource-sampler.py`. None was re-checked.
