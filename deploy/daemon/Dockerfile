# The gastown daemon image: the town's own gt, bd and om on the base the polecat
# image uses, running `gt daemon run` as a container (gt-qpeei.16).
#
# Built by internal/daemonimage's Builder.BuildImage, which passes this file with
# -f, the directory of the binaries as the context, and the tag gt-daemon:<rev>.
# Nothing is compiled here: the deployer cross-compiles the town's binaries on
# this Mac and fetches the pinned claude CLI and the pinned client tools, then
# COPYs them in, so the image is exactly the code the tag's rev names.
#
# The base image and the Dolt version are internal/templates/images.go's
# DaemonBaseImage and DoltVersion. TestDaemonDockerfileMatchesTheImageTable fails
# when this file and those constants disagree.

# The Dolt client, at the version the town's Dolt server runs, taken from the
# official Dolt image and copied into the image below. Nothing fetches it over
# the network here: a registry pull verifies every layer's digest, which a
# tarball downloaded inside a RUN would not have unless a sha256 were written out
# beside the version and kept in step with it.
ARG DOLT_VERSION=2.3.2
ARG DOLT_DIGEST=sha256:9a077bc9c8cb6604a6d458c734096b482735f640144e5665b36161d560f14861
FROM dolthub/dolt:${DOLT_VERSION}@${DOLT_DIGEST} AS dolt

FROM ubuntu:24.04

ENV DEBIAN_FRONTEND=noninteractive

# git and tmux are what the daemon's patrols run; ca-certificates is what its
# HTTPS calls verify against; openssh-client is the ssh git runs for a push over
# SSH, which app-promote does to GitHub with the promote keys; curl is what the
# ntfy push script posts with; tzdata is the zone database the compose file's
# TZ name is resolved from, so the container's clock and the daemon's log
# stamps can be the operator's zone rather than UTC (gt-gg9hv.34); lsof is the
# town-metrics plugin's count of the Dolt connections (internal/metrics/source_host.go).
# These seven are the only things installed.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git lsof openssh-client tmux tzdata \
    && rm -rf /var/lib/apt/lists/*

# The COPYs below are in layer order, and that order follows what a build
# changes (gt-5u0nps): every artifact a pin fixes first, the files built from the
# gastown commit last, so a commit that moves reuses each pinned layer instead of
# re-pushing it. TestDaemonImageSlimDaemonOrder holds the two groups apart in this
# order, and TestDaemonDockerfileCopyTriples holds the set of files copied.

# GitHub's host key, pinned in the system known_hosts that openssh-client reads.
# The file is staged in the build context by BuildImage, the same way the
# binaries are, because a COPY reads the context and nothing else. Host checking
# is never turned off here.
COPY ssh_known_hosts /etc/ssh/ssh_known_hosts

# The Dolt client, from the image above. It is a client only: the town's data
# stays on the Mac and the daemon reaches it over the socket, so no data
# directory is ever in this image.
COPY --from=dolt /usr/local/bin/dolt /usr/local/bin/dolt

# bd and om, built from their own pins rather than from this image's commit
# (BuildBinaries resolves BDSrc and OMSrc), so their layers survive a commit
# moving. bd is the binary a caller in the pod runs: before changing either path,
# read docs/state-and-secrets.md#the-town-state-claim, which states the two bd
# paths, and internal/gtwrap/forwarder.go, which resolves bd.real beside the
# wrapper the image installs as bd (gt-p4xncz).
COPY --chmod=0755 bd /usr/local/bin/bd.real
COPY --chmod=0755 om /usr/local/bin/om

# hm, the two devops reporters and the devops cloud check, cross-compiled for
# linux/arm64 by BuildTools from the commits the deployer pins. They sit in
# /usr/local/bin, not under a home directory: the container's HOME is /root,
# where a host's ~/go/bin and ~/.local/bin are not. The app list sits beside the
# cloud check because that is where cmd/cloudcheck looks for it.
COPY --chmod=0755 hm /usr/local/bin/hm
COPY --chmod=0755 devops-reporter /usr/local/bin/devops-reporter
COPY --chmod=0755 release-reporter /usr/local/bin/release-reporter
COPY --chmod=0755 cloudcheck /usr/local/bin/cloudcheck
COPY --chmod=0644 cloud-check.apps /usr/local/bin/cloud-check.apps

# The devops repository's ops/plugins at the same pin as the devops binaries
# above, staged by BuildTools as devops-plugins. There is no --chmod: each file
# keeps the mode it has at the pin (0755 for an executable, 0644 otherwise),
# which the build context carries, so the executable bits are not flattened.
COPY devops-plugins /usr/local/lib/gt/devops-plugins

# mango and the commit it was built from. mango's go-api links DuckDB through
# cgo, so BuildMango compiles it for linux/arm64 in a golang:1.27-bookworm
# container rather than cross-compiling it on the host. Its place in the town's
# runtime is gt-eijn2z's; this image only carries the two files here.
COPY --chmod=0755 mango/mango /usr/local/lib/gt/mango/mango
COPY --chmod=0755 mango/mango.sha /usr/local/lib/gt/mango/mango.sha

# The claude CLI om's reviewer runs, at the version templates.ClaudeCLIVersion
# names. The deployer's FetchClaudeCLI downloads it, verifies its sha256 against
# templates.ClaudeCLISHA256, and places it in the build context; nothing here
# downloads it or runs an install script for it.
COPY --chmod=0755 claude /usr/local/bin/claude

# The client tools the daemon execs for dispatch (openshell, kubectl) and for the
# tier sweep (docker, to the sweep engine through DOCKER_HOST): pinned linux-arm64
# downloads the deployer verifies by sha256 (templates.DaemonClientTools) and
# places in the build context. Nothing here downloads them. openshell goes to
# libexec, not bin: the gt copy below takes its name in bin (gt-1j4sds).
COPY --chmod=0755 openshell /usr/local/libexec/openshell
COPY --chmod=0755 docker /usr/local/bin/docker
COPY --chmod=0755 kubectl /usr/local/bin/kubectl

# The files built from the gastown commit itself, cross-compiled at the rev the
# image is tagged with and so the last COPYs in this file. The COPY sources are
# entries of the build context, which BuildImage sets to the output directory
# BuildBinaries wrote them to.
COPY --chmod=0755 gt /usr/local/bin/gt
# The same gt, installed as openshell: cmd/gt runs openshellhome.Run when it is
# called by that name, which gives the CLI at /usr/local/libexec/openshell a
# writable config folder. Callers in the pod run openshell by name and get this
# wrapper, so it must sit on the PATH at /usr/local/bin (gt-1j4sds).
COPY --chmod=0755 gt /usr/local/bin/openshell
# The forwarder the pod's bd calls reach, installed as bd: the layout note above
# bd.real owns the pair (gt-p4xncz).
COPY --chmod=0755 gt-wrap /usr/local/bin/bd
COPY --chmod=0755 trackerd /usr/local/bin/trackerd
COPY --chmod=0755 trackerbackup /usr/local/bin/trackerbackup

# The plugins the container daemon runs itself, cross-compiled for linux/arm64
# from the same rev as the binaries above: the town's plugin directories hold
# macOS builds the container cannot exec. polecat-image and hm-sync run only on
# the host, so they are not shipped here.
COPY --chmod=0755 plugins/app-promote/app-promote /usr/local/lib/gt/plugins/app-promote/app-promote
COPY --chmod=0755 plugins/town-metrics/town-metrics /usr/local/lib/gt/plugins/town-metrics/town-metrics

# The scratch town's first start runs a dolt preflight that copies git's global
# user.name and user.email into dolt's config, and fails the install without them
# (internal/cmd/install.go). A host has a person's identity to copy; an image has
# none, so the image carries one. It is the daemon's, never a person's name or
# address. Each RUN writes the config of the user it builds as, which is root
# while no USER instruction is set; the container runs as that same user, so a
# USER added later would leave the identity in a home the container does not read.
# TestDaemonDockerfileRunsAsRootWhereItsIdentityIs fails on any USER instruction.
RUN git config --global user.name gt-daemon
RUN git config --global user.email gt-daemon@gastown.local

# The entrypoint is a gt subcommand rather than a shell script: it refuses to
# start without a town on the bind mount, so a missing mount never turns into a
# fresh town. The subcommand is added by gt-qpeei.26; until it lands, gt rejects
# it and the container exits, so no container runs this image yet.
ENTRYPOINT ["gt", "daemon", "container-entrypoint"]
