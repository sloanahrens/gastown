# The Mac's launchd jobs and system users

This page lists the jobs launchd runs on the Mac and the system users that own them. The live town is read with the commands in [Reading the live town](architecture.md#reading-the-live-town).

## The operator's login

These jobs run as the operator's own login.

| Label | Runs as | When | What it does |
|---|---|---|---|
| `com.gastown.colima-vms` | the operator's login | at login | Starts the Colima virtual machines. |
| `com.gastown.forward-trackerd` | the operator's login | see the plist | see the plist |
| `com.gastown.forward-dashboard` | the operator's login | see the plist | see the plist |
| `com.gastown.dolt-stats` | the operator's login | once a minute | Records gt-dolt's memory and CPU. Installed from `deploy/launchd/com.gastown.dolt-stats.plist` as [the dolt container guide](guides/dolt-container.md#recording-gt-dolts-memory-and-cpu) says. |
| `com.gastown.host-load` | the operator's login | see the plist | see the plist |
| `com.gastown.gateway-mem` | the operator's login | see the plist | Watches the OpenShell gateway's memory. Read [the gateway memory guide](guides/gateway-memory.md) before you change it. |
| the `com.gastown.mac-watch` family | the operator's login | see the plist | see the plist |

Port 3000 on the Mac is Colima's SSH port forward, which publishes Forgejo from the `gt-control` virtual machine. It listens on all interfaces, not only on loopback. It is not a town relay. The Mac's own tools reach Forgejo at `127.0.0.1:3000`, and a sandbox reaches it through the `forgejo` name its cluster points at the Mac.

One job runs as a system daemon rather than under the operator's login: `com.gastown.kalloc-sample`.

## The gt-cloud user

The gt-cloud deployer is a separate Colima profile owned by its own macOS user, `gt-cloud`. Its jobs are system LaunchDaemons that run as that user. The deployer holds the cloud-side keys, and its home is unreadable to the operator's account on purpose. [Future work](architecture.md#future-work) says what is still open.

| Label | Runs as | When | What it does |
|---|---|---|---|
| `local.gt-cloud.colima` | `gt-cloud` | kept running | Starts the profile and keeps it running. |
| `local.gt-cloud.patrol` | `gt-cloud` | every 10 minutes | Writes a report under the shared gt-cloud reports directory. |
| `local.gt-cloud.releasebot` | `gt-cloud` | every 30 minutes | The release bot. |
| `local.gt-cloud.cloudquery` | `gt-cloud` | when a request file lands in the shared queries directory, and every 5 minutes | The cloud query runner. It writes its answer under the shared reports directory, so the town reads cloud state without holding a cloud key. |
| `local.gt-cloud.ledgerdump` | `gt-cloud` | once a day | Dumps a ledger. |
| `local.gt-cloud.backup-upload` | `gt-cloud` | see the plist | Copies the spooled backups to a cloud bucket. |

## Other system users

`gt-deployer` runs the jobs that apply approved cluster manifests, and `gt-forge` runs the jobs that publish Go modules to the Forgejo registry.

| Label | Runs as | When | What it does |
|---|---|---|---|
| `local.gt-deployer.runner` | `gt-deployer` | see the plist | see the devops repository host manifest |
| `local.gt-deployer.runner-sbx` | `gt-deployer` | see the plist | see the devops repository host manifest |
| `local.gt-forge.publisher` | `gt-forge` | see the plist | see the devops repository host manifest |
| `local.gt-forge.publisher-testpolicy` | `gt-forge` | see the plist | see the devops repository host manifest |
| `local.gt-jobhost.deploy.<rig>` and `local.gt-jobhost.open.<rig>` (one pair each for abc, fractals-nextjs and mango) | see the devops repository host manifest | see the devops repository host manifest | see the devops repository host manifest |
| `local.gastown.gt-root-expire` | see the devops repository host manifest | see the devops repository host manifest | see the devops repository host manifest |
| `local.forgejo-debris` | see the devops repository host manifest | see the devops repository host manifest | see the devops repository host manifest |
