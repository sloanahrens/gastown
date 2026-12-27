# Forgejo runbook

Read this before provisioning a rig on the local Forgejo, cutting one over or
rolling one back, resyncing Forgejo from GitHub, rotating a bot token, or
acting on a landing failure. It covers the bots, their tokens, their repository
access and the branch protection, the cutover, rollback and break-glass
procedures, and every class of landing failure. The why behind every rule the
provisioner sets is in [forgejo-primary-landing.md](design/forgejo-primary-landing.md);
this page is the operations.

Provision and resync run as Go commands (`cmd/forgejo-provision`,
`cmd/forgejo-resync`) through the auth broker's run act —
`sudo -u gt-forge gt-approve run <rule> -- <its own arguments>`, with the rules
`forgejo-provision-go` and `forgejo-resync-go` (the constants `ProvisionRule`
and `ResyncRule` in `internal/forgejoprov/admintoken.go` are the source of these
names; below, the commands write `<provision rule>` and `<resync rule>`). The
cutover (`cmd/forgejo-cutover`) does not run through the broker: it acts on the
town with the admin token the town holds. The operator installed the broker
programs and pinned their hashes in the broker policy at the 2026-11-11 sitting.
The broker shows the program, its hash, the account, the repositories and the
scopes, asks for `yes` on the terminal, and mints a token scoped to that rule
for the length of the run. Before running one by hand, read
`docs/auth-broker.md` in the devops rig (section 4.5). A command the broker runs
calls the others in process (a resync's restore), so the outer rule's token
covers the whole run.

## What `forgejo-provision` converges

One run creates what is missing and leaves what already matches, so it is safe
to repeat after a partial failure:

- the bot users, one per role (`bot-polecat`, `bot-landing`, `bot-registry` by
  default; `--role viewer` adds the read-only dashboard bot the rig config also
  names), as ordinary accounts with no site-admin rights and a random password
  the command never keeps — a bot signs in by token, never by password;
- one token per bot, written to `~/.config/gt/forgejo-<role>.env`, scoped to
  what that role does: `polecat` `write:repository`; `landing`
  `write:repository,read:user` (it reads its own login); `registry`
  `write:package,read:package` only, which pushes images with no repository
  scope at all; `viewer` `read:repository,read:user,read:package`; `release`
  `write:repository,read:user` with no token here: its token belongs to
  another account. An unknown role is an error, not a default scope. A token
  minted by an earlier version keeps its old scope until `--rotate` replaces
  it;
- for each `--repo OWNER/NAME`, each role's collaborator access, the viewer
  bot's read access, and then the one branch-protection rule the landing path
  depends on. The access comes first on
  purpose: Forgejo drops a `merge_whitelist_usernames` entry for a login that is
  not yet a collaborator with write access, so writing the rule first leaves a
  fresh repo with an empty merge whitelist and nobody, admins included, able to
  merge. `main` refuses a push
  from everyone, admins included, merges only through the landing bot, requires
  the gate and review contexts, and refuses a stale candidate. `main` is the
  only protected branch: Forgejo refuses to delete a branch any protection rule
  matches, admins and the landing bot included, and the worker deletes
  `land/<bead>` after every merge (the API merge does not apply the
  repository's delete-branch-after-merge setting, which only the web UI's merge
  honours). A run reports a `land/*` rule left by an earlier cutover and
  removes it; under `--dry-run` it reports the removal without sending it.
  A protection write whose read-back differs from what was sent exits
  non-zero, so a field Forgejo dropped stops the run instead of leaving a rule
  nobody can merge through.

Run it with `--help` for the flags.

## Before the first run

- Forgejo is up: it runs as pods in the control cluster, namespace `forgejo`;
  `kubectl --context colima-gt-control -n forgejo get pods` shows the server and
  the runner Running. The old compose stack in `~/forgejo` is stopped.
- The broker is installed and its policy holds a `run` rule for the command.
- `curl` is on PATH.

## Provisioning

Bots and tokens are instance-wide; collaborator access and the protection rules
are per repository, so a fresh instance is two commands:

```bash
sudo -u gt-forge gt-approve run <provision rule> --                    # bots and tokens
sudo -u gt-forge gt-approve run <provision rule> -- --repo OWNER/NAME  # one repo's access and rules
```

With `--repo`, each role's bot is granted the access it needs — `write` for
polecat and landing, `read` for viewer, none for registry, which works in the
package registry alone — and the viewer bot is granted its read even when the
run does not name the viewer role, so every repo a run provisions is one the
dashboard's pane can read. The grant is read before it is written and lands
before the protection rule is created or patched, so a second run on unchanged
state sends no write.

The viewer bot is not in the default role list, so on an instance that has no
`bot-viewer` yet a repo run reports a notice instead of the grant, and the pane
names that repo as one it cannot read rather than showing it as a rig with no
landings. One run creates the bot and its token and grants the repo:

```bash
sudo -u gt-forge gt-approve run <provision rule> -- --role viewer --repo OWNER/NAME
```

The release bot's write access on an app repository comes from a run naming
`--role release --skip-tokens`: its token belongs to another account, so the
run mints and revokes none, and naming `release` without `--skip-tokens` is
refused before any request. The repository also gets the workflow-file hook
list entry and the closed `main` rule like any rig repository, and a second run
sends no write. No `v*` tag rule is made here: forgejo-protect (devops) makes
it, reading its repositories from the app registry.

```bash
sudo -u gt-forge gt-approve run <provision rule> -- --role release --skip-tokens --repo OWNER/NAME
```

`--dry-run` reads the live state and prints what it would write without
sending a write. Expect one line per action, then `dry run: no write was sent`;
a real run ends with `provisioning complete`, and a second real run reports the
users, token files, access and rules it found already in place.

The bot logins and gate workflow a rig uses are its operator-only
`merge_queue.forgejo` settings; the flags here must carry the same values, and
a renamed workflow means re-running with the new context.

No stream ever shows a token value. Each minted token is written only to its
role's env file, mode 600, in this shape:

```
FORGEJO_URL=http://127.0.0.1:3000
FORGEJO_USER=bot-landing
FORGEJO_TOKEN=<the value>
TOKEN_NAME=gt-provision
```

`internal/forgejo` reads the `FORGEJO_TOKEN` line and refuses a file any group
or other user can read. `TOKEN_NAME` names the token the value belongs to; a
file minted before that line existed has none. A token never belongs in a
rig's committed settings or in `settings/config.json`: the config names the
role, the client reads the file.

## After the bots exist

The gate workflow lives in the rig repo, and connecting the rig to GitHub — a
promotion by default, a push mirror with `--mirror` — is the cutover's work
(below). The protection rule names the workflow's context, so a renamed job
orphans the requirement: re-running the provisioner with the new context is
what reports the mismatch.

Verify in the web UI under Repository → Settings → Branches, and under Site
administration → User accounts.

## Per-rig facts

Each rig's cutover needs its GitHub repo, its gate command and the facts that
change the procedure:

| Rig | GitHub repo | Gate command | Facts that matter |
|-----|-------------|--------------|-------------------|
| mango | `mango` | `make gate` | cut over; no deploy possible |
| beads | `beads`, a public fork of `gastownhall/beads` | `make gate` | cut over and parked on demand; Actions disabled; 18 upstream workflows |
| om | `organic-mechanic` | `make gate` | Go 1.27; a self-hosted GitHub runner as a launchd service — stop it, keep it installed; 5 branches |
| hm | `history-man` | `make lint test` (no `gate` target) | Go 1.27; shellcheck in lint; its landing gate starts containers, so the probe must confirm Docker access works for the unprivileged `ci` user or that those tests skip; a self-hosted GitHub runner; 3 branches |
| gastown | `gastown` (public) | `make lint-tools`, then `make gate` | the gate workflow is already on `main`; about 170 branches to import; its `ci.yml` runs on a GitHub-hosted runner — disable it; it lands through Forgejo like the other rigs; its break-glass is the resync procedure below, which has not been rehearsed on gastown, and there is no rollback to a local gate |

Every rig's precondition is the same: its gate workflow is on GitHub `main`
(landed through the old path first, so Forgejo never falls back to
`.github/workflows`), the probe is green, every GitHub ref is imported, the
operator has approved the cutover's deploy key (the promote key by default, the
mirror's with `--mirror`), and the operator has decided what to do with GitHub
Actions. The runner image in `~/forgejo/runner-image` is
part of it: Go 1.27.1, Node 22, jq, shellcheck, lsof, procps, dolt, the Docker
CLI, an unprivileged `ci` user, job containers started with `--init`, and Go
and npm cache volumes.

## When a landing fails

Every landing outcome belongs to one class, and the class decides who acts:

| Class | Meaning | The system | The operator |
|-------|---------|------------|--------------|
| Work | the change caused a red | reworks the bead to the polecat with the failure excerpt | nothing |
| Infrastructure | the runner, Forgejo, Docker or the network failed | announces on the bead and escalates at the first failure, then parks the bead: no retry until the cause is fixed and the daemon restarts, or the bead is labeled gt:landing-retry | fix the machinery; watch the alert |
| Policy | `om` rejected, a forged status, a refused merge | escalates to the overseer with the `gt:needs-overseer` label (the old `gt:needs-human` label still holds until it is retired) | decide |
| Operator | cutover, config, mirror or image | nothing automatic | run the procedure on this page |

The failures seen on the live rigs so far, each closed or ticketed:

| Failure | Class | The system | The operator |
|---------|-------|------------|--------------|
| CI red on a test the change touches | Work | reworks with the failure excerpt (gt-fn9e6.25) | nothing |
| CI red on a test that passes on a second run (a flake) | Work | reworks too: the Forgejo path reruns nothing, so a flaky test is fixed before its bead can land (zero flake tolerance, gt-ao0rg) | nothing |
| CI red on an unrelated test because the runner image is wrong (a missing tool, Go skew) | Operator | reads it as a work red — a user step ran, so the log carries no infrastructure signature | the polecat escalates; fix the image, then `gt land requeue <bead> --reason "<why>"` |
| A job container had no init, so zombies broke a process-kill test | Operator | — | start job containers with `--init` |
| A run was cancelled | Infrastructure | reads the run status as infrastructure, not a red (gt-fn9e6.16), and retries | watch the alert |
| A job failed before any user step ran (image pull, container start) | Infrastructure | matches the start-failure signature — no `Run Main` marker in the job log (gt-fn9e6.30) — and retries | fix the machinery; watch the alert |
| The runner is offline or lost, so no status arrives within the CI wait | Infrastructure | reads the missing status as CI silence and retries | bring the runner back |
| Forgejo is unreachable | Infrastructure | the worker backs off; `gt done` fails closed and the polecat's session stays up | bring Forgejo back |
| The landing deadline is exceeded | Infrastructure | reads the deadline as infrastructure, not a rejection | fix the machinery |
| Three consecutive infrastructure failures | Policy | escalates to a human | decide |
| `om / review` rejects | Policy | reworks to the polecat, or escalates when the rejection is not a rework | decide |
| A forged status | Policy | refuses with a `forged_status` rejection and escalates | decide |
| A merge is refused (405) | Policy | refuses with a `merge_refused` rejection and escalates | decide |
| The branch is outdated (409) | — | rebuilds the candidate and retries | nothing |
| A rejected head cannot be resubmitted (`gt done` ends `DONE_CLOSE_SKIPPED`) | Operator | `gt done` stands down and says why (gt-3e1z4) | `gt land requeue <bead> --reason "<why>"` |
| A push to Forgejo has no git credentials | Operator | — | install the role-keyed credential helper (`~/forgejo/README.md`) |
| The mirror prunes a GitHub-only ref | Operator | — | import every GitHub ref before the mirror exists (see "Cutting a rig over") |
| A protected branch cannot be deleted | Operator | — | only `main` is protected (gt-fn9e6.21) |
| The dashboard's Forgejo pane names a rig repo it cannot read | Operator | reads that repo's landings not at all, and says so in the panel instead of looking quiet (gt-faml5) | `sudo -u gt-forge gt-approve run <provision rule> -- --role viewer --repo OWNER/NAME` |
| Provisioning a fresh repo never converges | Operator | — | the collaborator grant lands before the rule (gt-fn9e6.23) |
| The startup context check alarms after a restart | Operator | raises `landing-forgejo-context:<rig>` | `gt escalate clear --fingerprint landing-forgejo-context:<rig>` once the landing is known good (gt-fn9e6.24) |
| A rig's new Forgejo block is read only at daemon start | Operator | — | restart the daemon when no landing is in flight (see "Cutting a rig over") |
| GitHub `main` is not an ancestor of the green commit that wanted promoting | Operator | leaves GitHub alone and raises `landing-promote-diverged:<rig>` | reconcile GitHub `main` with Forgejo's, then `gt escalate clear --fingerprint landing-promote-diverged:<rig>` (gt-fn9e6.37) |

## Cutting a rig over

Before a rig's cutover its gate workflow is on the GitHub `main` — landed
through the old path first, so Forgejo never falls back to
`.github/workflows` — and its runner image can run that gate.

There is no standing `forgejo-probe-go` rule. A probe rule is an ordinary
per-rig rule, added at a sitting only when that rig is about to be cut over and
removed when the probing is over (dv-vjcd.2, devops repo).

To prove the gate before a cutover, ask the overseer for that rig's rule and run
`sudo -u gt-forge gt-approve run forgejo-probe-go -- <rig> --repo OWNER/NAME`,
which proves the last of those before anything changes: it clones the rig's
GitHub `main`, pushes it to the rig's Forgejo copy as `land/probe-<rig>` from a
throwaway worktree of the rig's own repository — the same push the landing
worker makes, done by hand, so the rig's pre-push hook runs and a hook that refuses
`land/*` fails the probe rather than a later landing — then waits for the real
gate status and requires green; the branch and the worktree are deleted on every
path, red, timed out or green.
The landing worker's own pushes run hook-free (see the header of `.githooks/pre-push`);
polecat and crew pushes keep the fence, and Forgejo protects the target.
`--town-root` says which town holds the rig; where that repository is absent the
probe pushes from the clone instead, warns that the hooks were not exercised and
exits 3, which the cutover reads as not green. The cutover runs the probe in
process and refuses unless it is green, so a cutover that starts is one the real
runner has already passed. A green probe records itself at
`~/.config/gt/probe-<rig>.record`, mode 600: key=value lines naming the rig, the
repository, the probed commit, the context, the verdict and
the time, with `epoch=` as the Unix time of the run in seconds and each green run
overwriting the last. A `--dry-run` writes no record, so it prints the probe
instead of running it.

`forgejo-cutover <rig> --repo OWNER/NAME` runs the procedure directly, with no
broker run. It reads `FORGEJO_ADMIN_TOKEN` from the environment, or from the
file named by `--admin-token-file` when the environment has none. `--help` lists
the flags, and the `forgejocut` package comment gives the order and the reason
for each step. It refuses while a `gt:ready-to-land` bead
is queued. `--dry-run` prints every command and writes nothing.

The Go port of step 5 (`internal/forgejocut`, gt-tpg0p.48) repoints `origin` in the
rig's bare repository and in every crew clone, then sets
`registry.rigs.<rig>.git_url` in `mayor/town.json`. It is the live step of the
cutover: run it only after the promote key exists and the first L3 checks have
passed, never from a landing. Each repoint logs the origin it replaced, and the
undo for one directory is `git -C <dir> remote set-url origin <old url>`. Before
`town.json` changes it is copied to `town.json.bak-<yyyymmdd-hhmmss>`, and the
undo is copying that file back over `town.json`; a `git_url` that already matches
is left alone and gets no backup.

Step 6 in Go (`WriteSettings`, same package and same status) sets
`merge_queue.forgejo` in the rig's `settings/config.json`: the Forgejo URL, the
gate workflow, one bot login per role, and the promote target and key file. Every
other key keeps its place; a block that already means the same thing is left
alone with no backup; a missing file is created with its type and version. The
file is copied to `config.json.bak-<yyyymmdd-hhmmss>` first, and the undo is
copying that backup back over `config.json`. It is a live step on the same terms as
the repoint above, since the daemon reads the block at start.

When the rig's credential-helper hostname is not the admin base — the usual
case, since it is the form every rig remote carries — pass `--forgejo-url` that
hostname form. It is what lands in the remotes, `town.json` and the rig block;
the command's own git work rides the admin base instead, because it runs before
the bots have access, so leaving the flag off writes an admin URL the bots
cannot use.

By default the cutover promotes: it mints an ed25519 keypair under the config
dir (`promote-<rig>.key`, mode 600, reused on a second run and never printed)
and writes `promote_target` and `promote_key_file` into the rig block, so a
green main verdict fast-forwards GitHub `main` through `internal/promote`
instead of a mirror that pushes every commit before the slow tiers. With
`--mirror` it creates the push mirror instead, which carries no branch filter on
purpose: Forgejo then pushes every ref and prunes every GitHub ref it does not
hold, which is why the import step runs first and why skipping it loses
GitHub-only branches. It syncs on commit and every 10 minutes, and GitHub keeps
a ref Forgejo has deleted until that next sync.

A rig that promotes has no push mirror for `main`: GitHub's `main` is advanced
only by the promotion in `internal/promote`, which pushes the green commit as
`<commit>:refs/heads/main` and only when that is a fast-forward. Promotion rides
the two checks that call a commit green — the green post-land verdict at the
landed commit (`internal/landworker`) and a scheduled sweep that covered every
tier green (`internal/daemon`) — so GitHub's `main` is a commit Gas Town's own
checks called good, never one pushed ahead of them. A target whose `main` is not
an ancestor of the green commit is left alone and raises
`landing-promote-diverged:<rig>`; before reconciling the two, read the
divergence row in "When a landing fails".

### Promoting a commit on demand

`gt promote --rig <rig> --sha <commit>` advances a rig's GitHub `main` to one
commit through the same owner, lock and record as the two promotions above, for
a caller whose green commit Gas Town never verdicts; `gt promote --help` holds
its exit codes and what it refuses. It refuses a commit that is not on the rig's
Forgejo `main`, and for a rig the town's tier sweep covers it takes only the
commit of the sweep's last fully green cycle — no commit at all while the sweep
has no green cycle on record. A rig the sweep does not cover is promoted as the
caller asks, green or not: there the caller must have the green verdict first.

The `app-promote` script plugin calls it for the app rigs: it promotes the
commit of the newest release proved on prod, so GitHub's `main` follows prod and
never leads it (dv-jokk). Before installing it or adding a rig to it, read
`plugins/app-promote/README.md`; the rig list it reads is beside it, in
`rigs.conf`, and `plugin.md` defines the gate. Use the command by hand to retry one of those promotions after a
failure, and to prove a rig's deploy key and target before the plugin is
installed.

Four things stay with the operator, and the command prints them at the end:

- the `gh repo deploy-key add` command for the cutover's deploy key — the
  promote key's public half by default, the mirror's key with `--mirror`. The
  command mints the promote keypair itself; Forgejo mints a new keypair per
  mirror and offers no API to replace one. Either key goes on GitHub by hand,
  and until it is there a promotion cannot push and the mirror syncs nothing;
- GitHub Actions disabled on the GitHub repo — the command prints the exact
  command, `gh api --method PUT repos/OWNER/NAME/actions/permissions -F
  enabled=false`. It must be `-F` (the value is typed) and not `-f` (which sends
  a string), or GitHub answers 422;
- any self-hosted GitHub runner for it stopped, not removed;
- the gate workflow unchanged in the Forgejo copy.

Then prove the connection: with the default, the rig's next green main verdict
advances GitHub `main`; with `--mirror`, the mirror's first sync and the rig's
next landing, after which the rig's GitHub-only workflows, if any remain, can
go.

The daemon reads a rig's Forgejo block only at start, so a cutover restarts it
(`gt daemon restart`) — but only when no landing is in flight. Restarting over
a queued landing drops it; repointing a remote mid-landing is safe.

Then watch the first landing: `ci / gate (push)` green with no user creator,
the PR merged by `bot-landing` as a fast-forward whose commit is the candidate,
`om / review` created by the same bot, and Forgejo `main` equal to GitHub
`main`.

Every file the command edits is copied to a dated `.bak-` sibling first — a
`--dry-run` prints the copy it would make and leaves none — and a second run
over converged state reports each step as already converged and writes nothing.

## No rollback to a local gate

There is no rollback. Removing a rig's `merge_queue.forgejo` block leaves it
with no landing path at all: the local gate and the force-with-lease push to
the target were removed once every rig was cut over (gt-fn9e6.32), and the
landing worker now refuses to run for a rig without the block. Treat a broken
Forgejo path as something to repair, not something to route around.

Two failures that used to be rollback triggers have their own moves:

- **Forgejo or the runner has been down with landings queued.** The worker
  backs off and retries; the `landing-stuck:<rig>` and CI-silence escalations
  say so. Look for a down, busy or hung runner.
- **GitHub and Forgejo have diverged.** This is what the resync below is for.

## Resyncing and break-glass

`sudo -u gt-forge gt-approve run <resync rule> -- OWNER/NAME` makes a Forgejo
repository's refs match GitHub's and restores `main` protection. Two uses:

- **GitHub moved while Forgejo was unreachable.** Forgejo can fall behind the
  promoted GitHub `main`, and a rig cannot land again until the two agree.
- **Break-glass.** When the Forgejo landing path itself is broken, the fix
  cannot land through it. Push the fix to the rig's GitHub repository, then
  resync, and the fix becomes Forgejo's `main`.

`main` refuses every push, admins included, so nothing is pushed to Forgejo
directly. The command lifts the `main` rule (backing it up first), pushes every
GitHub ref to Forgejo with `--prune`, and restores the rule by re-running the
provisioner for the repository inside the same broker run. The restore runs from
an exit trap, so a push that fails still leaves `main` protected. `--dry-run`
prints every step and writes nothing.

gastown lands through Forgejo like every other rig, and its break-glass is the
resync procedure above rather than a separate one. It has not been rehearsed on
gastown itself, which hosts the worker, so on gastown the resync is the first
move when the Forgejo path breaks.

## Rotating a token

A token's value is returned once, at creation. A lost or leaked token is
replaced, never recovered:

```bash
sudo -u gt-forge gt-approve run <provision rule> -- --rotate
```

Rotation revokes the token the file's `TOKEN_NAME` line names (or, for a file
without that line, the token named by `--token-name`) and mints a replacement
into the same file. Any other live token of the role is listed on stderr with
its name, and is left for an operator to revoke in the web UI. Nothing else needs the value copied anywhere — every
consumer reads the file — but a process that read it before the rotation holds
the revoked value until it restarts.

## Troubleshooting

| Symptom | Cause and fix |
|---------|---------------|
| `the admin token cannot mint a token for <bot>` | The run rule's account lacks site-admin rights. `POST /users/{name}/tokens` wants HttpBasic auth by design, so only a site-admin token on the `/admin/users/{name}/tokens` route can mint for another account. |
| `the rule exists but Forgejo did not resolve its name` | Forgejo resolves a rule name through the URL path, so a name holding `/` is sent encoded. Set the rule by hand under Settings → Branches, then re-run. |
| `the repository is not on <api>` | The repo does not exist on this Forgejo, or the run rule's token cannot see it. Check `--api-url`, the repository owner, and the repositories the rule names. |
| `the write for main on <repo> did not take` | Forgejo accepted the request but its response omitted a field the run sent — commonly a `merge_whitelist_usernames` entry for a login that is not a collaborator with write access. The run exits non-zero and leaves the rule as Forgejo stored it. Grant the named login access (a normal `--repo` run does this for the roles it provisions) and re-run. |
| A bot's push is refused | It is not a collaborator with write access, or the protection rule does not list it. Check both. |
| `token file ... is mode ...; it must be 600`, from the client | The file lost its mode. The command restores 600 on the next run. |

## Restoring a Forgejo dump

The restore below was rehearsed against the nightly archive written on
2026-11-18, into a scratch pair. It restores the dump; it does not rehearse the
cluster volume. That archive predates the bundle layout: restore it with the
steps below, skipping "The bundle layout". The bundle layout was rehearsed on
2026-11-28, with the corrections and the push check under "The bundle layout"
and "What a good restore shows".

The nightly host job runs the dump inside the forgejo pod and writes
`forgejo-dump-<ts>.tar.gz`. Before the switch the archive holds `app.ini`, the
repositories, the data directory and `forgejo-db.sql`. After the switch it holds
`app.ini`, the data directory and `forgejo-db.sql`, and no repositories or
package data; beside it, `forgejo-repos-<ts>/` holds `manifest.json`,
`<owner>/<name>.bundle` for each non-empty repository and
`<owner>/<name>.config.tar.gz` (that repository's git config and `hooks/`) for
every repository. Treat either archive as sensitive as the live data. `app.ini`
in a standard Forgejo configuration holds the application secrets; the
rehearsal did not read those values.

Find the SQL entry from the archive's listing rather than by extracting the
rest. The listing ran:

```bash
tar tzf forgejo-dump-<ts>.tar.gz | grep -a -m1 -n -E 'forgejo-db|gitea-db|\.sql'
```

It found `781:forgejo-db.sql` in 19 s. The grep stops at the first match, but tar
still decompresses everything before that entry; the whole archive was never
listed.

Restore into a scratch PostgreSQL 17 and a scratch Forgejo at the version the
archive was taken from (17.0.5 after the upgrade; 16.0.5 before), never into
the live pair. Put the scratch pair on a network with no route out, and run
Forgejo with mirrors, cron, Actions, mail and SSH off.

### The bundle layout

Rehearsed on 2026-11-28. The archive came from `gt-mac-watch forgejo-backup`
run from devops 323498d3, and the scratch pair was PostgreSQL 17.11 and
Forgejo 16.0.5 on a network with no route out, with mirrors, cron, Actions,
mail and SSH off. Load the database as "The database" describes below, then
restore the repositories from `forgejo-repos-<ts>/`, in this order:

1. Clone each bundle: `git clone --mirror <bundle>
   <repositories>/<owner>/<name>.git`.
2. Initialize each repository the manifest marks empty: `git init --bare
   <repositories>/<owner>/<name>.git`.
3. Extract each settings archive into its repository:
   `tar -xzf <archive> -C <repositories>/<owner>/<name>.git`, which replaces
   the `config` the clone wrote.
4. Regenerate the hooks: `forgejo admin regenerate hooks`.

The trial's database load gave the same counts as "The database" below (19 then
388 expected errors, 128 of 128 tables, 0 data errors) in 435 s at load about
28. It then restored 15 repositories this way in 24 s, and every restored
`config` equalled its archive.

Two corrections came out of the trial. Both apply to every restore:

- Extract and copy the data tree without a restrictive umask. The hook list
  files must stay mode 644 and the hooks 755, or pushes are refused.
- Do not run Forgejo from a macOS bind mount; use a docker volume. On the bind
  mount `test -x` answers yes for a 644 file, so pre-receive refuses every
  push.

A restored `config` can hold mirror remotes and their credentials: treat the
restored set as sensitive. The no-route-out rule above for the scratch pair
applies.

### The database

A plain `psql < forgejo-db.sql` does not restore the dump because the file
creates tables and inserts rows in alphabetical order, so a table with a foreign
key to one created later (`repository`, `user` and others) cannot be created.
Rehearsed, with `ON_ERROR_STOP=1` the load stopped after 2 s at its first error
`relation "public.repository" does not exist`; without it one pass over the whole
file reported 63 errors all of the kind `relation ... does not exist`; and with
the CREATE lines already run twice, the INSERT lines run without
`session_replication_role = replica` reported 39 errors. Load it in two passes.
Put every line that starts with CREATE in one file and run that file twice: the
first pass creates what it can and reports the `does not exist` errors, and the
second creates the tables those errors left out. Put every line that starts with
INSERT INTO or SELECT in another file and run it once, as a superuser role (the
rehearsal role was a superuser, and that the setting needs a superuser is
expected, not tested), with `SET session_replication_role = replica;` as its
first statement so the INSERTs load without the foreign-key checks:

```bash
grep '^CREATE' forgejo-db.sql > create.sql
grep -E '^(INSERT INTO|SELECT)' forgejo-db.sql > data.sql
psql -d <scratch-db> -U <superuser> -f create.sql
psql -d <scratch-db> -U <superuser> -f create.sql
{ echo 'SET session_replication_role = replica;'; cat data.sql; } |
  psql -d <scratch-db> -U <superuser>
```

Neither create pass sets `ON_ERROR_STOP`; a whole-file load with it stopped at
the first error (above); on the create file alone the first pass is expected to
stop at its first `does not exist` error and the second at its first
`already exists`, which was not run. A good first create pass reports only
`relation "..." does not exist` errors (19 here), a good second pass reports only
`relation "..." already exists` errors (388 here) and NOTICEs, the table count
then equals the number of CREATE TABLE lines in the create file (128 here), and
the data pass, run without ON_ERROR_STOP, reported 0 errors and one setval result
per SELECT line (116 here). The 2026-11-28 rehearsal did not record the data
pass's exit status. Add `-v ON_ERROR_STOP=1` to stop at the first data error:
the 2026-12-23 restore ran with it and reported no error (see "From the
off-site copy" below).

Do not run the whole file twice instead: a table with no primary key then loads
its rows twice (`forgejo_sem_ver` showed 2).

The dump omits the `forgejo_version` and `forgejo_migration` tables. Forgejo
16.0.5 recreated both at start, with 1 and 39 rows, equal to live.

### What a good restore shows

`healthz` passes, every repository clones over HTTP with `--mirror`, and the
ref counts equal the live ones, except in what moved since the dump.

The 2026-11-28 bundle-layout trial also passed a push: with the hooks running,
a push to a restored repository was accepted. Its `healthz`, its 15 of 15 HTTP
clones and its ref counts met the checks above, except for one repository that
took landings after the dump.

### From the off-site copy (rehearsed 2026-12-23)

Source: the two objects under `forgejo/<date>/` in the backup bucket, about
1.1 GB; the download took 18 s. Compare each file's size and crc32c with its
object's.

Restore of the database and repositories into a scratch PostgreSQL 17.11 and
Forgejo 16.0.5 took 21 min 19 s, of which the data load was 965 s. The data
pass ran with `ON_ERROR_STOP=1` and no error. 18 repositories were cloned,
passed fsck and matched their bundles. A push ran the post-receive hook. Branch
protection counts equaled the dump's.

Rebuild of `gastown-polecat` from the restored bundles took 5 min 32 s. The town
registry is assumed lost: set `POLE_DOCKER_CLI_IMAGE` to
`templates.SweepDockerUpstreamImage` (the 2026-12-23 run substituted the same
index by hand, before that variable existed), and redirect
`http://forgejo:3000/` to the restored bundles with a git `url.insteadOf`, or
the build reads the live Forgejo.

Not proven: package data (no copy yet; dv-nzzoq and its chain), every other
image, the Go module packages, the data volume, Actions history, SSH.

What comes back how:

- `mango/engine`, `mango/ui`, `people-eater/app`, `fractals-nextjs/app` and `arkansas-beaver-committee/app` images: rebuilt from source (not proven).
- The bare `mango` image: covered by the second copy (dv-nzzoq).
- Actions history, logs and artifacts, and the rest of the data directory: in the nightly dump, not yet checked after a restore; the restore onto a cluster volume is not rehearsed (gt-ovv71i).
- SSH: the dump holds no `data/ssh`, so host keys would be new (same bead).

Where the live database is (read 2026-12-24): the cluster's Forgejo uses PostgreSQL in the Mac container `forgejo-db-1` (app.ini `HOST` `host.lima.internal:5442`, volume `forgejo_pgdata` on Docker Desktop), left from `~/forgejo/compose.yml`. Treat it as live: never run `docker compose down -v` or a Docker Desktop reset there, and do not `docker compose up` the whole file, which also defines a second Forgejo server.

### Timings, 2026-11-18

| Step | Time |
|------|------|
| SQL entry found in the archive listing | 19 s |
| Extract | 35 s |
| Database load (CREATE lines twice, then data once, no ON_ERROR_STOP) | 94 s |
| Forgejo ready | about 9 s |
| 14 repositories cloned over HTTP | 37 s |

### Not verified

- Pulling a container image from the restored registry.
- Actions run history and logs.
- Restoring the Forgejo data volume itself: the rehearsal restored the dump, not
  the volume. SSH went untested too.
- Loading into a host PostgreSQL server: the rehearsal used a container with
  PostgreSQL 17.11.
- A non-superuser load role.
- Other Forgejo versions: the split assumes one statement per line.
- Restore time from a cold cache.
- The whole-archive listing.
- The commands as written: the code block uses `-f` and `grep '^CREATE'` where
  the rehearsal used stdin, `-q` and `grep -E '^CREATE '`, equivalent on this
  dump and not run as written.

## Upgrading Forgejo

What the 16.0.5 to 17.0.5 upgrade on 2026-12-26 taught. Read it before any Forgejo upgrade.

### Drain

- The dispatch hold does not stop a roll or a tier sweep. Set the roll hold
  first: `gt update hold --reason "<which upgrade and why>"`, as in [the update guide](guides/gt-update.md#holding-rolls-for-a-sitting).
- A `gt` Job check does not see a tier sweep, which runs in the sandbox cluster.
  Check the daemon log: a `tier_sweep:` line `sweep started` with no `swept`
  after it means a sweep is running. Wait until none is.

### Rehearsal

- A rehearsal must stop the server, then wait until every server pod is
  `Succeeded` or `Failed`. Not "server pods gone": an old finished pod stays
  listed. The way back uses the same wait.

### After the apply

- Ask for the version for a bounded time, not once. Set the deadline before the apply.

### Row counts

- `package_version` is not stable over a start: Forgejo removes unreferenced
  container versions and upload rows (555 to 546 here). Compare rows by name,
  not by count, and check that no removed digest is still in use.

### Proof run

- `health.yml` runs hourly, so a 20-minute wait can miss it. Dispatch it by API:
  POST `/api/v1/repos/<owner>/<repo>/actions/workflows/health.yml/dispatches`
  with `{"ref": "<branch>"}`; it answers 204.
- The run record is the proof: on 17 a dispatched run has an empty `event` and
  `trigger_event` `workflow_dispatch`.

### Before the way back is retired

Run these first. Each passes on the condition after it:

1. Hook files against the copy taken before the upgrade: nothing differs.
2. Branch and tag protections against that copy: the same rules, same names.
3. Landing token: sign in with it. Do not print the token.
4. Push a workflow-file change as a bot: the push is refused.

## Tests

The Go packages `internal/forgejoprov`, `internal/forgejoresync` and
`internal/forgejocut` test every path above against the Forgejo fake in
`internal/forgejotest`, with no live instance and no network. The probe's own
tests are in `internal/forgejoprobe` and run under `go test`; no shell test is
left for the probe.
