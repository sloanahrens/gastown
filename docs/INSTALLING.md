# Installing Gas Town

Complete setup guide for Gas Town multi-agent orchestrator.

For the shortest path, use `brew install gastown` on macOS or the Docker setup in [docker.md](docker.md). Homebrew installs `gt`, `bd`, and `dolt` together. Docker supplies the runtime tools inside the container. The native/source paths below are for hosts where you install and run `gt` directly.

## The live town is not a host install

The live town runs in the control cluster, not on a machine you install onto. Its daemon and dashboard are Deployments there. Before you change how the live town runs or deploys, read [architecture.md](architecture.md#the-control-plane), which owns the control plane and the daemon's replica and strategy, and [the roll](guides/cluster-deploy.md#the-roll) that delivers a new image, done by hand today. On the Mac, `gt`, `bd`, `om` and `hm` are the `gt-wrap` binary, which runs each tool inside the daemon pod, so the steps below do not describe the live town.

The steps below are for a person who runs Gas Town on their own machine. Where they say `gt daemon` or `gt up`, they mean a daemon or services on that machine.

## Prerequisites

### Required

Native source installs require these host tools. Homebrew and Docker installs provide some of them for you, as noted in the platform sections below. Docker installs only require Docker Compose on the host; the container supplies Go, Dolt, `bd`, tmux, and CLI utilities.

| Tool | Version | Check | Install |
|------|---------|-------|---------|
| **Go** | 1.26.2+ | `go version` | See [golang.org](https://go.dev/doc/install) |
| **Git** | 2.20+ | `git --version` | See below |
| **ICU4C dev headers** | varies | `pkg-config --modversion icu-uc`, `dpkg -l libicu-dev`, `rpm -q libicu-devel`, or `brew --prefix icu4c` | Source builds need Debian/Ubuntu `libicu-dev`, Fedora/RHEL `libicu-devel` with `pkgconf-pkg-config`, macOS `icu4c`, or native Windows MSYS2 ICU/toolchain/pkg-config packages |
| **Dolt** | >= 2.0.7 | `dolt version` | macOS: `brew install dolt`; other platforms: see [dolthub/dolt](https://github.com/dolthub/dolt?tab=readme-ov-file#installation) |
| **Beads** | the beads fork build whose `bd version --json` reports `build_id`, `contract_version` 1 and a `db_schema_version` equal to the town database's level (no minimum semver) | `bd version --json` | Installed by `brew install gastown`, or from source with `go install github.com/steveyegge/beads/cmd/bd@latest` |
| **Docker Compose** | v2+ | `docker compose version` | Docker setup only. Install Docker Desktop or Docker Engine with the Compose plugin. |

### Optional (for Full Stack Mode)

| Tool | Version | Check | Install |
|------|---------|-------|---------|
| **tmux** | 3.0+ | `tmux -V` | See below |
| **Claude Code** (the only runtime) | >= 2.0.20 | `claude --version` | See [claude.ai/claude-code](https://claude.ai/claude-code) |

`gt up` and the tmux-backed roles (crew, polecats) need tmux. Minimal-mode workflows that run runtime instances by hand do not.

## Installing Prerequisites

### macOS

Use Homebrew for the normal macOS install. It installs `gt`, `bd`, and `dolt` together.

```bash
# Install Homebrew if needed
/bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"

# Recommended install
brew install gastown

# Optional: source builds also need Go, Dolt, and ICU4C
brew install go dolt icu4c

# Optional: Docker setup only
# Install Docker Desktop or another Docker Engine with Compose v2.

# Optional (for full stack mode)
brew install tmux
```

### Linux (Debian/Ubuntu)

```bash
# Required
sudo apt update
sudo apt install -y git libicu-dev

# Install Go (apt version may be outdated, use official installer)
wget https://go.dev/dl/go1.26.2.linux-amd64.tar.gz
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go1.26.2.linux-amd64.tar.gz
echo 'export PATH=/usr/local/go/bin:$HOME/go/bin:$PATH' >> ~/.bashrc
source ~/.bashrc

# Install Dolt: see https://github.com/dolthub/dolt?tab=readme-ov-file#installation

# Docker setup only: install Docker Engine with the Compose plugin.

# Optional (for full stack mode)
sudo apt install -y tmux
```

### Linux (Fedora/RHEL)

```bash
# Required
sudo dnf install -y git libicu-devel pkgconf-pkg-config
# Install Go 1.26.2+ from your distro if available, otherwise use the official Go installer.
# Install Dolt: see https://github.com/dolthub/dolt?tab=readme-ov-file#installation
# Docker setup only: install Docker Engine with the Compose plugin.

# Optional
sudo dnf install -y tmux
```

### Windows

Install Go and Dolt first, then install `gt` and `bd` with Go. The binaries land in `%USERPROFILE%\go\bin`; put that directory before older `gt` or `bd` install locations on `PATH`, then open a new shell. For Docker setup, install Docker Desktop with Compose support.

Native Windows source builds that compile the ICU-backed query layer need an MSYS2 UCRT64 or MinGW64 shell with matching `icu`, `toolchain`, and `pkg-config` packages. The repository's Windows CI uses `pacboy -S icu:p toolchain:p pkg-config:p` before running Go commands; plain PowerShell/MSVC is not enough for that CGO build.

```powershell
git clone https://github.com/steveyegge/gastown && make -C gastown install
go install github.com/steveyegge/beads/cmd/bd@latest
```

Use WSL or another Linux environment for tmux-backed workflows. Native Windows shells are best suited to minimal CLI-only use.

### Verify Prerequisites

```bash
# Check all prerequisites
go version        # Should show go1.26.2 or higher
git --version     # Should show 2.20 or higher
dolt version      # Should show 2.0.7 or higher
tmux -V           # (Optional) Should show 3.0 or higher
```

## Installing Gas Town

> **This fork installs from a checkout.** `gt` requires the in-repo `tracker/` module through a `replace`
> directive (ADR 0006), so `go install .../cmd/gt@latest` cannot resolve it.
> Wherever a step below says to `go install` gt, clone the repository and run `make install` instead.

### Step 1: Install the Binaries

If you used `brew install gastown`, the binaries are already installed. Verify them:

```bash
gt version
bd version
dolt version
```

On Linux and Windows, after installing Dolt separately, build `gt` from a checkout and install `bd` with Go:

```bash
git clone https://github.com/steveyegge/gastown && make -C gastown install
go install github.com/steveyegge/beads/cmd/bd@latest
```

Homebrew installs the runtime dependencies declared by the core formula. The
`gastownhall/gastown` tap is reserved for emergency updates. If you build from
source instead, install `dolt` and ICU4C first, install `bd` with Go, and ensure both
`~/.local/bin` and `$GOPATH/bin` (usually `~/go/bin`) appear before older
install locations. On macOS, do not install `gt` with `go install`:
unsigned binaries may be killed by the OS. Clone the repository and use
`make install-local` instead: it builds the checkout and swaps the binary into
`~/.local/bin` atomically. It is for this first install only; once a town
exists, update with `make install` (see [Updating](#updating)). After that first
macOS install, add the Developer Tools grant in
[macOS: keep the exec tax off the landing gate](#macos-keep-the-exec-tax-off-the-landing-gate).

```bash
brew install dolt icu4c
go install github.com/steveyegge/beads/cmd/bd@latest
export PATH="$HOME/.local/bin:$HOME/go/bin:$PATH"
git clone https://github.com/steveyegge/gastown.git
cd gastown
make install-local
```

### macOS: keep the exec tax off the landing gate

macOS scans a binary before running it the first time. Without a grant that
scan puts a fresh executable at 130-157 ms; with a Developer Tools grant the
same exec costs about 5 ms. `make gate` runs one test binary per package, so the
cost lands on every landing gate, and the daemon reports it as its `exec-tax`
field, RED over `operational.health.exec_tax_red`.

A tmux server started from Terminal.app inherits Terminal's exemption. The
daemon does not, and it is the parent of every landing gate, so until the grant
exists each gate exec pays the full scan. What exempts it is a Developer Tools
grant on `~/.local/bin/gt`. This section is for a Mac that runs the daemon
itself; the live town's daemon is a Linux pod, where no scan happens.

Add the grant once, after the first signed install:

1. Open System Settings → Privacy & Security → Developer Tools.
2. Add `~/.local/bin/gt` (`+`, then ⌘⇧G to type the path).

The install signs the binary as `com.gastown.gt`, and the grant is keyed on that
identifier rather than on the binary's hash, so it survives rebuilds. A grant
added for an ad-hoc build is bound to that build's cdhash and stops matching at
the next signed install, which is when the tax returns.

Verify the grant:

```bash
gt status                                           # exec-tax field: ~5 ms with the grant, 130 ms or more without one
gt status --line                                    # exit 0, and no exec-tax token while the reading is green
codesign -dv ~/.local/bin/gt 2>&1 | grep Identifier # Identifier=com.gastown.gt
```

`gt status` prints every field; `gt status --line` prints only the one health
line, so it carries `exec-tax` just when the reading is not green. A RED
reading at 130 ms or more means the grant is missing or bound to an old
cdhash — re-add `~/.local/bin/gt` under Developer Tools. A YELLOW reading is
the host, not the grant: fewer than 20% of the host's cores were idle, so the
exec paid for a run queue rather than a scan, and the reading clears when the
CPU is free again. `gt status` names the reading it judged by — `overloaded
(6% cpu idle)`.

Judge the host by CPU idle, not the load average. macOS counts running
threads in the load average, so a machine with a Dolt server behind it reads
load 30 on 24 cores with half its CPU idle. The `host` field `gt status`
prints, and the dashboard's **idle** reading in the status strip, both carry
the CPU idle share and the Dolt server's own CPU in cores beside the load
average; the strip's reading is amber below 20% idle and red below 5%.

Signing runs unattended, so an install never waits at a prompt: the installer
unlocks its own keychain and gives `codesign` thirty seconds with stdin at
`/dev/null`. Sign by hand the same way — `timeout 30 codesign ... < /dev/null` —
because a `codesign` that stops for a password blocks the install while it holds
the town's lock. Keep the grant as the exemption and leave Gatekeeper at its
shipped setting.

### Step 2: Create Your Workspace

Run these workspace steps on macOS, Linux, or WSL. Native Windows shells are minimal CLI-only environments; use WSL for `gt up`, tmux-backed roles, and crew sessions.

```bash
# Set identity before --git so the initial HQ commit and Dolt config are valid
git config --global user.name "Your Name"
git config --global user.email "you@example.com"

# Create a Gas Town workspace (HQ)
gt install ~/gt --git

# This creates:
#   ~/gt/
#   ├── CLAUDE.md          # Identity anchor (run gt prime)
#   ├── mayor/             # Town config and state
#   ├── plugins/           # Town-level patrol plugins
#   └── .beads/            # Town-level issue tracking
```

### Step 3: Add a Project (Rig)

```bash
# Add your first project
gt rig add myproject https://github.com/you/repo.git

# This clones the repo and sets up:
#   ~/gt/myproject/
#   ├── .beads/            # Project issue tracking
#   ├── mayor/rig/         # Rig's working clone (canonical)
#   ├── crew/              # Human workspaces
#   └── polecats/          # Worker clones (created on demand)
```

Rig names accept letters, digits, and underscores. Hyphens, dots, spaces, and path separators are not allowed; use `my_project` instead of `my-project`.

To set a custom beads prefix for the rig, pass `--prefix`:

```bash
gt rig add myproject https://github.com/you/repo.git --prefix mp
```

### Step 4: Verify Installation

```bash
cd ~/gt

gt up                  # Host install only: start all services on this machine. Use gt down or gt shutdown for stopping. 

gt doctor              # Read-only health checks
gt doctor fix <check>  # Repair one check doctor reported
gt status              # Show workspace status
```

### Step 5: Configure Agents (Optional)

Every agent runs the Claude Code CLI (or a wrapper that execs it). The built-in
presets are `claude` and `groq-compound`; custom agent aliases add models,
flags or another Anthropic-compatible backend.

```bash
# List available agents
gt config agent list

# Create an alias (aliases can encode model/thinking flags)
gt config agent set <agent-alias> "claude --model haiku --dangerously-skip-permissions"

# Set the town default agent (used when a rig doesn't specify one)
gt config default-agent <agent-alias>
```

You can also override the agent per command without changing defaults:

```bash
gt sling gt-abc12 myproject --agent <agent-alias>
```

### Crew Workspace

A crew workspace is a personal git clone inside a rig where you do hands-on work.

```bash
gt crew add yourname --rig myproject
cd myproject/crew/yourname
```

A crew session is a persistent, tmux-backed workspace inside that clone, for when you want to work from a session rather than your own shell.

```bash
gt crew start yourname --rig myproject
gt crew at yourname
```

## Docker Compose Setup

`docker-compose.yml` runs Gas Town inside a sandbox container that hosts its own HQ at `/gt`, bind-mounted from `${FOLDER}` on the host. On first start the entrypoint runs `gt install /gt --git` against that directory, so `FOLDER` must be an empty directory you want to become the HQ, or an existing Gas Town HQ. Set `GIT_USER` and `GIT_EMAIL` so git and Dolt commits do not use the default test identity. Before you run the container, read [docker.md](docker.md) for its lifecycle, storage and security.

```bash
export GIT_USER="<your name>"
export GIT_EMAIL="<your email>"
export FOLDER="/path/to/empty/dir"   # empty directory or existing Gas Town HQ

mkdir -p "$FOLDER"
docker compose build              # only needed on first run or after code changes
docker compose up -d
docker compose logs -f gastown    # wait for "HQ created successfully!", then Ctrl-C

docker compose exec gastown zsh   # or bash
```

Inside the container, finish bootstrapping.

```bash
gt install /gt --force
gt up --restore                   # start services and restore worker settings
gh auth login                     # optional: required for private GitHub rigs
gt status                         # confirm the town is up
```

You work from the container shell: add a rig with `gt rig add`, file a bead with `bd create`, and dispatch it with `gt sling`.

Do not point `FOLDER` at a host workspace that a native `gt` install is using at the same time.

## Minimal Mode vs Full Stack Mode

Gas Town supports two operational modes:

### Minimal Mode (No Daemon)

Run individual runtime instances manually. Gas Town only tracks state.

```bash
# Assign work
gt sling gt-abc12 myproject

# Run runtime manually
cd ~/gt/myproject/polecats/<worker>
claude --resume          # Claude Code

# Check progress
bd show gt-abc12
```

**When to use**: Testing, simple workflows, or when you prefer manual control.

### Full Stack Mode (With Daemon)

Agents run in tmux sessions. Daemon manages lifecycle automatically.

```bash
# Start the daemon
gt daemon start

# Assign work (workers spawn automatically)
gt sling gt-abc12 gt-def34 myproject

# Check dispatch
gt scheduler status

# Watch an agent's session
gt peek myproject/<polecat>
```

**When to use**: Production workflows with multiple concurrent agents.

#### Auto-Restart on Crash/Boot (Optional)

The live town's daemon is the pod in the control cluster, not a host daemon, so the `gt daemon stop` and `gt daemon start` commands here do not stop or start it. On a host install, a town that runs gt on a Linux host can have the daemon auto-restart if it crashes and start automatically on login/boot by handing it to systemd. macOS has no gt supervisor (gt-a2uug4.15 removed the launchd commands), so a Mac host install starts its daemon by hand with `gt daemon start`.

```bash
# Host daemon only. The live town's daemon is the pod, not this command.
# If a manually-started daemon is running, stop it first — enable-supervisor
# refuses while daemon.lock is held, to avoid a systemd respawn loop racing
# the manual daemon for the lock.
gt daemon stop

gt daemon enable-supervisor
```

On Linux, `gt daemon enable-supervisor` enables and starts the systemd user
unit.

Host-specific environment variables the daemon needs (e.g. `SDKROOT` on
machines with a custom CLT/SDK setup) can be supplied via
`settings/daemon.env` — see [Reference](reference.md#daemon-environment-settingsdaemonenv).

`gt daemon status` reports what the supervisor is doing, not just that it is
installed: `Supervised: systemd` means the unit is running the daemon holding
daemon.lock. Stopping a supervised daemon goes through the supervisor:
`systemctl --user stop` leaves the unit loaded but inactive, and `gt daemon
start` restarts it. A stop that cannot establish the job's state exits non-zero
and names the uncertainty rather than reporting a stop it could not confirm.

### Choosing Roles

Gas Town is modular. Enable only what you need:

| Configuration | Roles | Use Case |
|--------------|-------|----------|
| **Polecats only** | Workers | Manual spawning |
| **+ Daemon** | + Supervisor, landing worker | Dead-session restart, gated landing on main |
| **+ Crew** | + Persistent human workspaces | Workspaces you attach to and keep |

## Troubleshooting

### `gt: command not found`

The Gas Town binary directory is not in PATH. Homebrew usually handles this for
Homebrew installs. Source installs place `gt` in `~/.local/bin`:

```bash
# Add to your shell config (~/.bashrc, ~/.zshrc)
export PATH="$HOME/.local/bin:$PATH"
source ~/.bashrc  # or restart terminal
```

If you also installed Beads with Go, keep `$HOME/go/bin` in PATH for `bd`.

### `bd: command not found`

Beads CLI not installed:

```bash
go install github.com/steveyegge/beads/cmd/bd@latest
```

### `gt doctor` shows errors

`gt doctor` is read-only. Repair the checks it names one at a time:

```bash
gt doctor fix <check>
```

For persistent issues, check specific errors:

```bash
gt doctor --verbose
```

### Daemon not starting

Check if tmux is installed and working:

```bash
tmux -V                    # Should show version
tmux new-session -d -s test && tmux kill-session -t test  # Quick test
```

### Git authentication issues

Ensure SSH keys or credentials are configured:

```bash
# Test SSH access
ssh -T git@github.com

# Or configure credential helper
git config --global credential.helper cache
```

### Beads issues

If experiencing beads problems:

```bash
cd ~/gt/myproject/mayor/rig
bd status                  # Check database health
bd doctor                  # Run beads health check
```

## Updating

Update Gas Town through the same channel you used to install it. For the
recommended Homebrew install:

```bash
brew update
brew upgrade gastown
command -v gt              # Should be Homebrew's gt, e.g. /opt/homebrew/bin/gt
gt version
gt doctor                  # Post-update health checks (read-only)
```

If you installed from source and a town is running, `make install` is the one
way to update `gt`, whether you are a human, a crew session or an automation.
Run it from any gastown clone in the town, with no arguments. It builds the
Go installer (`cmd/gt-installer`) and runs it; it installs the latest
`origin/main`. `SHA=<ref>` picks another merged commit. The install works under
a lock. It fast-forwards `<town>/gastown/mayor/rig`, builds there, and swaps
the binary atomically. A smoke check follows, and if it fails the install
rolls back to `gt.prev`. It then syncs formulas and plugins; plugin sync
leaves runtime-only plugin edits untouched. Finally it writes
`daemon/restart-pending.json`, and the daemon restarts itself once idle. It
never kills the daemon. Exit codes: 0 installed or already current, 1 failed
and rolled back, 2 refused (mayor/rig dirty, diverged or not forward), 3 busy
(retry). The daemon's `rebuild_gt` job builds and runs the same installer as a
backstop, whenever the installed binary falls behind main
and the town is quiet. A landing's install request waits until 30 minutes
after the last install that swapped a binary — a cycle that found nothing to
install, refused, failed or installed a noop does not start that window (set
`daemon.patrols.rebuild_gt.min_interval`, a Go duration, to change it) — so a
burst of landings costs one build and restart;
a bead labeled `gt:install-now` skips the wait. While an install is in flight
the job leaves `daemon/install-pending.json` in the town — the cycle's time and
the daemon's pid — and removes it when the cycle reaches a verdict, so anything
that can read the town can tell one is running; a marker older than 45 minutes,
one dated ahead of the reader's clock, or one whose daemon is gone, is not. A
marker the job can neither write nor remove escalates under
`rebuild-gt:marker-write` or `rebuild-gt:marker-clear`, since a reader that
cannot see an install, or one that cannot stop seeing a finished one, is a
condition an operator has to repair. While a marker stands, `gt sling`, the
spec dispatcher and queue dispatch (`gt scheduler run` and the daemon's
dispatch tick) refuse new slings, naming the install they wait on, and running
sessions are left alone; a sling starts again once the marker is gone. A
post-landing suite (`<rig>/post-land`) also waits for the install's gate slot
while the marker stands, for at most 30 minutes, and the landing gate itself
never waits. Do not copy binaries by hand, run `go install`, or
use `make install-local` in a town: none of them restarts the daemon or rolls
back.

The rule for which canonical checkout the install and the daemon's `rebuild_gt`
cycle move, and for who may fetch in one, is stated once in
[reference.md](reference.md#agent-working-directories-and-settings).

```bash
make install               # from any gastown clone in the town
gt version                 # the installed commit
gt doctor                  # read-only checks after the update
```

If you maintain Beads separately from Homebrew, update `bd` from its own source:

```bash
go install github.com/steveyegge/beads/cmd/bd@latest
```

Run the `command -v gt` and `gt version` checks before `gt doctor` so a
stale shadow binary does not run the checks first.

If `command -v gt` points at a different install channel than the one you just
updated, fix your PATH before continuing.

## Uninstalling

Remove the installed binaries from a gastown clone:

```bash
make uninstall             # the directory comes from INSTALL_DIR
```

`make uninstall` runs `go run ./cmd/uninstall-gt`, which removes `<INSTALL_DIR>/gt`
and `<INSTALL_DIR>/bd` and nothing else. The directory is named, never looked
up: `command -v` answers what runs if you type `gt`, and in a running town that
is the live install every agent on the host runs from — which is how the recipe
this replaces resolved to the town's own binaries and deleted them (gt-acdfp).
Before running the command directly, run `go run ./cmd/uninstall-gt --help` for
the flags that name the directory.

Handed the live install of a town — `$HOME/.local/bin` with a town at or above
the clone — the command refuses, exits 2 and names the town. Removing the
binaries a running town runs from is a decommission, not a test, and it has to
be asked for: `FORCE=1`, after `gt daemon stop`, is how you ask. To exercise an
uninstall without risking the install the town is using, name a scratch
directory:

```bash
make uninstall INSTALL_DIR="$(mktemp -d)"
```

The workspace is a separate act, and `make uninstall` will not perform it:

```bash
rm -rf ~/gt                # CAUTION: every rig, worktree and bead in the town
```

## Next Steps

After installation:

1. **Read the README** - Core concepts and workflows
2. **Try a simple workflow** - `bd create "Test task"` then `gt sling <bead-id> <rig>`
3. **Explore docs** - `docs/reference.md` for command reference
4. **Run doctor regularly** - `gt doctor` catches problems early
