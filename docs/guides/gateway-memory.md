# Recording the OpenShell gateway's memory

The gateway OOM-killed at its 1 GiB container limit on 2026-12-12, and nothing
recorded its memory: the gateway publishes no memory metric, and the daemon pod
has no route to its cgroup in the sandbox cluster (gt-3ht5y7). The launchd job
`com.gastown.gateway-mem` runs `gt-gateway-mem` every 60 seconds: it finds the
gateway pod through the `colima-gt-sbx` docker context, reads `memory.current`,
`memory.peak` and `memory.max` from its cgroup scope, and appends two rows to
the Mac's `~/gt/.runtime/metrics/resources/<UTC date>.jsonl`.

The daemon pod's copy of the rows is not fed: the pod reads its own town root on
the `town-state` claim, which this job never writes (see
[the town-state claim](../state-and-secrets.md#the-town-state-claim)).

Installing the job is an overseer step, not a seat's: the Mac has `plutil` and
`launchctl`, and a seat has neither. The template,
`deploy/launchd/com.gastown.gateway-mem.plist`, sits in the gastown checkout;
`/Users/__USER__` in it is the installing user's home, replaced when the `sed`
line copies it to `~/Library/LaunchAgents/`. Run the steps from that checkout,
in one shell, where `&&` stops the chain at the first failure.

```bash
go build -o ~/.local/bin/gt-gateway-mem ./cmd/gt-gateway-mem &&
mkdir -p ~/gt/.runtime/metrics &&
sed "s|/Users/__USER__|$HOME|g" deploy/launchd/com.gastown.gateway-mem.plist \
  > ~/Library/LaunchAgents/com.gastown.gateway-mem.plist &&
plutil -lint ~/Library/LaunchAgents/com.gastown.gateway-mem.plist &&
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.gastown.gateway-mem.plist
```

`mkdir -p ~/gt/.runtime/metrics` comes before the bootstrap because launchd
opens the job's stdout and stderr paths before the command runs and does not
create their parent directory. `plutil -lint` checks the installed copy, the
file launchd reads.

A failing run writes one line, `gt-gateway-mem: <step>: <error>` with the step
`read`, `parse` or `append`, to `~/gt/.runtime/metrics/gateway-mem.err`.

To read a row, take the newest rows whose component is `gateway` and
`gateway-peak` from the day file, and compare `mem_bytes` against
`mem_limit_bytes`:

```bash
jq -c 'select(.component == "gateway" or .component == "gateway-peak")' \
  ~/gt/.runtime/metrics/resources/$(date -u +%F).jsonl | tail -2
```

The `gateway` row samples `memory.current`; `gateway-peak` is the container's
`memory.peak` since it started, so a peak near `mem_limit_bytes` is the limit
being reached.
