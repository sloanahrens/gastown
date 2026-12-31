# The CI base image extension the landing gate needs (gt-zzo1g2): golangci-lint
# at the version the gastown Makefile pins, and jq 1.7.1, which the image's
# Debian jq 1.6 is too old for (internal/ci/preflight requires it).
#
# Build: `make ci-base-image CI_BASE_IMAGE=<runner image>`. The base is the
# runner image the operator builds from the host file
# ~/forgejo/runner-image/Dockerfile, which is outside this repo; this layer is
# the part gastown adds to it, and every check below fails the image build
# rather than one landing. The base must carry Node ${CI_NODE_MAJOR}.
#
# The base has no default: an empty CI_BASE_IMAGE fails the build before any
# stage runs, so an image cannot be tagged as the gate's without extending a
# named runner image.

ARG CI_BASE_IMAGE
FROM ${CI_BASE_IMAGE}

# The runner image's last USER is an unprivileged user, so the install steps
# below run as root, and the image ends as BASE_USER again. The default is ci,
# the user the runner image is built with; a base whose user is not ci passes
# BASE_USER to name it.
ARG BASE_USER=ci
USER root

# The pin comes from `make -s golangci-lint-version`, so the Makefile is its one
# home and an image is only ever built with the version `make lint` accepts. The
# test is the build's own check: a missing binary or another version fails here.
#
# The install writes its module and build caches under GOPATH and GOCACHE, which
# the runner image points at /home/ci, not /root. go clean empties those caches
# in this RUN, before the layer closes, so the layer does not carry them.
ARG GOLANGCI_LINT_VERSION
RUN test -n "${GOLANGCI_LINT_VERSION}" \
 && GOBIN=/usr/local/bin GOFLAGS= go install \
      "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}" \
 && test "$(golangci-lint version --short)" = "${GOLANGCI_LINT_VERSION#v}" \
 && go clean -cache -modcache \
 && rm -rf /root/go /root/.cache

# jq 1.7.1, the version internal/ci/preflight requires; Debian's 1.6 fails it.
# Pinned by digest and checked after download, and the test fails a rebuild
# that drops it. arm64: the runner host is Apple silicon.
ARG JQ_VERSION=1.7.1
ARG JQ_SHA256=4dd2d8a0661df0b22f1bb9a1f9830f06b6f3b8f7d91211a1ef5d7c4f06a8b4a5
RUN curl -fsSL -o /usr/local/bin/jq \
      "https://github.com/jqlang/jq/releases/download/jq-${JQ_VERSION}/jq-linux-arm64" \
 && echo "${JQ_SHA256}  /usr/local/bin/jq" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/jq \
 && test "$(jq --version)" = "jq-${JQ_VERSION}"

# uv for the openexec rig's gate (uv lock --check, uv sync, uv run pytest). It
# comes from this image, not the setup-uv action, whose default sends the job
# token to GitHub's API. Pinned by digest and checked after download; arm64 as
# the runner host is Apple silicon.
ARG UV_VERSION=0.14.0
ARG UV_SHA256=8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef
RUN curl -fsSL -o /tmp/uv.tar.gz \
      "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-aarch64-unknown-linux-gnu.tar.gz" \
 && echo "${UV_SHA256}  /tmp/uv.tar.gz" | sha256sum -c - && uvdir=$(mktemp -d) \
 && tar -xzf /tmp/uv.tar.gz -C "$uvdir" --strip-components=1 \
 && install -m 0755 "$uvdir/uv" /usr/local/bin/uv \
 && install -m 0755 "$uvdir/uvx" /usr/local/bin/uvx \
 && rm -rf "$uvdir" /tmp/uv.tar.gz \
 && test "$(uv --version | cut -d' ' -f2)" = "${UV_VERSION}"

# The Dolt the town's server runs, at its own path beside the base image's Dolt
# on PATH, which this layer leaves alone (gt-v9dxcy). The tarball is checked
# against SERVER_DOLT_SHA256, and the binary must report SERVER_DOLT_VERSION in
# its own Dolt root. The tarball and that root are removed in the same RUN.
ARG SERVER_DOLT_VERSION=2.7.5
ARG SERVER_DOLT_SHA256=56d1fbf89f173ba386421f13d401efce1dc1bd50f7f981ce37479b6aaa548d69
RUN curl -fsSL -o /tmp/dolt-server.tar.gz \
      "https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-arm64.tar.gz" \
 && echo "${SERVER_DOLT_SHA256}  /tmp/dolt-server.tar.gz" | sha256sum -c - && vdir=$(mktemp -d) \
 && tar -xzf /tmp/dolt-server.tar.gz -C "$vdir" dolt-linux-arm64/bin/dolt \
 && install -d -m 0755 /usr/local/lib/dolt-server \
 && install -m 0755 "$vdir/dolt-linux-arm64/bin/dolt" /usr/local/lib/dolt-server/dolt \
 && test "$(DOLT_ROOT_PATH="$vdir" /usr/local/lib/dolt-server/dolt version | head -n 1)" = "dolt version ${SERVER_DOLT_VERSION}" \
 && rm -rf "$vdir" /tmp/dolt-server.tar.gz

# The Go cache program a job's -cacheprog can run (gt-yiohwp): the make target
# cross-compiles it into bin/ beside this file, and the COPY installs it. The
# store is created here, owned by the job user, because a named volume first
# mounted at a path the image lacks is created root-owned (gt-9ui7q). Nothing
# sets GOCACHEPROG: the image carries the program and the job switches it on.
COPY bin/gt-gocacheprog /usr/local/bin/gt-gocacheprog
RUN chmod 0755 /usr/local/bin/gt-gocacheprog \
 && test -x /usr/local/bin/gt-gocacheprog \
 && install -d -o "${BASE_USER}" /home/ci/.cache/gt-gocacheprog

# The pinned bd the daemon's container tests need (gt-52zz4i), checked against its staged commit.
COPY --chmod=0755 bin/bd /usr/local/bin/bd
COPY bd.commit /tmp/bd.commit
RUN test -x /usr/local/bin/bd && commit=$(bd version --json | jq -r '.commit // .data.commit') \
 && test -n "$commit" && test "$commit" = "$(cat /tmp/bd.commit)" && rm -f /tmp/bd.commit

# A runner mounts these as named volumes, and Docker copies the image into an
# empty volume at first mount, so a foreign-owned entry leaves it unwritable by
# the job user (gt-n23opk). Create them for BASE_USER and fail on any such entry.
# find's output is assigned first so its own exit status is kept: a find error
# stops the chain, where `test -z "$(find ...)"` would read an error as clean.
RUN install -d -o "${BASE_USER}" /home/ci/go /home/ci/.cache/go-build /home/ci/.npm \
 && chown -R "${BASE_USER}" /home/ci/go /home/ci/.cache/go-build /home/ci/.npm \
 && out=$(find /home/ci/go /home/ci/.cache/go-build /home/ci/.npm ! -user "${BASE_USER}") && test -z "$out"

ARG CI_NODE_MAJOR=22
RUN node --version && test "$(node --version | cut -d. -f1)" = "v${CI_NODE_MAJOR}"

# PostgreSQL 16 server for the mango catalog integration test (ma-qbay). The
# major is pinned so the binary path is fixed, and the minor floats, because the
# PGDG repository drops old minors from the suite. The server stays off PATH and
# no cluster is created in the build. PGDG_KEY_SHA256 is the sha256 of the PGDG
# signing key (primary key fingerprint B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8),
# checked before apt trusts it; the downloaded key sits in a fresh mktemp
# directory removed in the same RUN.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
RUN pgdir=$(mktemp -d) \
 && curl -fsSL -o "$pgdir/pgdg.asc" https://www.postgresql.org/media/keys/ACCC4CF8.asc \
 && echo "${PGDG_KEY_SHA256}  $pgdir/pgdg.asc" | sha256sum -c - \
 && install -D -m 0644 "$pgdir/pgdg.asc" /etc/apt/keyrings/pgdg.asc \
 && echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt bookworm-pgdg main" > /etc/apt/sources.list.d/pgdg.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends postgresql-common \
 && sed -ri 's/^#?create_main_cluster.*/create_main_cluster = false/' /etc/postgresql-common/createcluster.conf \
 && grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf \
 && apt-get install -y --no-install-recommends postgresql-16 \
 && rm -rf "$pgdir" /etc/apt/keyrings/pgdg.asc /etc/apt/sources.list.d/pgdg.list \
 && rm -rf /var/lib/apt/lists/* \
 && test "$(/usr/lib/postgresql/16/bin/initdb --version | cut -d' ' -f3 | cut -d. -f1)" = 16

# Back to the base image's user, so the image runs as the user it was built on.
USER ${BASE_USER}
