# Gas Town polecat image for OpenShell sandboxes.
#
# Build: `make polecat-image` stages the build context from the pins (the
# command in internal/polecat/imagectx cross-compiles gt and bd into the
# context's bin/), then runs docker build on that context and tags
# gastown-polecat:<short sha> and :dev.
#
# The image carries the Claude Code CLI, the Go toolchain and git, plus the
# town's own binaries from bin/. OpenShell ignores ENTRYPOINT and
# CMD: the sandbox runtime starts the main process given on
# `openshell sandbox create -- ...`.
#
# Every download is pinned to a version and checked against a digest recorded
# here, and every external image stage is pinned by digest. Update a digest only
# together with the version it belongs to.
# The hosts the build reaches: registry-1.docker.io (ubuntu), forgejo:3000 (docker-cli, or docker.io when POLE_DOCKER_CLI_IMAGE overrides the mirror), snapshot.ubuntu.com, apt.postgresql.org and www.postgresql.org, deb.nodesource.com, registry.npmjs.org, ftp.gnu.org, go.dev, github.com, proxy.golang.org and sum.golang.org.

# The Docker client, for the tier-sweep runner's container-backed packages:
# internal/testutil decides Docker is available with `docker info`, and the
# runner reaches the town's engine over TCP, never a mounted socket. The client
# is copied from the engine image the sweep's Docker-in-Docker sidecar runs
# (internal/templates/images.go SweepDindImage), pinned by that image's index
# digest: a registry pull verifies every layer, where a tarball fetched in a
# RUN is verified only if a sha256 is written out beside it and kept in step.
# Only the client binary reaches the image below, so a sandbox gets a CLI and
# no daemon (gt-9lmam). TestPolecatImageInstallsDockerCLIPinned keeps
# DOCKER_CLI_IMAGE's default equal to SweepDindImage's. When the town registry,
# and with it docker-mirror, is lost, build against the upstream index the
# mirror was copied from (internal/templates/images.go SweepDockerUpstreamImage):
#
#	make polecat-image POLE_DOCKER_CLI_IMAGE=docker.io/library/docker@sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c
ARG DOCKER_CLI_DIGEST=sha256:4841370c4591cb771614a7766d4a539ea0d36ea437a960f652e947c1b13962fc
ARG DOCKER_CLI_IMAGE=forgejo:3000/bot-registry/docker-mirror@${DOCKER_CLI_DIGEST}
# The index digest of ubuntu:24.04, read from registry-1.docker.io on 2026-12-16
# (the image was created 2026-12-14T21:29Z). The final stage's FROM names it, so
# the base cannot move under the dated apt snapshot UBUNTU_SNAPSHOT reads.
ARG UBUNTU_BASE_DIGEST=sha256:71ce974fca8456629225ce15108a7d8907a5a24da3afc1d45936d043dbf0d8eb
FROM ${DOCKER_CLI_IMAGE} AS docker-cli

# GNU Make 4.4.1 built from source: Ubuntu's Make 4.3 fails inside OpenShell
# sandboxes because its recipe child calls setresuid/setresgid with unchanged
# ids, which the sandbox seccomp filter denies (NVIDIA/OpenShell#4102). 4.4.1
# does not make that call.
FROM ubuntu:24.04 AS make-build
ARG MAKE_VERSION=4.4.1
# sha256 of make-4.4.1.tar.gz as fetched from ftp.gnu.org on 2026-10-22.
ARG MAKE_SHA256=dd16fb1d67bfab79a72f5e8390735c49e3e8e70b4945a15ab1f81ddb78658fb3
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends build-essential ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && cd /tmp && curl -fsSL -o make.tar.gz "https://ftp.gnu.org/gnu/make/make-${MAKE_VERSION}.tar.gz" \
    && echo "${MAKE_SHA256}  make.tar.gz" | sha256sum -c - \
    && tar xzf make.tar.gz \
    && cd "make-${MAKE_VERSION}" && ./configure --prefix=/usr/local >/dev/null && make -j4 >/dev/null \
    && cp make /usr/local/bin/make

FROM ubuntu:24.04@${UBUNTU_BASE_DIGEST}

# UBUNTU_SNAPSHOT is the one knob for the apt archive this stage reads: the dated
# snapshot of noble, so a pinned version stays installable after Ubuntu supersedes
# it. It must not be earlier than the image UBUNTU_BASE_DIGEST names, or apt tries
# to downgrade libc6 and fails. LIBICU_VERSION and LSOF_VERSION below are the
# versions this snapshot serves (read 2026-12-16 from
# https://snapshot.ubuntu.com/ubuntu/20261215T000000Z/dists/noble-updates/main/binary-arm64/Packages.gz:
# libicu-dev 74.2-1ubuntu3.3; lsof 4.95.0-1build3 in noble main).
ARG UBUNTU_SNAPSHOT=20261215T000000Z

ARG GO_VERSION=1.27.1
# GO_FLOOR is the highest `go` line of the rigs' go.mod files. make polecat-image
# takes it from the staged seed sources (internal/polecat/imagectx) and passes it in.
# There is no default: an image built without it fails the check below.
ARG GO_FLOOR
# sha256 of go1.27.1.linux-arm64.tar.gz and go1.27.1.linux-amd64.tar.gz, as listed
# by https://go.dev/dl/?mode=json&include=all and matching the tarballs' own bytes,
# checked on 2026-10-23. Update a digest only together with GO_VERSION.
ARG GO_SHA256_ARM64=3450b45a3f9ee8568792736a5c5e70a1f2e9b36c35a8f74958c03e51d7d92bec
ARG GO_SHA256_AMD64=63d339f0da5ab53635a56f2490a7984dfe12dfcff22ad749f63edaf590168445
ARG NODE_MAJOR=22
ARG NODE_VERSION=22.23.4-1nodesource1
# sha256 of https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key on 2026-10-22.
ARG NODESOURCE_KEYFILE_DIGEST=b42e0321dabdc24e892115da705cf061167eac12a317f23d329862d0aa0a271d
ARG PG_MAJOR=17
ARG PG_VERSION=17.11-1.pgdg24.04+2
# sha256 of https://www.postgresql.org/media/keys/ACCC4CF8.asc as served, computed on
# the host on 2026-10-25 (primary key fingerprint B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8).
# Update a digest only together with PG_VERSION.
ARG PGDG_KEYFILE_DIGEST=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
ARG CLAUDE_CODE_VERSION=2.1.309
ARG GOLANGCI_LINT_VERSION=v2.13.2
# libicu-dev supplies the ICU headers dolthub/go-icu-regex's cgo build needs; a
# sandbox that builds that package fails without them (gt-gu1b7).
# Version read with `apt-cache policy libicu-dev` in ubuntu:24.04 on 2026-12-16;
# re-read it if the base image tag moves or noble supersedes the candidate, since
# the exact pin fails the build once superseded.
ARG LIBICU_VERSION=74.2-1ubuntu3.3
# lsof lets the sweep runner's doltserver integration test name the process that
# holds a port (internal/doltserver TestIntegrationProcessIdentity); the image
# has neither lsof nor ss otherwise. Version read the same way as LIBICU_VERSION,
# with `apt-cache policy lsof`, on 2026-11-01.
ARG LSOF_VERSION=4.95.0-1build3

ENV DEBIAN_FRONTEND=noninteractive

# The stock sources install ca-certificates first, since the base image has no CA
# bundle and the snapshot is https only. Then the stock file is replaced by one
# deb822 stanza that reads the dated snapshot, so the pins below come from it.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && printf "Types: deb\nURIs: https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}\nSuites: noble noble-updates noble-security\nComponents: main universe\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n" > /etc/apt/sources.list.d/ubuntu.sources \
    && rm -rf /var/lib/apt/lists/*

RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential ca-certificates curl git gnupg jq openssh-client \
    "libicu-dev=${LIBICU_VERSION}" "lsof=${LSOF_VERSION}" \
    ripgrep shellcheck tmux unzip xz-utils \
    && rm -rf /var/lib/apt/lists/*

# Node.js from NodeSource (signing key checked by digest, package version
# pinned) and the Claude Code CLI at a pinned version (npm verifies the
# registry's integrity hash for a pinned version). The Node headers
# /usr/include/node serve only a native addon build, which nothing here does:
# claude is a prebuilt binary and npm is the install tool. They are deleted in
# this same RUN, so no layer holds them (gt-grcdef).
RUN mkdir -p /etc/apt/keyrings \
    && curl -fsSL -o /tmp/nodesource.key https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key \
    && echo "${NODESOURCE_KEYFILE_DIGEST}  /tmp/nodesource.key" | sha256sum -c - \
    && gpg --dearmor -o /etc/apt/keyrings/nodesource.gpg < /tmp/nodesource.key && rm /tmp/nodesource.key \
    && echo "deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_${NODE_MAJOR}.x nodistro main" \
       > /etc/apt/sources.list.d/nodesource.list \
    && apt-get update && apt-get install -y --no-install-recommends "nodejs=${NODE_VERSION}" \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
    && npm cache clean --force \
    && rm -rf /usr/include/node

# PostgreSQL 17 server binaries from PGDG for the tracker's integration tests
# (signing key checked by digest, package version pinned). The package would create
# a default cluster at install, so cluster creation is switched off first: no
# service runs and no data directory is made here. Tests make their own cluster in a temp dir.
# PG_VERSION was taken from the noble-pgdg Packages index on 2026-10-25, on the host.
#
# The package pulls libllvm19 for query JIT, and its library, llvmjit.so and the
# bitcode are most of what this layer adds. With the files deleted PostgreSQL 17
# starts, and a query with jit forced on and every cost threshold at 0 returned
# the same result with no error (measured 2026-11-18); with the files deleted and
# defaults (jit on), a query planned at cost 222001, above jit_above_cost 100000,
# returned its plain result with no error (measured 2026-11-30 on the live image).
# jit = off is the image default, written below, so the deleted library is never
# needed. The files are removed in this same RUN: a later `rm` would add a layer
# that still holds them and save nothing. The glob takes any multiarch directory
# and any libLLVM version, so a version bump cannot leave the library behind, and
# a libLLVM symlink is resolved with readlink -f before the rm so its target does
# not stay either. dpkg still lists the removed files, which is accepted: nothing
# reinstalls or checks them.
RUN mkdir -p /etc/apt/keyrings /etc/postgresql-common /etc/postgresql/${PG_MAJOR}/main/conf.d \
    && printf 'create_main_cluster = false\n' > /etc/postgresql-common/createcluster.conf \
    && curl -fsSL -o /tmp/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && echo "${PGDG_KEYFILE_DIGEST}  /tmp/pgdg.asc" | sha256sum -c - \
    && gpg --dearmor -o /etc/apt/keyrings/pgdg.gpg < /tmp/pgdg.asc && rm /tmp/pgdg.asc \
    && echo "deb [signed-by=/etc/apt/keyrings/pgdg.gpg] https://apt.postgresql.org/pub/repos/apt noble-pgdg main" \
       > /etc/apt/sources.list.d/pgdg.list \
    && apt-get update && apt-get install -y --no-install-recommends "postgresql-${PG_MAJOR}=${PG_VERSION}" \
    && rm -rf /var/lib/apt/lists/* \
    && printf 'jit = off\n' > /etc/postgresql/${PG_MAJOR}/main/conf.d/jit.conf \
    && rm -f /usr/lib/postgresql/${PG_MAJOR}/lib/llvmjit.so \
    && rm -rf /usr/lib/postgresql/${PG_MAJOR}/lib/bitcode \
    && for lib in /usr/lib/*-linux-gnu/libLLVM.so.*; do \
         rm -f "$(readlink -f "$lib")" "$lib"; \
       done

# Go from the official tarball, checked against the published digest. The test,
# api, misc and doc trees no build or `go vet` reads, so they are deleted in this
# RUN: a later `rm` would leave a layer holding them. src and pkg stay, because
# the toolchain and the standard library need them (gt-grcdef).
RUN ARCH=$(dpkg --print-architecture) \
    && case "$ARCH" in arm64) SHA="$GO_SHA256_ARM64" ;; amd64) SHA="$GO_SHA256_AMD64" ;; *) echo "unsupported arch $ARCH" >&2; exit 1 ;; esac \
    && curl -fsSL -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" \
    && echo "${SHA}  /tmp/go.tgz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tgz && rm /tmp/go.tgz \
    && rm -rf /usr/local/go/test /usr/local/go/api /usr/local/go/misc /usr/local/go/doc

# The Dolt client, at the version the town's server runs (internal/templates/
# images.go DoltVersion, which TestPolecatImageInstallsDoltPinned keeps equal to
# DOLT_VERSION): the sweep runner's internal/doltserver, internal/deps
# and internal/cmd tests start or check a server and need it on PATH (gt-q7wkn).
ARG DOLT_VERSION=2.3.2
# sha256 of dolt-linux-arm64.tar.gz and dolt-linux-amd64.tar.gz at
# https://github.com/dolthub/dolt/releases/download/v2.3.2/, read from the
# release page and re-computed from each tarball on the host on 2026-10-31.
# Update a digest only together with DOLT_VERSION.
ARG DOLT_SHA256_ARM64=b2231e84e06adf95ea81c6e889409ee7a72de5a96cb03bbf1bf3433ac763cf9c
ARG DOLT_SHA256_AMD64=7a2949fa2b2b3799ee1e57e6d64519a8d65d675fd832f6469d4e07e5a1c72b14
RUN ARCH=$(dpkg --print-architecture) \
    && case "$ARCH" in arm64) SHA="$DOLT_SHA256_ARM64" ;; amd64) SHA="$DOLT_SHA256_AMD64" ;; *) echo "unsupported arch $ARCH" >&2; exit 1 ;; esac \
    && curl -fsSL -o /tmp/dolt.tgz "https://github.com/dolthub/dolt/releases/download/v${DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz" \
    && echo "${SHA}  /tmp/dolt.tgz" | sha256sum -c - \
    && tar -C /tmp -xzf /tmp/dolt.tgz \
    && install -m 0755 "/tmp/dolt-linux-${ARCH}/bin/dolt" /usr/local/bin/dolt \
    && rm -rf /tmp/dolt.tgz "/tmp/dolt-linux-${ARCH}"

# The town server's Dolt, off PATH, as ci-base carries it (gt-vlmhim): the tier
# sweep runs in this image. The tarball is checked against its digest before the
# install. The version test sets DOLT_ROOT_PATH to the temporary directory, which
# points `dolt version` away from the image's Dolt root. The RUN fails unless the
# first line of that output is `dolt version SERVER_DOLT_VERSION`.
ARG SERVER_DOLT_VERSION=2.7.2
# sha256 of the arm64 and amd64 tarballs of the SERVER_DOLT_VERSION release. Change
# a digest only with the version.
ARG SERVER_DOLT_SHA256_ARM64=5498898fdb4b93ce69deb9e32fb9e0fbaceb734657e6013afc0e914ae9c10afe
ARG SERVER_DOLT_SHA256_AMD64=72825a65d96bf0a0967ec408ad43bc21afc9b1c899b84cb84344a35f567fb11f
RUN ARCH=$(dpkg --print-architecture) \
    && case "$ARCH" in arm64) SHA="$SERVER_DOLT_SHA256_ARM64" ;; amd64) SHA="$SERVER_DOLT_SHA256_AMD64" ;; *) echo "unsupported arch $ARCH" >&2; exit 1 ;; esac \
    && curl -fsSL -o /tmp/dolt-server.tgz "https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz" \
    && echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - \
    && vdir=$(mktemp -d) \
    && tar -C "$vdir" -xzf /tmp/dolt-server.tgz "dolt-linux-${ARCH}/bin/dolt" \
    && install -d -m 0755 /usr/local/lib/dolt-server \
    && install -m 0755 "$vdir/dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt \
    && test "$(DOLT_ROOT_PATH="$vdir" /usr/local/lib/dolt-server/dolt version | head -n 1)" = "dolt version ${SERVER_DOLT_VERSION}" \
    && rm -rf "$vdir" /tmp/dolt-server.tgz

# The Docker client, from the image above: the CLI alone. The engine's dockerd
# and containerd stay out of this image, so a seat that runs it gets no daemon
# and no new capability (gt-9lmam).
COPY --from=docker-cli /usr/local/bin/docker /usr/local/bin/docker

# Refuse the image when its Go is below GO_FLOOR (see go-floor.sh for the rule).
COPY go-floor.sh /usr/local/lib/gastown/go-floor.sh
RUN bash /usr/local/lib/gastown/go-floor.sh check "$GO_FLOOR"

# The test engineering standard (docs/standards/test-engineering.md at the build commit).
COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md
# The COPY leaves /etc/gt at 0644 (moby/buildkit#5943); root sets it searchable here.
RUN chmod 0755 /etc/gt

# GNU Make 4.4.1 ahead of /usr/bin/make on PATH (see the make-build stage).
COPY --from=make-build /usr/local/bin/make /usr/local/bin/make
# The same binary as /usr/bin/make too, so a restricted PATH never finds Ubuntu's
# 4.3. Why: TestIntegrationPolecatImageReplacesTheDistroMake.
RUN ln -sf /usr/local/bin/make /usr/bin/make \
    && /usr/bin/make --version | head -1 | grep -q 'GNU Make 4.4.1' \
    && /bin/make --version | head -1 | grep -q 'GNU Make 4.4.1'

# golangci-lint at the version the gastown Makefile pins (GOLANGCI_LINT_VERSION);
# make lint refuses to run without it, and gt done runs make presubmit. The Go
# module proxy verifies the module against the checksum database. -ldflags='-s -w'
# strips debug sections no linter run reads (gt-grcdef).
RUN GOBIN=/usr/local/bin GOFLAGS= /usr/local/go/bin/go install -ldflags='-s -w' "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}" \
    && rm -rf /root/go /root/.cache

# Unseeded, writable Go cache defaults for pods with no cache claim (the sweep
# runner); a sandbox with a claim overrides them through the contract (gt-nposw).
ENV GOCACHE=/tmp/gocache GOMODCACHE=/tmp/gomodcache

# Non-root sandbox user; OpenShell runs the workload as the image USER and
# uses /sandbox as the workspace.
RUN userdel -r ubuntu 2>/dev/null || true \
    && groupadd -g 1000 sandbox \
    && useradd -m -u 1000 -g 1000 -s /bin/bash sandbox \
    && mkdir -p /sandbox /sandbox/.cache/go-build /sandbox/go \
    && chown -R sandbox:sandbox /sandbox

# The OpenShell Kubernetes driver runs the workload as uid/gid 10001, not as the
# image USER, so that uid needs a name too: without it `id -un`, `ls -l`, chown
# and git or ssh lookups of the current user fail ("unknown userid 10001").
# Home is the shared /sandbox, which already exists and is world-writable.
RUN groupadd -g 10001 polecat \
    && useradd -M -u 10001 -g 10001 -d /sandbox -s /bin/bash polecat

# Town binaries, cross-compiled by `make polecat-image` (CGO_ENABLED=0 linux/arm64).
# The mode is set in the COPY itself: a RUN chmod on these files would rewrite
# each one into a second layer (TestPolecatImageSetsBinaryModesWithCopyChmod).
# The pinned bd comes before gt: a layer rebuilds when an earlier layer or its
# own content changes, and gt changes with every commit where the pinned bd does
# not, so bd first keeps the bd layer cached and out of the push (gt-kgm97c).
COPY --chmod=0755 bin/bd /usr/local/bin/bd
COPY --chmod=0755 bin/gt /usr/local/bin/gt
# The helper subcommands the Kubernetes cache Jobs run (trim-paths, seed-clone,
# seed-cache); the polecat-image plugin runs this same binary.
COPY --chmod=0755 bin/polecat-image /usr/local/bin/polecat-image
# The entrypoint a tier-sweep runner container runs (cmd/sweep-run, gt-q7wkn); its
# path is sweeprunner.RunnerCommand, which TestPolecatImageCopiesTheSweepRunner
# keeps equal to this COPY's target.
COPY --chmod=0755 bin/sweep-run /usr/local/bin/sweep-run
# The Go cache program (cmd/gt-gocacheprog) the seat and sweep caches count their
# hits and misses through. Nothing here points GOCACHEPROG at it: a setting that
# uses it belongs to the caller, not the image.
COPY --chmod=0755 bin/gt-gocacheprog /usr/local/bin/gt-gocacheprog

# -gcflags is part of Go's build cache key: it must equal the seed job's flag (cachevol.GoCompileFlags).
ENV PATH="/usr/local/go/bin:/sandbox/go/bin:${PATH}" \
    GOPATH=/sandbox/go \
    GOFLAGS="-p=4 -gcflags=all=-dwarf=false" \
    BD_DISABLE_METRICS=1 \
    DO_NOT_TRACK=1 \
    DISABLE_AUTOUPDATER=1 \
    HOME=/sandbox \
    TERM=xterm-256color

USER sandbox
WORKDIR /sandbox
