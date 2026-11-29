# The Forgejo server

Read this before applying, rebuilding or restoring the control cluster's Forgejo
server. Its manifest is
[deploy/k8s/forgejo-server/server.yaml](../../deploy/k8s/forgejo-server/server.yaml).
What tolerates the disk-pressure taint is in
[control-cluster-disk.md](control-cluster-disk.md).

## The manifest is a template

Only the overseer applies the server, and never as the file stands: the file
names the database host with the placeholder `CONTROL_PLANE_HOST`. Render it
with the environment's hosts file:

    go run ./cmd/render-services --forgejo-server deploy/k8s/values/<env>/hosts.yaml > <output>

The render fills the host from the hosts file's `control_plane_host` (gt-gifs81).
Write the output outside the repository and apply that file, so the applied
manifest names the environment and the repository keeps only the template.

## What the manifest does not hold

- The database password: Secret `pg`, key `PASSWD`, made by hand.
- The PostgreSQL server: it runs at the hosts file's `control_plane_host`, port
  5442.
- The repository data: it lives in the volume of the claim `data`.

## The data

The data comes back from a Forgejo dump, the nightly backup on the Mac. A plain
`psql` load does not restore that dump. The working recipe is bead
claude-wkb.5's, and its steps are under "Restoring a Forgejo dump" in
[the runbook](../forgejo-runbook.md#restoring-a-forgejo-dump).

The overseer sets the claim's volume to `Retain`. Deleting or replacing the
claim is never a step: the volume holds every repository.

## Rebuilding

The Deployment's strategy is `Recreate`, so any pod template change is an
outage: the old pod is gone before the new one starts. After an apply,
`gt town cluster drift` reports each difference between the live objects and the
manifest and applies nothing.
