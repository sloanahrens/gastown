# The tracker

The tracker is the town's own issue service: `trackerd`, an HTTP API over Postgres. [ADR 0006](../adr/0006-tracker-replaces-dolt-backed-beads.md) says why it exists; read it before changing which store a rig's beads are on.

## Parts

`tracker/` is a nested Go module that imports nothing from gastown outside itself (`tracker/doc.go`, enforced by `tracker/boundary_test.go`).

- `tracker/api`: the wire types of the `/v1` API and the typed error kinds.
- `tracker/store`: the only package that talks to Postgres. It holds the `Store` interface, its pgx implementation and the embedded schema migrations. `tracker/store/storetest` is the in-memory fake.
- `tracker/server`: serves `/v1` with bearer-token auth, error mapping and metrics.
- `tracker/client`: the Go client, with bounded timeouts, capped retries and cursor paging. It is the only tracker package gt links.
- `tracker/migrate`: import, verify and JSONL export between Dolt and the tracker.

The programs are under `tracker/cmd`: `trackerd` (the service), `trackerimport` (copies one rig from Dolt and compares the two), `trackerbackup` (writes a dump), `trackerrestorecheck` (proves a dump restores) and `trackersize` (reports size per id prefix).

gt's side is `internal/beads/trackerclient`, which implements `beads.Client` ([ADR 0001](../adr/0001-cli-only-beads-access.md)), so code written against that interface does not know which store it has.

## How a call is routed

The town's route table, `routes.jsonl` in its beads directory, names each rig's store. `Open` in `internal/beads/backend` reads it: a rig the table does not name, or names with no backend, is on Dolt. A tracker rig never falls back to Dolt; if the tracker cannot be configured, opening the rig fails.

`bd` in the `gt-bd` image is `cmd/bdshim`, with the real bd beside it as `bd.real` (`deploy/bd/Dockerfile.bd`). The rig of a command comes from the bead ids it names, or else from the store of the working directory (`internal/bdshim`):

- A tracker rig's command goes to a verb handler. A verb with no handler is refused, except `cook` and the formula verbs, which need no store and go to `bd.real`.
- Every other command goes to `bd.real`.

While any rig is on the tracker the shim also refuses a flag that picks another store, and it refuses a command that names beads in two stores when one of them is the tracker.

The bd gateway (`cmd/bdgw`, `internal/bdgateway`) gives each call its own `TRACKER_URL` and `TRACKER_TOKEN_FILE`, never the caller's.

A sandbox whose rig is on the tracker gets `TRACKER_URL` and `TRACKER_TOKEN_FILE`, the path of that seat's token file (`internal/session/backend_openshell.go`, `internal/seattoken`). The seat image holds the pinned real bd, not the shim (`internal/polecat/imagectx/bdstage.go`).

`backend.TownConfig` builds a town-side configuration on the town's admin token, never a seat's; `gt reaper` uses it for the admin-only purge (`internal/cmd/reaper.go`).

## Who may do what

A token belongs to one actor and has one of three scopes (`tracker/api/actor.go`):

- `seat`: the issue verbs, as itself. Deleting an issue is not one of them.
- `proxy`: for a process that writes on behalf of others, such as the daemon and the bd gateway. It may act for other authors and passes no admin route.
- `admin`: a proxy's rights plus the admin routes.

A create or an update is recorded under the token's actor. A seat token is refused when it names another author on a comment or a close, and when it forces a close (`tracker/server/routes_write.go`, `routes_links.go`).

The store adds these rules (`tracker/store/postgres_update.go`, `postgres_assign.go`):

- Only the holder of an issue reassigns it, or a `proxy` or `admin` token. Anyone may assign an unheld issue.
- `claim` takes only an unheld issue or one the caller already holds. `release` and `transfer` work only for the holder, whatever the scope.
- A seat token whose actor is not a crew address (`<rig>/crew/<name>`) may not change a description, and may change acceptance criteria only by ticking boxes.

The admin routes set configuration and key-value entries, issue and revoke tokens, purge wisps, export a rig and delete issues (`requireAdmin` in `tracker/server`).
