# Heartbeats

Gas Town has one heartbeat store that feeds a supervision decision: the session
heartbeat.

- **Written by:** `gt heartbeat [--state=working|idle|exiting|stuck]`
  (`polecat.TouchSessionHeartbeatWithState`, `internal/cmd/heartbeat.go`). It
  needs `GT_SESSION`.
- **Read by:** the daemon's `patrol_scan` tick, which reads the self-reported
  state instead of inferring liveness from timers (ZFC: gt-3vr5). A polecat
  whose heartbeat says `stuck` or a fresh `exiting` is never restarted
  ([ADR 0005](../adr/0005-patrol-scan-tick.md)). A read that fails is Unknown,
  and nothing acts on Unknown (ADR 0005, "Every read that fails is Unknown").

An older second store, a `heartbeat:<EPOCH>` label on the agent bead written by
`gt mol await-signal`, is gone: nothing writes or reads it.

## Rules of thumb

- Polecats refresh the session heartbeat with `gt heartbeat`.
- Monitoring never declares an agent stuck from a heartbeat alone. Liveness is
  measured by change, not by elapsed time
  ([ADR 0003](../adr/0003-one-supervisor-no-idle-llm.md)); a live session with a
  stale heartbeat is a heartbeat-write divergence (hq-qxl9), not a stuck agent.
