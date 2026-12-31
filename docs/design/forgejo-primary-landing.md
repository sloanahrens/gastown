# Forgejo-primary landing

How a submitted bead reaches `main`: a Forgejo workflow tests the exact merge
candidate, om reviews it, and the landing worker is the only writer of `main`.
Companions: [architecture.md](../architecture.md), [escalation.md](escalation.md).

## Decisions

Change these only with the operator.

- **Polecat transport.** `gt done` pushes `polecat/<name>/<bead>+<nonce>` to
  Forgejo as plain transport. No CI runs on polecat branches.
- **Candidate gate.** The landing worker merges the branch in a throwaway
  worktree and pushes the merge commit as `land/<bead>`. A Forgejo workflow,
  triggered on `land/**`, one job named `gate`, context `ci / gate (push)`,
  runs `make gate` on that tree.
- **Red is rework.** The worker reworks with the tail of the failing job log,
  fetched from the Actions API. CI silence (runner down, hung) is an infra
  retry, then escalation.
- **No flake policy.** No reruns and no quarantine: a red gate is a rejection.
- **om review stays in the worker.** The worker reviews the merge candidate
  before pushing it. After the gate is green the landing bot posts commit
  status `om / review` on the candidate, opens a PR `land/<bead> -> main`, and
  merges through the API with `head_commit_id`. Forgejo has no status webhook,
  so the worker polls the status API.
- **Protection.** `main` takes no push from anyone, including admins. The merge
  whitelist holds the landing bot only; the required contexts are
  `ci / gate (push)` and `om / review`; `block_on_outdated_branch` makes a
  stale PR a 409 the worker answers by rebuilding the candidate. `main` is the
  only protected branch. `land/**` carries no rule, because Forgejo refuses to
  delete any branch a rule matches — admins and the landing bot included — and
  the worker deletes `land/<bead>` after each merge (the API merge does not
  apply the repository's delete-branch-after-merge setting, which only the web
  UI's merge honours). Nothing is gated on that rule: a merge is pinned to the
  candidate's exact commit, the merge whitelist still admits only the landing
  bot, and the creator check still vets every status.
- **Forgery check.** Any write user can post a commit status, so the worker
  verifies creators before merging: the gate status must have no user creator
  (it came from Actions) and `om / review` must be posted by the landing bot.
- **Bots and tokens.** One bot per role (polecat, landing, registry). Tokens
  live in `~/.config/gt/forgejo-<role>.env`, mode 600, never in
  `settings/config.json`.
  A rig's Forgejo settings are `merge_queue.forgejo`: `remote_url`,
  `registry_owner`, `gate_workflow`, `bots` and `mirror_target`.
- **One landing path.** Everyone lands through the worker, humans and crew
  included: push a branch, label the bead `gt:ready-to-land`. A direct UI merge
  is break-glass.
- **Mirror.** GitHub is a read-only push mirror of `main`, per-repo SSH deploy
  key, `branch_filter main`, sync-on-commit plus a 10-minute interval. A mirror
  failure never blocks a landing. A rig may instead promote its green `main`
  rather than mirror it ([the runbook](../forgejo-runbook.md)).

## The path today

One worker per rig, serial within the rig and parallel across rigs. With
`BatchMax` above 1 a pass lands its collected branches together in a batch of
up to `BatchMax`, and a drain drops the ones not yet started. No refinery
and no `gt mq` exist any more ([ADR 0004](../adr/0004-daemon-lands-work.md));
the landing worker is the only writer of `main`.

A *bead* is a tracked unit of work. *om* is the code reviewer that returns a verdict on a diff. The landing worker is part of the daemon. These are the steps a submitted bead takes, from the polecat's `gt done` to the post-land verdict.

### Landing

The landing worker takes the first ready bead of its rig in queue order and builds a *merge candidate*: it merges the branch into a throwaway worktree of `main`. The queue puts a P0 first, then the earliest submission, then the lower priority number, then the bead id. om reviews the candidate first (see Review below); an approved candidate is pushed as `land/<bead>`, and that is what the gate runs on, so the gate sees exactly what would become `main`, not the polecat's pre-rebase view. The landing is a `--no-ff` merge commit, one per bead on `main`'s first-parent line; it is a squash only when the range still holds auto-save commits. Reviews made ahead and stored are applied before the next bead is chosen, and the ready list is read again after each landing. Before it lands a bead, it waits for that bead's own ahead review of the head it is about to land, and reuses that verdict instead of starting a second om run. Its range checks also refuse a branch that adds an executable file, so a built binary never reaches a review, and a commit message that carries tool attribution. When the rig sets an upstream, the landing first fetches that branch into `refs/gt/upstream`, and a failed fetch is an infrastructure failure that runs no range check. A landing that fails on infrastructure, not on the work, escalates at the first failure and parks the bead until the daemon restarts or someone labels it `gt:landing-retry`.
The candidate push runs with every repository hook off, a push's pre-push included; the header of `.githooks/pre-push` says why the fence does not apply to the worker's own pushes (`land.Lander.openLanding`).

### Review

This happens before the candidate is pushed, so before the gate below: om reads the merge candidate and returns a verdict, and a rejected candidate never reaches the gate. After the gate passes, the landing bot posts that verdict to the candidate commit as the status `om / review`. The merge goes through only for an approval. An approval that carries a major or critical finding, or more than five minor ones, is still refused. A change to a path on the risk list carries a risk-path label. It is never a hold: the landing proceeds, and the item stays in the attention queue until a human has reviewed it. A landing from a `crew/` branch that carries the `gt:overseer-reviewed` label and an `OVERSEER REVIEWED <head>` note for the exact head has its `.om.json` hold released, skips om and records `om skipped (overseer-reviewed)` when the landing changes a `.forgejo/` path or only paths the root `.om-overseer-paths` lists at the base commit (the list file itself is never covered), and otherwise runs om; if om returns no verdict, the overseer's verdict stands once an `OM NO VERDICT` note is written; `gt land takeover` writes both and refuses any other branch. Before om runs, a head that edits `.om.json` or the context file it names, or changes `.forgejo/` from a branch outside `crew/`, waits for a human. A bead whose acceptance names a Go test (`TestName`) found in no `_test.go` file of the merged tree or the base is refused as rework before om, reviewed and waived heads included.

### The gate

It runs on the pushed candidate, after the review above. The `ci` workflow runs on `land/**` on a clean runner and runs `make gate`: lint and its branch checks, the build, the unit tier with the check for untested new error returns, the integration vet and the red-on-base check. The integration tests are not in it. The gate's status is the required `ci / gate (push)`, one of the two statuses branch protection requires. The other is `om / review`. A red gate is a rejection. Nothing lands on a red candidate.

### Merge

The landing worker opens a pull request from `land/<bead>` to `main` and merges it pinned to the candidate commit, so a push that arrives meanwhile cannot slip in. The merge needs both required statuses green on that commit, `ci / gate (push)` and `om / review`. The worker reads `main`'s tip back. It also keeps the landed head at `refs/landed/<bead>`, in the rig's repository and on origin; the push to origin runs with every git hook off, a tracked `pre-push` included. Before changing any push a landing makes, read the header of `.githooks/pre-push`, which says why the worker's pushes run hook-free. It deletes the bead's stored ahead review, which nothing else removes. It records the landing three ways: a block on the bead, a line in the rig's append-only landings file, and the bead's close. A failed delete is logged and changes nothing else. A record the write cannot finish is finished by a later pass. If the target moved while the gate ran, the worker rebuilds the candidate and retries. A merge refused with a 405 is for a human. The fields the record carries are in [the landing record](#the-landing-record).

### Rejection

The landing worker writes a rejection on the bead with the findings. For a polecat's landing the daemon ends the rejected seat's held sandbox and releases its claim. A crew or overseer submission keeps its bead and hears of it from a `rejected:<bead>` attention item. The bead goes back for rework. A bead rejected twice raises a *rejected twice* item in the attention queue. The overseer decides what the seat does next. A landing refused `land.MaxReworkAttempts` times for one kind of reason is escalated instead of reworked again. The overseer takes the bead over. The minor findings of an approved landing become follow-up beads labeled `om-followup`. The queue for a note the bead write could not take and the follow-up bundling are in [the rejection record](#a-rejection).

### Post-land

After the merge, two workflows run on `main`, `post-land` (`go build ./...`) and `post-land-integration`, and each posts a status. A green verdict also promotes GitHub `main` for a rig the tier sweep does not cover. The landing worker reads it as the rig's verdict on its own `main`. A red verdict raises a *red main* item in the attention queue, and a red run whose sole landing since the last green commit can have moved what failed is reverted through the landing worker. That revert's commit and its push of `revert/<bead>-<sha>` run with every git hook off, a push's pre-push included, since the pod refuses the tracked pre-push's `bd` call and the hook can never pass there (`land.RevertGit`). A landing whose bookkeeping is deferred stores its revert call to run at the next pass, on the worker's own goroutine.

The landing worker also sweeps leftover polecat branches. Each time it lists origin's leftovers it first deletes the rig repository's local `polecat/` branches that the freshly fetched `main` contains and no worktree has checked out, then works through origin's list five a pass. A failed fetch skips both until the next interval.

## The landing record

The landings line carries these fields:

- `sp_estimate`, the bead's `sp:` estimate read from the bead as it landed. A
  bead with no estimate writes no field. A failed read writes no field, and the
  landing stands.
- `added_lines` and `files_changed`, summed from `git diff --numstat --no-renames`
  over base..landed. A diff that cannot be read leaves both at zero and is
  logged. The landing stands.
- `om_rounds`, the highest attempt the reviews ledger holds for the bead when
  the record is written, read through the ledger's own reader. A ledger that
  cannot be read logs one line and writes no field. The landing stands.

When the bead carries an `sp:` estimate and the polecat time is exact, the
worker also writes an `sp-actual:N` label from that time. A lower or upper
bound, an absent time, a value `storypoints.FromMinutes` rejects, and a bead
with no estimate all skip the label. Each skip is logged. A failed label write
is logged and leaves the landing as it is.

### A rejection

A rejection note the bead write cannot append is kept in
`<town>/.runtime/landings/records.jsonl`. Each landing pass writes the kept notes
once bd answers. It drops a note the bead already carries. It leaves in place a
note that still fails.

Only a behaviour minor of an approved landing is filed: the minor findings of
class `behaviour` go in one follow-up bead per source file and UTC day. A minor
of any other class stays in the reviews log, with no bead and no note. An open
bead takes more findings while it is open. The feed
de-duplicates against earlier beads. It pauses while the open count is at
`merge_queue.followup_backpressure` (40 by default). At that count the feed logs the findings it would have filed and drops them. A follow-up's own landing files none.

## What protects the workflow files

Forgejo's branch rules do not cover a new branch that adds a workflow file. A
workflow file decides what runs on a runner. The town therefore installs a
pre-receive hook, `20-gt-protect-workflows`, in Forgejo itself. It reads lists
that sit beside it:

- the repositories it protects;
- the accounts allowed to change workflow files (the human);
- the landing bot, which may fast-forward `main` with a workflow change, so a
  reviewed branch can land;
- the account that publishes `green/**` refs;
- the polecat account, which may push workflow edits only to `polecat/` and
  `land/` refs.

For any other pusher, it refuses any push that touches `.forgejo/workflows/`,
`.gitea/workflows/` or `.github/workflows/` in a protected repository. A pusher
it cannot identify counts as not on the list.

## Operator-only acts

[The security model](../architecture.md#the-security-model) lists the acts a
person keeps. Some of them run through the *auth broker*, `gt-approve`, which
runs as its own macOS user, `gt-forge`. Each run is for one named rule. The
broker mints one token for it. The operator types the confirmation. The broker
revokes the token when the run ends. The run is logged.

The rules in use cover Forgejo provisioning and resync, the probe program, and
the sources secret. The cutover runs without a broker rule, with the admin token
the town holds.

The Mac's default Forgejo credential is the landing bot's, which the hook
refuses.

## Limits

- **The Forgejo block is operator-only.** `merge_queue.forgejo` is read through
  `rig.ResolveForgejoConfig`, from the rig root `config.json` and the rig-local
  `settings/config.json`. A block committed in the repository is stripped before
  the merge (`config.StripRepoForgejo`), so a landed commit cannot choose the
  remote that receives the bot token or the bots the creator check trusts.
- **The landing remote is named by URL.** The worker pushes the candidate to the
  rig's remote whose URL equals `merge_queue.forgejo.remote_url`. With no Forgejo
  block or no URL it is `origin`. A configured URL that no remote carries is an
  error; the rig does not fall back to `origin`
  (`rig.ResolveLandingRemoteIn`).
