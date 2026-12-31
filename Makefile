.PHONY: build install gt-installer install-local uninstall check-forward-only check-no-downgrade check-version-tag check-install-path clean test test-slow test-integration test-integration-wall test-makefile check-up-to-date lint lint-tools golangci-lint-version ci-base-image ci-browser-image docs-lint bd-command-tree gate gate-lint gate-branch-checks gate-test tier-check presubmit exec-tax-preflight polecat-image polecat-seed-stage polecat-seed-pins polecat-caches polecat-node-prune openshell-providers

# The gate (docs/testing.md, "The gate"). Three tiers, each one target, and
# every caller runs them verbatim: CI, gt done, the land path and a human at a
# shell.
#
#   make gate              the landing gate: the exec-tax preflight (a warning
#                          at worst, gt-2ycne.1) and the four branch checks
#                          first and alone, then `go build ./...`, then the
#                          unit tier: `go test -timeout 20m ./...` over every
#                          package, with -p and GOMAXPROCS both taken from the
#                          CPU quota (gt-g9fnsa), through go test's result
#                          cache (there is no slow tier: internal/cmd and
#                          internal/beads run here since gt-ik4a1.9;
#                          gt-s1vff). The gate runs no budget runner and
#                          measures no wall, CPU or idle time, so a landing is
#                          never refused for contention (gt-z7qtk). Prints its
#                          wall time at the end. Beside the unit tier it runs
#                          lint (concurrency held to 4 on the changed files),
#                          the machine-readable stdout check (its build held
#                          to -p=2 through GOFLAGS), the integration vet (`go
#                          run ./internal/testpolicy/cmd/integrationvet`,
#                          which type-checks what the tag adds, gt-w3aby) and
#                          the red-on-base check.
#   make tier-check        the unit tier through the budget runner, whose only
#                          caller it is: the runner judges each package's CPU
#                          budget and wall time, and a wall overrun fails
#                          (-strict-wall), so the drift the gate cannot see is
#                          still caught (gt-z862q). Run it on a quiet
#                          host from the post-landing job or a daily one, never
#                          as a landing gate. No lint or build stage.
#                          Never starts a container and never takes the
#                          container-gate slot: the recipe writes
#                          GT_TEST_DOCKER=0 itself, so an inherited value cannot
#                          turn containers on. Do not wrap it in `gt slot run`.
#   make presubmit         gt done's pre-submit check (gt-ssyxd). Before
#                          changing presubmit, read the comment above its
#                          target: it lists the steps in order and why each
#                          runs. The landing worker runs `make gate` on the
#                          merged tree, so this is the cheap first look, not
#                          the gate. No containers, no slot.
#   make test-slow         the post-landing check: the gate, then the shell
#                          tests (the shelltier Go runner, which `make
#                          test-makefile` also runs alone), with
#                          GT_TEST_DOCKER=0. No containers, no slot. The
#                          landing worker runs it as the rig's
#                          merge_queue.post_land_command; the name is kept
#                          for that setting (gt-ik4a1.9).
#   make test-integration  the integration tier: -tags integration over ./...,
#                          then every package in internal/testpolicy/docker.txt
#                          whole, with GT_TEST_DOCKER=1. It starts containers,
#                          so run it under `gt slot run`.
#   make test-integration-wall
#                          test-integration with a wall report (gt-ik4a1.4.5):
#                          the same two commands, each -json -count=1, through
#                          one tierwall run that prints a line per package,
#                          slowest first, then the tier's wall against the 90s
#                          the post-merge cadence waits for (gt-ik4a1.4). -count=1
#                          keeps it an uncached run, so the wall cannot come
#                          from the test cache (gt-gq4gl). Nothing fails on
#                          wall unless TIERWALL_FLAGS asks. It starts
#                          containers, so run it under `gt slot run`.
#   make test              all three, in that order, for a human. It starts
#                          containers, so run it under `gt slot run`.
#
# Exit codes, for all: 0 means green. Anything else means red: make exits 2
# when a recipe fails, and 130 when interrupted. Decide on the exit code only,
# never on the output. For a human reading the log: a lint failure ends with
# make's own error line for the lint target, and a later stage ends with a
# `gate: FAILED at <stage>` line on stderr.

BINARY := gt
BUILD_DIR := .
INSTALL_DIR := $(HOME)/.local/bin

# Get version info for ldflags.
# Dirty detection is aligned with the rebuild_gt job's guard (excludes
# .beads/, whose config.yaml churns from bd's own writes and isn't part of
# what 'make build' produces) — otherwise every build stamps '-dirty' even
# when the tree the guard considers clean. See internal/daemon/rebuild_gt.go.
GIT_DESCRIBE := $(shell git describe --tags --always 2>/dev/null)
GIT_DIRTY := $(shell git status --porcelain --untracked-files=no -- . ':(exclude).beads' 2>/dev/null)
ifeq ($(GIT_DESCRIBE),)
VERSION := dev
else ifeq ($(strip $(GIT_DIRTY)),)
VERSION := $(GIT_DESCRIBE)
else
VERSION := $(GIT_DESCRIBE)-dirty
endif
# STAMP_LEN is the length of the commit stamp gt records: the first STAMP_LEN
# characters of the full sha, the rule internal/buildstamp.Len holds on the Go
# side. Git's own abbreviation is not used: its length grows with the object
# count, which would split the stamp between the installed gt and the image
# (gt-ian66).
STAMP_LEN := 9
HEAD_STAMP := $(shell git rev-parse --verify --quiet HEAD 2>/dev/null | cut -c1-$(STAMP_LEN))
COMMIT := $(or $(HEAD_STAMP),unknown)
# Empty on a detached HEAD: symbolic-ref names no branch, where rev-parse --abbrev-ref prints "HEAD".
BRANCH := $(shell git symbolic-ref --short -q HEAD 2>/dev/null)
BUILD_TIME := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

LDFLAGS := -s -w \
           -X github.com/steveyegge/gastown/internal/cmd.Version=$(VERSION) \
           -X github.com/steveyegge/gastown/internal/cmd.Commit=$(COMMIT) \
           -X github.com/steveyegge/gastown/internal/cmd.Branch=$(BRANCH) \
           -X github.com/steveyegge/gastown/internal/cmd.BuildTime=$(BUILD_TIME) \
           -X github.com/steveyegge/gastown/internal/cmd.BuiltProperly=1

# A seat's shell names the shared link /sandbox/gt/work, and Go's build cache
# key holds the working path, so a PWD that resolves to $(CURDIR) is left alone
# and every seat keeps one cache key (gt-z12wep, gt-1ir826). Only a PWD naming
# some other directory is replaced by getcwd's physical path, so children never
# run under a stale PWD (gt-15ix74).
ifneq ($(realpath $(PWD)),$(CURDIR))
export PWD := $(CURDIR)
endif

# ICU4C detection for macOS (required by go-icu-regex transitive dependency).
# Homebrew installs icu4c as a keg-only package, so headers/libs aren't on the
# default search path. Auto-detect the prefix and export CGo flags.
ifeq ($(shell uname),Darwin)
  ICU_PREFIX := $(shell brew --prefix icu4c 2>/dev/null)
  ifneq ($(ICU_PREFIX),)
    export CGO_CPPFLAGS += -I$(ICU_PREFIX)/include
    export CGO_LDFLAGS  += -L$(ICU_PREFIX)/lib
  endif
endif

build:
	go build -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) ./cmd/gt
	@# A plugin's binary is a build artifact that lives beside its plugin.md:
	@# the runner execs it there and gt plugin sync copies the directory, so an
	@# install that skips this leaves the runtime copy with no entry point.
	@mkdir -p plugins/app-promote/bin
	go build -ldflags "$(LDFLAGS)" -o plugins/app-promote/bin/app-promote ./plugins/app-promote
	@mkdir -p plugins/polecat-image/bin
	go build -ldflags "$(LDFLAGS)" -o plugins/polecat-image/bin/polecat-image ./plugins/polecat-image
	@mkdir -p plugins/town-metrics/bin
	go build -ldflags "$(LDFLAGS)" -o plugins/town-metrics/bin/town-metrics ./plugins/town-metrics

# golangci-lint must be built with a Go >= go.mod's version and understand .golangci.yml version 2;
# a stale ~/go/bin/golangci-lint fails every run with "can't load config" (2026-09-17). `make lint-tools`
# installs the pinned version with the current toolchain.
GOLANGCI_LINT_VERSION ?= v2.13.2

# Installs the pin only when PATH does not already carry it, so a gate run on
# the CI base image, which carries it, compiles nothing (gt-zzo1g2).
lint-tools:
	@go run ./cmd/lintpin install -pin "$(GOLANGCI_LINT_VERSION)"

# The pin, for the ci-base image build (gt-zzo1g2): ci-base-image and the image
# recipe take it from here, so the version lives in one place.
golangci-lint-version:
	@echo "$(GOLANGCI_LINT_VERSION)"

# The CI base image extension the gate needs (gt-zzo1g2): golangci-lint at the
# pin, and jq 1.7.1, which the image's Debian jq 1.6 is too old for
# (internal/ci/preflight requires it). CI_BASE_IMAGE names the runner image it
# extends; the base is a host artifact outside this repo, so there is no
# default. Needs docker and an operator, like polecat-image: no target here runs
# in the gate.
CI_BASE_IMAGE ?=
CI_BASE_TAG ?= ci-base:gate-tools
CI_BASE_CONTEXT ?= deploy/ci-base

# One recipe line: make runs a line that holds $(MAKE) even under -n, so the
# guard and the pin read share a line and an empty base is refused first. The
# cache program is cross-compiled and bd staged into the build context before
# the image build, and both are removed after it, so neither is committed (gt-yiohwp, gt-52zz4i).
ci-base-image:
	@test -n "$(CI_BASE_IMAGE)" || { echo "ci-base-image: CI_BASE_IMAGE is empty, so there is no runner image to extend: name the image ~/forgejo/runner-image builds" >&2; exit 2; }; \
	pin="$$($(MAKE) -s golangci-lint-version)"; \
	mkdir -p "$(CI_BASE_CONTEXT)/bin"; \
	trap 'rm -f "$(CI_BASE_CONTEXT)/bd.commit"' EXIT; \
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$(CI_BASE_CONTEXT)/bin/gt-gocacheprog" ./cmd/gt-gocacheprog || { rm -rf "$(CI_BASE_CONTEXT)/bin"; exit 1; }; \
	go run ./internal/polecat/imagectx/cmd/build -bd-only -out "$(abspath $(CI_BASE_CONTEXT))" || { rm -rf "$(CI_BASE_CONTEXT)/bin"; exit 1; }; \
	docker build --build-arg CI_BASE_IMAGE="$(CI_BASE_IMAGE)" \
		--build-arg GOLANGCI_LINT_VERSION="$$pin" \
		-t "$(CI_BASE_TAG)" "$(CI_BASE_CONTEXT)"; \
	rc=$$?; rm -rf "$(CI_BASE_CONTEXT)/bin"; exit $$rc

# A job image that is ci-base plus Chromium for the fractals staging flight
# check; needs docker and an operator, and is not part of the gate.
ci-browser-image:
	@test -n "$(CI_BASE_IMAGE)" || { echo "ci-browser-image: CI_BASE_IMAGE is empty, so there is no ci-base image to extend: name the image ci-base-image builds" >&2; exit 2; }
	docker build --build-arg CI_BASE_IMAGE="$(CI_BASE_IMAGE)" -t ci-browser:latest deploy/ci-browser

# The OpenShell polecat sandbox pieces an operator runs by hand (claude-q3f.9).
# deploy/polecat lands from the crew branch; no target below runs in the gate.

# What the sandbox profiles name: gastown-polecat:dev is the moving tag a
# profile points at, and the short sha is the rollback pin beside it.
POLE_IMAGE ?= gastown-polecat
POLE_TAG ?= $(or $(HEAD_STAMP),dev)
# The commit the image's gt is built from. Prepare refuses a sandbox whose label
# differs from the installed gt's commit (gt-pmxo9), so the label is the full sha.
# The build compiles the working tree, so the label is only true of a tree with no
# changes: polecat-image refuses one that has any (gt-9fz0k).
POLE_COMMIT := $(shell git rev-parse HEAD 2>/dev/null)
# The image's bd is built at the commit deploy/daemon/image-pins names for bd,
# fetched by URL, and the Go floor is the highest `go` line of the seeded rigs'
# go.mod files; internal/polecat/imagectx stages both (gt-gg9hv.33). No checkout
# of bd or a rig is read from the town for the image.
POLE_TOWN ?= $(HOME)/gt
# The directory the build context is staged in. The command refuses a directory
# that is not empty, so the recipe clears it first; deploy/polecat/.gitignore
# keeps it out of the tree.
POLE_CONTEXT ?= $(CURDIR)/deploy/polecat/context
# The rigs whose Go build and module caches the image is seeded with (gt-ieuvf).
# A pinned sha, not the rig's moving HEAD, keeps the seed layer's cache key (and
# so the image publish time) stable until the pins change: `make
# polecat-seed-pins` re-pins to each rig's current canonical checkout, weekly or
# when a go.sum changes.
# beads is seeded because internal/storage/uow's tests import
# github.com/DATA-DOG/go-sqlmock, and a beads polecat's presubmit has no
# network (hq-smfiv).
POLE_SEED_RIGS ?= gastown devops beads
POLE_SEED_PINS ?= deploy/polecat/seed-pins
POLE_SEED_DIR ?= $(CURDIR)/deploy/polecat/seed
# The rig this repo is: its seed is the commit the image is built at, never a
# pin, so a sandbox always has the modules of the gt it runs (gt-1rz2r).
POLE_SEED_BUILD_RIG ?= gastown
# The checkout the build rig's sources are read from: the one make runs in,
# whose HEAD is POLE_COMMIT, because polecat-image refuses a tree with any
# change (gt-omnuhc). The fixture towns in the retired makefile-gate shell test (deleted by gt-u560q.28) and
# internal/makegate keep their own checkouts.
POLE_BUILD_SRC ?= $(CURDIR)
# Removing the old images from the sandbox nodes is opt-in, so a build changes
# only the image registry unless the operator asks for the cluster too: set
# POLE_NODE_PRUNE=1 to run polecat-node-prune after the build (gt-06ni7).
POLE_NODE_PRUNE ?= 0
# The Docker client image the polecat image copies its client from. Empty uses
# the town mirror deploy/polecat/Dockerfile pins; when the town registry is
# lost, set it to templates.SweepDockerUpstreamImage (gt-fqgg38).
POLE_DOCKER_CLI_IMAGE ?=

# Stage the build context from the pins, then build the image from it. The
# command (internal/polecat/imagectx/cmd/build) fetches every source by URL,
# builds gt, polecat-image, sweep-run and bd, and writes the seed directory,
# go-floor.sh and bd.commit; it issues no engine call. The recipe reads its
# context, labels and Go floor from the printed lines and does the engine build
# and the push itself. The tree guard runs first, so a dirty tree stops before
# anything is staged.
polecat-image:
	@test -z "$$(git status --porcelain -- . ':(exclude).beads')" || { echo "polecat-image: the tree has uncommitted or untracked changes, so its gt is not the commit the label names ($(POLE_COMMIT)); commit or remove them first" >&2; exit 2; }
	@rm -rf "$(POLE_CONTEXT)" && mkdir -p "$(POLE_CONTEXT)"
	@staged=$$(go run ./internal/polecat/imagectx/cmd/build -rev "$(POLE_COMMIT)" -out "$(POLE_CONTEXT)") || { echo "polecat-image: the build context did not stage from the pins; the reason is above" >&2; exit 2; }; \
	printf '%s\n' "$$staged"; \
	ctx=$$(printf '%s\n' "$$staged" | sed -n 's/^context: //p'); \
	gt_commit=$$(printf '%s\n' "$$staged" | sed -n 's/^label: org.gastown.gt-commit=//p'); \
	bd_commit=$$(printf '%s\n' "$$staged" | sed -n 's/^label: org.gastown.bd-commit=//p'); \
	floor=$$(printf '%s\n' "$$staged" | sed -n 's/^label: go-floor=//p'); \
	test -n "$$ctx" -a -n "$$gt_commit" -a -n "$$bd_commit" -a -n "$$floor" || { echo "polecat-image: the staged context names no context, gt commit, bd commit or Go floor, so the image cannot be built or labelled" >&2; exit 2; }; \
	docker build --platform linux/arm64 $(if $(POLE_DOCKER_CLI_IMAGE),--build-arg DOCKER_CLI_IMAGE="$(POLE_DOCKER_CLI_IMAGE)") --label org.gastown.gt-commit="$$gt_commit" --label org.gastown.bd-commit="$$bd_commit" --build-arg GO_FLOOR="$$floor" -t $(POLE_IMAGE):$(POLE_TAG) -t $(POLE_IMAGE):dev -f deploy/polecat/Dockerfile "$$ctx"
ifeq ($(POLE_NODE_PRUNE),1)
	@$(MAKE) --no-print-directory polecat-node-prune
endif

# polecat-seed-stage writes POLE_SEED_DIR: each pinned rig at its pin, and
# POLE_SEED_BUILD_RIG at POLE_COMMIT. The Dockerfile bind-mounts the directory for
# its seed RUN and copies none of it into the image. Before changing the recipe,
# read the retired makefile-gate shell test (deleted by gt-u560q.28), which runs this target against a fixture town.
polecat-seed-stage:
	@test -s $(POLE_SEED_PINS) || { echo "polecat-image: $(POLE_SEED_PINS) is missing or empty; run make polecat-seed-pins and commit it" >&2; exit 2; }
	@rm -rf "$(POLE_SEED_DIR)" && mkdir -p "$(POLE_SEED_DIR)"
	@go run ./internal/polecat/seed/cmd/stage \
		-pins "$(POLE_SEED_PINS)" \
		-town "$(POLE_TOWN)" \
		-dest "$(POLE_SEED_DIR)" \
		-build-rig "$(POLE_SEED_BUILD_RIG)" \
		-build-src "$(POLE_BUILD_SRC)" \
		-build-commit "$(POLE_COMMIT)"

# polecat-node-prune removes old polecat images from the sandbox nodes
# (gt-e14j6). Not fatal to the caller: a node that cannot be read keeps its
# images, and the failure is named here.
polecat-node-prune:
	@go run ./cmd/nodeprune -keep "$${POLECAT_IMAGE_KEEP:-3}" || echo "polecat-image: node prune failed; the old images stay on the sandbox nodes" >&2

# polecat-seed-pins rewrites deploy/polecat/seed-pins to each seeded rig's
# canonical checkout HEAD. Commit the result; the next polecat-image reseeds.
polecat-seed-pins:
	@tmp=$$(mktemp); printf '%s\n' "# <rig> <commit>: the sources the polecat image's Go cache is seeded from." "# Each commit must exist in that rig's canonical checkout under POLE_TOWN; make polecat-seed-pins rewrites this file." "# gastown is seeded from the commit the image is built at, not from a line here (gt-1rz2r)." > "$$tmp"; for rig in $(POLE_SEED_RIGS); do \
		sha=$$(git -C "$(POLE_TOWN)/$$rig/mayor/rig" rev-parse HEAD) || { rm -f "$$tmp"; echo "polecat-seed-pins: cannot read $(POLE_TOWN)/$$rig/mayor/rig" >&2; exit 2; }; \
		echo "$$rig $$sha" >> "$$tmp"; \
	done; mv "$$tmp" $(POLE_SEED_PINS); cat $(POLE_SEED_PINS)

# The shared cache's seed Job (gt-s9r1s): the claim every kubernetes sandbox
# mounts, the image its containers run, and the Forgejo host they clone from.
# An empty POLE_FORGEJO_HOST keeps each rig's configured host. A host:port here
# is the address the cluster reaches Forgejo at.
POLE_CACHE_CLAIM ?= gt-cache
POLE_CACHE_NAMESPACE ?=
POLE_CACHE_IMAGE ?= $(POLE_IMAGE):dev
POLE_FORGEJO_HOST ?=
# POLE_CACHE_SANDBOX is the sandbox profile that owns the claim: its
# node_selector and tolerations place the seed Job's pod on the pool that
# mounts the claim (gt-5paez). The recipe refuses an empty value unless
# POLE_CACHE_PLAIN_CLUSTER is set, since an empty profile places the pod
# nowhere itself, which is right only for a plain cluster.
POLE_CACHE_SANDBOX ?=
# POLE_CACHE_PLAIN_CLUSTER=1 names a plain cluster, where the cluster places
# the seed Job's pod itself, so POLE_CACHE_SANDBOX may stay empty (gt-9v6v1).
POLE_CACHE_PLAIN_CLUSTER ?=

# RIGS narrows the seed to the named pins: make polecat-caches RIGS="gastown
# om". Empty seeds every pin in POLE_SEED_PINS. The Job's marker skips the
# steps a rerun with the same pins would repeat.
polecat-caches:
	@test -n "$(POLE_CACHE_SANDBOX)$(POLE_CACHE_PLAIN_CLUSTER)" || { echo "polecat-caches: POLE_CACHE_SANDBOX is empty, so the seed Job's pod would be placed nowhere, off the pool that mounts $(POLE_CACHE_CLAIM) (gt-5paez): name the sandbox profile that owns the claim, or set POLE_CACHE_PLAIN_CLUSTER=1 for a plain cluster" >&2; exit 2; }
	@go run ./cmd/polecatcaches -pins $(POLE_SEED_PINS) -town $(POLE_TOWN) -image $(POLE_CACHE_IMAGE) -claim $(POLE_CACHE_CLAIM) -namespace "$(POLE_CACHE_NAMESPACE)" -sandbox "$(POLE_CACHE_SANDBOX)" -forgejo-host "$(POLE_FORGEJO_HOST)" $(RIGS)

# Profiles are imported and the two providers created from the key files under
# ~/.config/gt; a provider that already exists is left alone, so a rerun is a no-op.
openshell-providers:
	@go run ./cmd/openshell-providers

# How long `make lint` keeps re-running a lint that another worktree's
# golangci-lint holds the module lock against, in seconds (gt-uoppq). Each
# contended attempt still prints the lock line internal/lintlock reads, so a
# lint still contended at the end exits red with that evidence. 0 = one try.
LINT_LOCK_WAIT ?= 600

# The hygiene scan's flags: empty, so make lint scans every tracked file; `:=`
# so an environment value cannot narrow it (gt-5suext).
HYGIENE_SCAN_FLAGS :=

# The linter comes from PATH, and a missing one or another version is refused
# here naming the pin, so no run lints with a tool nobody pinned (gt-zzo1g2).
lint: docs-lint
	@go run ./cmd/lintpin check -pin "$(GOLANGCI_LINT_VERSION)"
	@echo "lint: golangci-lint run --timeout=5m (a contended lint is retried for up to $(LINT_LOCK_WAIT)s while another run holds the module lock)"
	bash scripts/lint-lock-wait.sh $(LINT_LOCK_WAIT) golangci-lint run --timeout=5m $(LINT_RUNNER_FLAGS) || { echo "lint failed; if the error is 'can't load config', run 'make lint-tools'"; exit 1; }
	@for m in $(TESTED_MODULES); do echo "lint: golangci-lint run in $$m"; (cd "$$m" && bash ../scripts/lint-lock-wait.sh $(LINT_LOCK_WAIT) golangci-lint run --timeout=5m --config ../.golangci.yml --build-tags integration $(LINT_RUNNER_FLAGS)) || { echo "lint failed in $$m"; exit 1; }; done
	go run ./cmd/repo-guards
	@echo "lint: hygiene scan (the operator's name and paths stay out of the tracked tree, gt-xl8mb8)"
	go run ./internal/hygiene/cmd/scan $(HYGIENE_SCAN_FLAGS)
	@echo "lint: guardlint (fail-open guard check, gt-udrrw)"
	$(CPU_CLASS) go test ./internal/guardlint/... -run TestNoNewFailOpenGuards -v

# Deterministic docs and comments checks (docs/writing-for-agents.md).
# Also the tier lists the weekly doc audit slices from.
docs-lint:
	@go run ./cmd/docs-lint

# Regenerate the bd command surface the command-tree lint (internal/cmdtree,
# gt-fcxe9.5) checks bd invocations against. BEADS_SRC is a beads fork
# checkout; BEADS_REF defaults to origin/main. Builds bd in a temp dir only.
bd-command-tree:
	scripts/refresh-bd-command-tree.sh

check-up-to-date:
	@# Deploy merged code only (gt-o848l): HEAD must be in origin/main with no
	@# tracked edits outside .beads/. ALLOW_UNMERGED=1 overrides loudly;
	@# SKIP_UPDATE_CHECK=1 only skips the fetch (gt-9jax). See
	@# internal/deploysource/check.go for the rules.
	@go run ./cmd/check-deploy-source

# check-forward-only: Ensure HEAD is a descendant of the currently installed binary's commit.
# Prevents rebuilding to an older or diverged commit, which caused a crash loop where
# the replaced binary broke session startup hooks → witness respawned → loop every 1-2 min.
check-forward-only:
ifndef SKIP_FORWARD_CHECK
	@BINARY_COMMIT=$$($(INSTALL_DIR)/$(BINARY) version --verbose 2>/dev/null | grep -o '@[a-f0-9]*' | head -1 | tr -d '@'); \
	if [ -n "$$BINARY_COMMIT" ] && [ "$$BINARY_COMMIT" != "unknown" ]; then \
		HEAD_COMMIT=$$(git rev-parse HEAD 2>/dev/null); \
		if [ "$$BINARY_COMMIT" = "$$HEAD_COMMIT" ] || [ "$(HEAD_STAMP)" = "$$BINARY_COMMIT" ]; then \
			echo "Binary is already at HEAD, nothing to do"; \
			exit 1; \
		fi; \
	fi
endif
	@$(MAKE) --no-print-directory check-no-downgrade

# check-no-downgrade: refuse a build whose commit is not a descendant of the
# installed binary's (gt-o848l). Run by install-local through check-forward-only.
check-no-downgrade:
ifndef SKIP_FORWARD_CHECK
	@BINARY_COMMIT=$$($(INSTALL_DIR)/$(BINARY) version --verbose 2>/dev/null | grep -o '@[a-f0-9]*' | head -1 | tr -d '@'); \
	if [ -n "$$BINARY_COMMIT" ] && [ "$$BINARY_COMMIT" != "unknown" ]; then \
		if ! git merge-base --is-ancestor "$$BINARY_COMMIT" HEAD 2>/dev/null; then \
			echo "ERROR: HEAD ($(HEAD_STAMP)) is NOT a descendant of installed binary ($$BINARY_COMMIT)"; \
			echo "This would be a DOWNGRADE. Refusing to rebuild."; \
			echo "Use SKIP_FORWARD_CHECK=1 to override (dangerous)."; \
			exit 1; \
		fi; \
		echo "Forward-only check passed: $$BINARY_COMMIT → $(HEAD_STAMP)"; \
	else \
		echo "Warning: cannot determine installed binary commit, skipping forward check"; \
	fi
endif

check-install-path:
	@resolved=$$(command -v $(BINARY) 2>/dev/null || true); \
	if [ "$$resolved" != "$(INSTALL_DIR)/$(BINARY)" ]; then \
		echo "Warning: $(BINARY) resolves to $${resolved:-nothing in PATH}, not $(INSTALL_DIR)/$(BINARY)"; \
		echo "  Add this before other PATH entries in your shell profile:"; \
		echo '  export PATH="$(INSTALL_DIR):$$PATH"'; \
	fi

# install: THE way to install gt into a town (gt-z0l3s). Builds the Go
# installer (cmd/gt-installer) from this checkout and runs it; it installs
# origin/main (SHA=<ref> picks another merged commit) from
# <town>/gastown/mayor/rig whichever clone you run it in: lock, fast-forward,
# build, atomic swap, smoke check with rollback, formula and plugin sync, then
# daemon/restart-pending.json — the daemon restarts itself once idle. It never
# kickstarts the daemon. Exit codes 0 installed or already current, 1 failed
# (rolled back), 2 refused, 3 busy (retry later).
install: gt-installer
	@./gt-installer $(if $(SHA),--sha $(SHA))

# gt-installer: the Go installer `make install` builds and runs (gt-tpg0p.14).
# The binary is always ./gt-installer, the path the daemon's rebuild_gt job
# runs, so BUILD_DIR does not move it. Phony, so a binary left by an earlier
# checkout is never what installs. CGO_ENABLED=0: the installer links no cgo
# package. -buildvcs=false: nothing reads the VCS stamp, so the build needs no
# git metadata.
gt-installer:
	CGO_ENABLED=0 go build -buildvcs=false -o ./gt-installer ./cmd/gt-installer

# install-local: build THIS checkout and swap it into $(INSTALL_DIR). No daemon
# restart, no plugin sync, no lock. For a machine with no town yet (README,
# docs/INSTALLING.md); in a town it is the installer's build step, not a way
# to deploy — use make install.
install-local: check-up-to-date check-forward-only build
	@# Atomic replace (temp + rename). Do NOT go back to `rm -f` then `cp`:
	@# that leaves the live path missing or holding a partial binary, and
	@# exec'ing a partial Go binary is SIGKILLed on macOS (gt-0het).
	@go run ./cmd/install-binary $(BUILD_DIR)/$(BINARY) $(INSTALL_DIR) $(BINARY)
	@# Nuke any stale go-install binaries that shadow the canonical location,
	@# but never the one just installed: INSTALL_DIR=$HOME/go/bin is supported,
	@# and that path is the first entry of this list (gt-tqxdd).
	@for bad in $(HOME)/go/bin/$(BINARY) $(HOME)/bin/$(BINARY); do \
		if [ -f "$$bad" ] && [ "$$bad" != "$(INSTALL_DIR)/$(BINARY)" ]; then \
			echo "Removing stale $$bad (use make install, not go install)"; \
			rm -f "$$bad"; \
		fi; \
	done
	@echo "Installed $(BINARY) to $(INSTALL_DIR)/$(BINARY) (daemon NOT restarted)"
	@$(MAKE) --no-print-directory check-install-path

# uninstall: THE way to remove the installed gt and bd binaries (gt-acdfp).
# Runs cmd/uninstall-gt (go run) on $(INSTALL_DIR) — an explicit path, never
# `command -v`, which resolves to the live install and is what deleted the
# town's binaries on 2026-09-30. It refuses when $(INSTALL_DIR) is a town's
# live install; FORCE=1 is the override for a real decommission. It removes
# the binaries only: deleting the workspace is a separate act, and one this
# target will not perform. Point INSTALL_DIR at a scratch directory to test it.
uninstall:
	@go run ./cmd/uninstall-gt --install-dir "$(INSTALL_DIR)" $(if $(filter 1,$(FORCE)),--force)

# check-version-tag: Verify that if HEAD is tagged vX.Y.Z, the Version constant
# in internal/cmd/version.go equals X.Y.Z. No-op when HEAD is untagged, so it is
# safe to run on every build but only fails release tag checkouts.
# Prevents recurrence of gh#3459 (v0.13.0 shipped reporting 0.12.1).
check-version-tag:
	@TAG=$$(git describe --tags --exact-match HEAD 2>/dev/null || true); \
	if [ -z "$$TAG" ]; then \
		echo "check-version-tag: HEAD is not a release tag, skipping"; \
		exit 0; \
	fi; \
	case "$$TAG" in \
		v[0-9]*) TAG_VERSION=$${TAG#v} ;; \
		*) echo "check-version-tag: tag '$$TAG' is not a vX.Y.Z release tag, skipping"; exit 0 ;; \
	esac; \
	CODE_VERSION=$$(grep -E '^[[:space:]]*Version[[:space:]]*=[[:space:]]*"' internal/cmd/version.go | head -1 | sed 's/.*"\([^"]*\)".*/\1/'); \
	if [ -z "$$CODE_VERSION" ]; then \
		echo "ERROR: could not parse Version from internal/cmd/version.go"; \
		exit 1; \
	fi; \
	if [ "$$TAG_VERSION" != "$$CODE_VERSION" ]; then \
		echo "ERROR: version mismatch between git tag and Version constant"; \
		echo "  git tag at HEAD:          $$TAG (expects Version=$$TAG_VERSION)"; \
		echo "  internal/cmd/version.go:  Version=$$CODE_VERSION"; \
		echo ""; \
		echo "Run go run ./cmd/bump-version <version> before tagging, or re-tag HEAD correctly."; \
		echo "See gh#3459 for background."; \
		exit 1; \
	fi; \
	echo "check-version-tag: OK (tag $$TAG matches Version=$$CODE_VERSION)"

clean:
	rm -f $(BUILD_DIR)/$(BINARY)

# Modules nested in this repository (plugins/*/go.mod). The root module's
# `go build ./...` does not reach them, so the gate builds each in its own
# directory.
NESTED_MODULES := $(patsubst %/go.mod,%,$(shell find plugins tracker -name go.mod -not -path '*/testdata/*' 2>/dev/null | LC_ALL=C sort))

# Nested modules whose vet and tests the gate and presubmit run, and whose lint
# `make lint` runs: the root module's `go test ./...` and golangci-lint do not
# reach them. tracker/ is the town tracker (ADR 0006).
TESTED_MODULES := $(patsubst %/go.mod,%,$(wildcard tracker/go.mod))

# The shell tests, run by test-slow after the gate: the shelltier Go runner runs
# every manifest entry as `bash <path>` and exits 0 green, 1 red, 2 on a usage
# or log-dir failure. A make variable only so the retired makefile-gate shell test (deleted by gt-u560q.28) can
# drive the failure paths with a stub command.
SHELL_TESTS ?= go run ./internal/shelltier/cmd/shelltier --all

# The exec-tax preflight the gate runs first (gt-2ycne.1): it measures what an
# exec of a fresh program costs in this process tree and warns, naming itself
# on a "gate: WARNING" line, when the tree pays a macOS scan per new
# executable. A warning fails nothing; the landing worker copies it into the
# landing record. A make variable only so the retired makefile-gate shell test (deleted by gt-u560q.28) can
# drive the warning path with a stub.
EXEC_TAX_PREFLIGHT ?= go run ./internal/exectax/cmd/preflight

# CPU_CLASS fronts a go build, vet or test step, and the presubmit's
# integration vet (a compile-heavy `go run`), with the town's CPU-class slot
# when make runs from a crew checkout (<town>/<rig>/crew/...), so a burst of
# crew worktrees building at once queues instead of starving the daemon, bd and
# the dispatcher (gt-bq68w). It is empty everywhere else, so a polecat, the
# landing worker and CI run their go steps exactly as before. The wrapper reads
# its own working directory and ignores the class outside a crew checkout; this
# path test only spares the other trees its start-up.
CPU_CLASS ?= $(if $(findstring /crew/,$(CURDIR)),go run ./internal/slot/cmd/cpuslot)

# The gate's lint waits its turn on golangci-lint's module lock instead of
# exiting in 5s: the gate is judged by its exit code alone, so a contended
# lint must not read as red. Plain `make lint` retries a contended lint for
# LINT_LOCK_WAIT instead, keeping the lock line internal/lintlock reads (gt-kqwu).
# A target-specific variable, so it reaches gate-test's lint job and gate-lint's
# lint prerequisite.
gate: LINT_RUNNER_FLAGS := --allow-serial-runners
# Under make gate only, gate-test starts lint beside the unit tier; gate-test
# run alone leaves this empty and starts no lint job.
gate: GATE_LINT_BESIDE := 1
# The gate's lint scans the files its landing changed, against origin/main
# (gt-5suext); make lint keeps the full scan.
gate: HYGIENE_SCAN_FLAGS := -changed-since origin/main
# The gate's start, read when make parses the Makefile, so the wall it prints
# includes lint.
gate: GATE_START := $(shell date +%s)
# The gate compiles without debug info, as the seats and the tier sweep do: its
# GOFLAGS keeps the caller's value and adds -gcflags=all=-dwarf=false. Delete
# this line to revert.
gate gate-lint gate-test: export GOFLAGS := $(strip $(GOFLAGS) -gcflags=all=-dwarf=false)
# A landing candidate is a merge whose first parent is the commit it was built
# on, so a car gated ahead must be compared with that commit, not origin/main,
# which the front's candidate has not reached yet (gt-f82j9k). CI sets
# GITHUB_REF_NAME and only land/** runs the gate workflow.
ifneq ($(filter land/%,$(GITHUB_REF_NAME)),)
gate gate-lint gate-test: PRESUBMIT_BASE := HEAD^1
endif
gate: exec-tax-preflight gate-branch-checks gate-test

# gate-lint is the standalone lint stage, which the landing worker runs under
# its own timeout: the exec-tax preflight, the branch checks and lint, in that
# order. make gate runs the preflight and the branch checks first and alone,
# then gate-test, whose unit-tier line starts lint beside the tier.
# The gate's lint scans the files its landing changed, against origin/main
# (gt-5suext); make lint keeps the full scan.
gate-lint: LINT_RUNNER_FLAGS := --allow-serial-runners
gate-lint: HYGIENE_SCAN_FLAGS := -changed-since origin/main
gate-lint: exec-tax-preflight gate-branch-checks lint

# gate-lint's branch checks are the four presubmit checks that need no build
# (gt-y1z02o, gt-56fuor): a branch they reject fails in seconds, in the landing
# gate before lint and the unit tier. testwaits, gomodrationale and hooktests
# fail the gate, unwired stays advisory as in presubmit, and each prints its
# wall whatever its outcome. hooktests runs the pre-push hook's tests only when
# the branch changed something under .githooks/; the command decides, so the
# Makefile holds no path test. Cost, an estimate and not measured: about 1 s
# when .githooks/ is unchanged (one go run), 10 to 30 s when it changed (builds
# the makegate integration tests, runs the hook cases).
gate-branch-checks:
	@start=$$(date +%s); go run ./internal/presubmit/cmd/testwaits -base $(PRESUBMIT_BASE); rc=$$?; echo "gate: check testwaits $$(( $$(date +%s) - $$start ))s" >&2; [ $$rc -eq 0 ] || { echo "gate: FAILED at testwaits" >&2; exit 1; }
	@start=$$(date +%s); go run ./internal/presubmit/cmd/gomodrationale -base $(PRESUBMIT_BASE); rc=$$?; echo "gate: check gomodrationale $$(( $$(date +%s) - $$start ))s" >&2; [ $$rc -eq 0 ] || { echo "gate: FAILED at gomodrationale" >&2; exit 1; }
	@start=$$(date +%s); go run ./internal/presubmit/cmd/unwired -base $(PRESUBMIT_BASE); rc=$$?; echo "gate: check unwired $$(( $$(date +%s) - $$start ))s" >&2; [ $$rc -eq 0 ] || echo "presubmit: WARNING: the unwired export check could not judge the branch; it is advisory and presubmit continues" >&2
	@start=$$(date +%s); go run ./internal/presubmit/cmd/hooktests -base $(PRESUBMIT_BASE); rc=$$?; echo "gate: check hooktests $$(( $$(date +%s) - $$start ))s" >&2; [ $$rc -eq 0 ] || { echo "gate: FAILED at hooktests" >&2; exit 1; }

# The unit tier's wall series (gt-u0up0): a run in a checkout under a town
# appends one line per package to that town's .runtime/metrics/gate-walls.jsonl,
# so the gate's time can be read per package over weeks; gate-walls.jsonl holds
# only runs made under a town. The path is relative because tierwall finds the
# town itself (above the checkout, or above the repository a landing's
# throwaway worktree belongs to), so this path reads no environment of its own:
# the town walk is workspace.Find, whose only read is the test harness's
# GT_TEST_FORBIDDEN_TOWN_ROOT guard. A landing gate in CI (GITHUB_ACTIONS=true)
# has no town above the checkout: it prints the series into its job log under
# "tierwall-series: " (gt-0fwgr3), and the landing record keeps the slowest 20
# packages in .runtime/metrics/gate-runs.jsonl (internal/land/gaterun.go,
# gateRunPackagesKept).
# A no-town run outside CI, and a series the town's file cannot take, still
# exit 4, and the gate prints the incomplete-series alarm. -run is the run's id,
# expanded by the recipe rather than when make parsed the Makefile, so `make -n`
# prints one shape; the id's second and the recipe shell's pid together tell
# apart two gates that started in the same second.
GATE_WALLS = -jsonl .runtime/metrics/gate-walls.jsonl -run gate-$$(date +%s)-$$$$

# gate-test is build plus the unit tier and the integration vet. Its printed
# wall is its own: lint reports separately (a value here wins over gate's).
# It runs under umask 022 whatever the caller's is (gt-nmd2xg), so a CI job
# container that starts open cannot fail a test a seat passed. Each recipe line
# is its own shell, so each line that writes files sets the umask itself.
# The lint job (under make gate only, marked by GATE_LINT_BESIDE) and the
# machinecheck job start beside the unit tier, each in the background of the
# unit-tier line, are waited for before the verdict and have their output
# printed to stderr after the wait. The red-on-base check (gt-kelgqa) starts
# beside the integration vet at nice 19, writes its output to a temp file, and
# is waited for after the error-branch check and before the verdict
# (gt-2x1etm). A failed unit tier, vet or error-branch check keeps its own
# verdict and ignores redbase's; a redbase failure exits non-zero with
# "gate: FAILED at redbase". When the unit tier fails, the error-branch check
# also runs once with -stream before the stream file is removed, printing the
# untested error branches of the packages that passed; its status is ignored,
# so the unit tier keeps the verdict (gt-vhbq09). When the tier and vet pass, a
# failed lint exits non-zero with "gate: FAILED at lint", else a failed
# machinecheck with "gate: FAILED at machinecheck". An EXIT trap waits for the
# jobs and removes their output files on every exit, so a failed error-branch
# check does not leave them running. It waits rather than kills, because a job
# must not outlive the gate and its output file is removed once the wait
# returns.
gate-test: GATE_START := $(shell date +%s)
gate-test:
	@old=$$(umask); umask 022; echo "gate: umask was $$old, running under 0022" >&2
	@# In CI pin tracked file times from their object ids so a fresh checkout hits Go's test cache;
	@# a local checkout keeps its times, so only CI runs it.
	@if [ "$$GITHUB_ACTIONS" = true ]; then umask 022; go run ./internal/presubmit/cmd/stabletimes || echo "gate: WARNING: could not set stable file times; the gate continues" >&2; fi
	@echo "gate: build (go build ./... and the nested modules: $(NESTED_MODULES))" >&2
	@umask 022; $(CPU_CLASS) go build ./... || { echo "gate: FAILED at build" >&2; exit 1; }
	@# -o into a temp dir: `go build ./...` over a module with one main
	@# package writes that binary into the module's directory.
	@umask 022; out=$$(mktemp -d); for m in $(NESTED_MODULES); do $(CPU_CLASS) go -C "$$m" build -o "$$out/" ./... || { rm -rf "$$out"; echo "gate: FAILED at build ($$m)" >&2; exit 1; }; done; rm -rf "$$out"
	@# The unit tier: every package, through go test's result cache, so a
	@# landing reruns only the packages its change can affect (gt-s1vff).
	@# -coverprofile is a cacheable test flag, so it keeps that cache, and its
	@# profile is judged for added error branches (gt-2jcpvh). The unit tier
	@# carries no flag that turns the cache off. From gt-2jcpvh on it is built
	@# with coverage instrumentation, so gate-walls.jsonl and tierwall durations
	@# are not comparable with earlier landings.
	@# The budget runner's CPU-measuring exec wrapper bypassed the cache and
	@# reran every test on every landing; per-package CPU and wall budgets are
	@# judged by make tier-check, not the landing path. The hourly tier sweep
	@# (cmd/tier-sweep) runs only the shell, integration and race tiers; the
	@# daemon runs the same check once a day in a sweep Job, and its verdict
	@# holds no landing or roll.
	@# -timeout 20m is the per-package hang detector (gt-ik4a1.1).
	@echo "gate: unit tier (every package)" >&2
	@# The suite runs in the background so the trap fires at once on INT or
	@# TERM (bash defers traps until a foreground child exits); the trap walks
	@# this shell's whole descendant tree (pgrep -P), so it stops the suite
	@# whether it is a direct child or behind the CPU-class wrapper. The
	@# integration vet, the red-on-base check, the machinecheck job and, under
	@# make gate, the lint job run in the background beside it and the same
	@# trap stops them (gt-w3aby, gt-0h1w5j, gt-2x1etm). The machine-readable
	@# stdout check (gt-fmaalx) builds its binary in a temp dir with GOFLAGS
	@# held to -p=2, and lint runs with --concurrency=4, so both stay inside
	@# the CPU budget beside the unit tier's -p; neither sets GOMAXPROCS.
	@# Plain `make` for both jobs, not $(MAKE): a line holding $(MAKE) runs
	@# for real under `make -n`, and a dry run of the gate must start nothing
	@# (gt-digv4n).
	@# The host probe (tierwall -probe, gt-caf5pu) runs before redbase and
	@# integrationvet start, so its start reading is taken with no gate job
	@# running. Its end reading is printed with the tierwall report after the
	@# suite, and may share the CPU with integrationvet, redbase, lint and
	@# machinecheck, which may still be running then. A failed probe prints
	@# `tierwall: host: at=start probe failed` and never changes the verdict.
	@# The JSON is written to a temp file and fed to tierwall once the suite
	@# ends, not piped: a backgrounded pipeline reports only its last element,
	@# so a pipe would hand back tierwall's status instead of go test's, and
	@# the subshell a pipefail wrapper needs would become the trap's child in
	@# place of the suite. tierwall prints the per-package walls, the tests of 5s
	@# or more under their package (-slow-tests, gt-vijwck), and appends the
	@# series; its exit code is not folded into the suite's, because the gate's
	@# verdict is go test's. A series that could not be written is tierwall's exit
	@# code 4 (go run folds any program code to 1 and prints "exit status N"), and
	@# a passing suite with a non-zero tierwall prints the incomplete-series alarm. -json sits after the
	@# package list, where the go tool still parses it, so the unit tier's line
	@# keeps the shape the gate-shape tests pin. -ldflags='-s -w' sits there too:
	@# it drops the symbol table and DWARF from each test link (gt-oorsoj), and
	@# panics and goroutine dumps keep function names and line numbers, which the
	@# pclntab carries. -coverprofile="$$cover" sits after it, its profile judged
	@# below. -debug-actiongraph writes the go action graph to a mktemp file
	@# after ./...; a failed mktemp leaves its variable empty and turns the flag
	@# off (gt-p11qnl). The file goes to tierwall -actiongraph and is removed
	@# with the stream. The last line is gateverdict's:
	@# it names a red stage, exits 1, and keeps the PASSED wording (gt-w3aby).
	@# -p and each test binary's GOMAXPROCS are the CPU quota, read once here
	@# (gt-g9fnsa): a job sees NumCPU under a narrower cgroup quota and goes
	@# throttled, so its wall must track the quota. A failed run stops the gate.
	@# An EXIT trap set after the graph mktemp removes the cover, stream and
	@# graph files (and rbout, lintout and mcout) if a later mktemp fails
	@# before the job trap is set; that job trap replaces it once the jobs have
	@# started (gt-0i6z2g).
	@umask 022; trap 'killtree() { cs=$$(pgrep -P "$$1" 2>/dev/null); kill "$$1" 2>/dev/null; for c in $$cs; do killtree "$$c"; done; }; for c in $$(pgrep -P $$$$ 2>/dev/null); do killtree "$$c"; done; [ -n "$$stream" ] && rm -f "$$stream"; [ -n "$$graph" ] && rm -f "$$graph"; [ -n "$$cover" ] && rm -f "$$cover"; [ -n "$$rbout" ] && rm -f "$$rbout"; [ -n "$$lintout" ] && rm -f "$$lintout"; [ -n "$$mcout" ] && rm -f "$$mcout"; exit 130' INT TERM; \
	q=$$(go run ./internal/testpolicy/cmd/cpuquota) || { echo "gate: FAILED at cpuquota" >&2; exit 1; }; \
	case $$q in ''|*[!0-9]*) echo "gate: FAILED at cpuquota" >&2; exit 1;; esac; \
	cover=$$(mktemp) || { echo "gate: FAILED at cover profile" >&2; exit 1; }; \
	stream=$$(mktemp); \
	graph=$$(mktemp) || graph=; \
	trap 'rm -f $${cover:+"$$cover"} $${stream:+"$$stream"} $${graph:+"$$graph"} $${rbout:+"$$rbout"} $${lintout:+"$$lintout"} $${mcout:+"$$mcout"}' EXIT; \
	go run ./internal/testpolicy/cmd/tierwall -probe || echo "tierwall: host: at=start probe failed"; \
	rbout=$$(mktemp) || { echo "gate: FAILED at redbase" >&2; exit 1; }; \
	{ ( rb0=$$(date +%s); nice -n 19 go run ./internal/presubmit/cmd/redbase -base $(PRESUBMIT_BASE); rc=$$?; echo "gate: check redbase $$(( $$(date +%s) - rb0 ))s" >&2; exit $$rc ) & rbpid=$$!; } >"$$rbout" 2>&1; \
	trap 'if [ -n "$$rbpid" ]; then wait $$rbpid 2>/dev/null; fi; rm -f "$$rbout"' EXIT; \
	lintout=; lintpid=; mcpid=; \
	$(if $(GATE_LINT_BESIDE),lintout=$$(mktemp) || { echo "gate: FAILED at lint" >&2; exit 1; }; { ( l0=$$(date +%s); GT_TEST_DOCKER=0 make --no-print-directory lint LINT_RUNNER_FLAGS="$(LINT_RUNNER_FLAGS) --concurrency=4" HYGIENE_SCAN_FLAGS="$(HYGIENE_SCAN_FLAGS)"; rc=$$?; echo "gate: check lint $$(( $$(date +%s) - l0 ))s" >&2; exit $$rc ) & lintpid=$$!; } >"$$lintout" 2>&1;) \
	mcout=$$(mktemp) || { echo "gate: FAILED at machinecheck" >&2; exit 1; }; \
	{ ( mc0=$$(date +%s); rc=0; gtdir=$$(mktemp -d) || rc=1; \
	if [ -n "$$gtdir" ]; then \
	GOFLAGS="$(GOFLAGS) -p=2" $(CPU_CLASS) make --no-print-directory build BUILD_DIR="$$gtdir" >/dev/null || rc=1; \
	[ $$rc -eq 0 ] && { go run ./cmd/machinecheck -gt "$$gtdir/$(BINARY)" || rc=1; }; \
	rm -rf "$$gtdir"; fi; \
	echo "gate: check machinecheck $$(( $$(date +%s) - mc0 ))s" >&2; exit $$rc ) & mcpid=$$!; } >"$$mcout" 2>&1; \
	trap 'if [ -n "$$rbpid" ]; then wait $$rbpid 2>/dev/null; fi; if [ -n "$$lintpid" ]; then wait $$lintpid 2>/dev/null; fi; if [ -n "$$mcpid" ]; then wait $$mcpid 2>/dev/null; fi; rm -f "$$rbout" "$$mcout"; [ -n "$$lintout" ] && rm -f "$$lintout"' EXIT; \
	go run ./internal/testpolicy/cmd/integrationvet & vet=$$!; \
	$(CPU_CLASS) GOMAXPROCS=$$q GT_TEST_DOCKER=0 go test -p $$q -timeout 20m ./... -ldflags='-s -w' -coverprofile="$$cover" $${graph:+-debug-actiongraph="$$graph"} -json >"$$stream" & gt=$$!; \
	wait $$gt; go_rc=$$?; \
	go run ./internal/testpolicy/cmd/tierwall -slow-tests $(GATE_WALLS) $${graph:+-actiongraph="$$graph"} <"$$stream"; tw_rc=$$?; \
	if [ $$go_rc -ne 0 ]; then go run ./internal/presubmit/cmd/errbranch -base $(PRESUBMIT_BASE) -cover "$$cover" -stream "$$stream" || true; fi; \
	rm -f "$$stream"; [ -n "$$graph" ] && rm -f "$$graph"; \
	if [ $$go_rc -eq 0 ] && [ $$tw_rc -ne 0 ]; then echo "gate: tierwall exited $$tw_rc, so the wall series may be incomplete; the Go suite's verdict stands" >&2; fi; \
	if [ $$go_rc -eq 0 ]; then for m in $(TESTED_MODULES); do echo "gate: vet and unit tier in $$m" >&2; ($(CPU_CLASS) go -C "$$m" vet ./... && $(CPU_CLASS) GT_TEST_DOCKER=0 go -C "$$m" test ./...) || { go_rc=$$?; break; }; done; fi; \
	wait $$vet; vet_rc=$$?; \
	lint_rc=0; if [ -n "$$lintpid" ]; then wait $$lintpid || lint_rc=$$?; cat "$$lintout" >&2; rm -f "$$lintout"; fi; \
	mc_rc=0; wait $$mcpid || mc_rc=$$?; cat "$$mcout" >&2; rm -f "$$mcout"; \
	eb=0; if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ]; then t0=$$(date +%s); go run ./internal/presubmit/cmd/errbranch -base $(PRESUBMIT_BASE) -cover "$$cover" || eb=$$?; echo "gate: check errbranch $$(( $$(date +%s) - t0 ))s" >&2; fi; \
	rm -f "$$cover"; \
	if [ $$eb -ne 0 ]; then echo "gate: FAILED at errbranch" >&2; exit 1; fi; \
	rb=0; wait $$rbpid || rb=$$?; cat "$$rbout" >&2; rm -f "$$rbout"; \
	if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$rb -ne 0 ]; then echo "gate: FAILED at redbase" >&2; exit 1; fi; \
	if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$lint_rc -ne 0 ]; then echo "gate: FAILED at lint" >&2; exit 1; fi; \
	if [ $$go_rc -eq 0 ] && [ $$vet_rc -eq 0 ] && [ $$mc_rc -ne 0 ]; then echo "gate: FAILED at machinecheck" >&2; exit 1; fi; \
	wall=$$(( $$(date +%s) - $(GATE_START) )); \
	go run ./internal/testpolicy/cmd/gateverdict -unit $$go_rc -vet $$vet_rc -wall $$wall

# The preflight the gate runs first, before the branch checks and build. It
# prints at most a warning, so a
# preflight that cannot measure (no `go run`, a temp dir it cannot write)
# leaves the gate's verdict to the tree's tests.
exec-tax-preflight:
	@$(EXEC_TAX_PREFLIGHT) || true

# tier-check is the unit tier with the wall check failing. It is the drift
# guard that the gate is not: it reruns every package, so it belongs
# after a landing or in a daily job, where a loaded host costs a retry and not
# a refused landing. The daemon runs the same check once a day in a sweep Job,
# and its verdict holds no landing or roll.
tier-check:
	@echo "tier-check: unit tier, failing any package over the wall limit" >&2
	@GT_TEST_DOCKER=0 go run ./internal/testpolicy/cmd/budget -fast-tier -strict-wall -- -timeout 20m ./...

# presubmit is gt done's pre-submit check (gt-ssyxd): the landing worker gates
# every branch on the merged tree with `make gate`, so a polecat running the
# whole gate first only doubles the host load. This target lints, builds, runs
# the integration vet when the branch changed a .go file (the same command the
# gate runs, gt-w3aby), and tests the packages the branch changed and their
# direct importers
# (internal/land/cmd/changedpkgs, unit-tested in internal/land/changed_test.go
# and internal/land/importers_test.go; an importer listed in heavyImporters is
# left out and named, gt-cwkzxk). It skips the budget runner, the
# drift guard and the shell tests. Judged by exit code alone, like the gate. A
# package the branch deleted is not tested: there is nothing to run.
#
# It then runs the tree-wide guard tests the branch's changed paths trigger and
# the guards that always run (gt-t4rchq), under -run so the whole suite of the
# package hosting one stays out of it:
# the guard test inside a large package such as internal/cmd or
# internal/polecat is a second of it. Otherwise a branch that breaks a guard
# learns it from the landing gate minutes later, which is what gt-ydzwb exists to stop.
#
# The profile the changed packages' test run writes is judged too
# (internal/presubmit, gt-b9j3o.5): an error return the branch adds that no
# unit test executes fails here rather than as an om finding at landing. That
# run passes -coverprofile, which go test cannot cache, so the changed
# packages' tests rerun even when nothing else about them changed.
#
# A branch that changes a file docs/design/pod-engine.md pins also tests
# internal/podengine (gt-tk6l7k); internal/land/cmd/changedpkgs describes the
# selection and the recovery line printed when that test fails.
#
# A commit that changes a go.mod or go.sum file must explain it in a
# "Rationale:" line (internal/presubmit/cmd/gomodrationale, gt-b9j3o.6).
#
# The cost of the importers presubmit selects is measured and unbounded;
# docs/testing.md, "The gate", gives the figures (gt-c72kxc).
# PRESUBMIT_BASE is the ref the branch is compared against.
PRESUBMIT_BASE ?= origin/main
presubmit: LINT_RUNNER_FLAGS := --allow-serial-runners
presubmit: GATE_START := $(shell date +%s)
presubmit: lint
	@echo "presubmit: build (go build ./... and the nested modules: $(NESTED_MODULES))" >&2
	@$(CPU_CLASS) go build ./... || { echo "presubmit: FAILED at build" >&2; exit 1; }
	@out=$$(mktemp -d); for m in $(NESTED_MODULES); do $(CPU_CLASS) go -C "$$m" build -o "$$out/" ./... || { rm -rf "$$out"; echo "presubmit: FAILED at build ($$m)" >&2; exit 1; }; done; rm -rf "$$out"
	@if ! git diff --quiet $(PRESUBMIT_BASE)...HEAD -- '*.go'; then echo "presubmit: integration vet (go run ./internal/testpolicy/cmd/integrationvet)" >&2; $(CPU_CLASS) go run ./internal/testpolicy/cmd/integrationvet || { echo "presubmit: FAILED at integration vet" >&2; exit 1; }; fi
	@for m in $(TESTED_MODULES); do if ! git diff --quiet $(PRESUBMIT_BASE)...HEAD -- "$$m"; then echo "presubmit: vet and tests in $$m" >&2; ($(CPU_CLASS) go -C "$$m" vet ./... && $(CPU_CLASS) GT_TEST_DOCKER=0 go -C "$$m" test -timeout 10m ./...) || { echo "presubmit: FAILED at tests ($$m)" >&2; exit 1; }; fi; done
	@pkgs=$$(go run ./internal/land/cmd/changedpkgs -base $(PRESUBMIT_BASE)) || { echo "presubmit: FAILED computing the changed packages against $(PRESUBMIT_BASE)" >&2; exit 1; }; \
	guards=$$(go run ./internal/land/cmd/changedpkgs -base $(PRESUBMIT_BASE) -guards) || { echo "presubmit: FAILED computing the tree-wide guard tests against $(PRESUBMIT_BASE)" >&2; exit 1; }; \
	cover=; \
	if [ -z "$$pkgs" ] && [ -z "$$guards" ]; then echo "presubmit: neither a Go package nor a tree-wide guard input changed against $(PRESUBMIT_BASE); no tests to run" >&2; \
	else \
		if [ -n "$$pkgs" ]; then \
			cover=$$(mktemp "$${TMPDIR:-/tmp}/gt-presubmit-cover.XXXXXX") || { echo "presubmit: FAILED making room for the cover profile" >&2; exit 1; }; \
			trap 'rm -f "$$cover"' EXIT; \
			echo "presubmit: go test of the changed packages:" $$pkgs >&2; \
			$(CPU_CLASS) GT_TEST_DOCKER=0 go test -timeout 10m -coverprofile="$$cover" $$pkgs || { echo "presubmit: FAILED at tests" >&2; go run ./internal/land/cmd/changedpkgs -base $(PRESUBMIT_BASE) -podengine-recovery >&2; exit 1; }; \
		fi; \
		if [ -n "$$guards" ]; then \
			echo "presubmit: go test of the tree-wide guard tests:" $$guards >&2; \
			$(CPU_CLASS) GT_TEST_DOCKER=0 go test -timeout 10m $$guards || { echo "presubmit: FAILED at the tree-wide guard tests" >&2; exit 1; }; \
		fi; \
		if [ -n "$$cover" ]; then \
			go run ./internal/presubmit/cmd/errbranch -base $(PRESUBMIT_BASE) -cover "$$cover" || { echo "presubmit: FAILED at the error-branch check" >&2; exit 1; }; \
		fi; \
	fi; \
	echo "presubmit: go.mod rationale check (go run ./internal/presubmit/cmd/gomodrationale)" >&2; \
	go run ./internal/presubmit/cmd/gomodrationale -base $(PRESUBMIT_BASE) || { echo "presubmit: FAILED at the go.mod rationale check (the message above names the commit and the cause)" >&2; exit 1; }; \
	echo "presubmit: test-wait bound check (go run ./internal/presubmit/cmd/testwaits)" >&2; go run ./internal/presubmit/cmd/testwaits -base $(PRESUBMIT_BASE) || { echo "presubmit: FAILED at the test-wait bound check (the message above names the file, line and wait)" >&2; exit 1; }; \
	echo "presubmit: unwired export check (advisory; go run ./internal/presubmit/cmd/unwired)" >&2; go run ./internal/presubmit/cmd/unwired -base $(PRESUBMIT_BASE) || echo "presubmit: WARNING: the unwired export check could not judge the branch; it is advisory and presubmit continues" >&2; \
	echo "presubmit: integration refs list (advisory; go run ./internal/presubmit/cmd/integrationrefs)" >&2; \
	go run ./internal/presubmit/cmd/integrationrefs -base $(PRESUBMIT_BASE) || echo "presubmit: WARNING: the integration refs list could not be read; it is advisory and presubmit continues" >&2; \
	gtdir=$$(mktemp -d) || { echo "presubmit: FAILED making room for the machine-stdout check" >&2; exit 1; }; \
	$(MAKE) --no-print-directory build BUILD_DIR="$$gtdir" >/dev/null || { rm -rf "$$gtdir"; echo "presubmit: FAILED building gt for the machine-stdout check" >&2; exit 1; }; \
	echo "presubmit: machine-readable stdout check (go run ./cmd/machinecheck)" >&2; \
	go run ./cmd/machinecheck -gt "$$gtdir/$(BINARY)" || { rm -rf "$$gtdir"; echo "presubmit: FAILED at the machine-stdout check" >&2; exit 1; }; \
	rm -rf "$$gtdir"; \
	echo "presubmit: PASSED in $$(( $$(date +%s) - $(GATE_START) ))s wall" >&2

# test-slow is the post-landing check: the gate, then the shell tests. There
# is no slow tier any more (gt-ik4a1.9); the name stays because the rig's
# merge_queue.post_land_command names it.
test-slow: gate
	@start=$$(date +%s); \
	GT_TEST_DOCKER=0 $(SHELL_TESTS) || { echo "test-slow: FAILED at shell tests" >&2; exit 1; }; \
	echo "test-slow: PASSED (shell tests in $$(( $$(date +%s) - start ))s wall, after the gate)" >&2

# test runs every tier for a human: the gate and the shell tests (test-slow),
# then test-integration. It starts containers, so run it under `gt slot run`.
test: test-slow test-integration

# The Docker-backed packages (internal/testpolicy/docker.txt, kept exact by
# TestDockerTier). Their container tests skip in the gate and run here.
DOCKER_PKGS := $(addprefix ./,$(shell sed -e 's/\#.*//' internal/testpolicy/docker.txt))

# test-integration runs the //go:build integration tier (real tmux, bd, Dolt,
# the gt binary) and then the Docker-backed packages whole. It passes no -run
# filter, so every test in an integration-tagged file runs whatever its name —
# a filter is what left ~120 of them running nowhere (gt-ik4a1.2). The tag also
# compiles the unit tests in beside them, and those run too.
#
# Each command pins GT_TEST_DOLT_INIT_CONCURRENCY to the scheduler town slot
# count, internal/cmd's schedulerTownSlots. Package beads reads that override
# at init() and otherwise caps test-Dolt inits at its default of 4, so town
# setup queues as soon as the slot cap rises above that (gt-ik4a1.4.9,
# gt-ik4a1.4.12). It is a literal, like GT_TEST_DOCKER, so an inherited value
# cannot decide it; TestMakefileHandsTheContainerOptInToTheSuite and
# internal/makegate (the ported cases) read schedulerTownSlots and fail on drift.
#
# Before changing this target, read the gate section of docs/testing.md: it
# holds when each tier runs, and INTEGRATION_GO_TEST, the runner swap CI uses
# to collect JUnit output from this one definition of the tier.
INTEGRATION_GO_TEST ?= go test
test-integration:
	@test -n "$(strip $(DOCKER_PKGS))" || { echo "test-integration: internal/testpolicy/docker.txt lists no package; refusing to run go test over nothing" >&2; exit 1; }
	GT_TEST_DOCKER=1 GT_TEST_DOLT_INIT_CONCURRENCY=8 $(INTEGRATION_GO_TEST) -tags integration -timeout 20m ./...
	GT_TEST_DOCKER=1 GT_TEST_DOLT_INIT_CONCURRENCY=8 $(INTEGRATION_GO_TEST) -timeout 20m $(DOCKER_PKGS)
	@for m in $(TESTED_MODULES); do echo "test-integration: vet and integration tier in $$m" >&2; (cd "$$m" && go vet -tags integration ./... && go test -tags integration -timeout 20m ./...) || { echo "test-integration: FAILED in $$m" >&2; exit 1; }; done

# test-integration-wall is test-integration with the tier's wall measured
# (gt-ik4a1.4.5): the same two commands, each -json, both through one
# internal/testpolicy/cmd/tierwall run, which prints a line per package,
# slowest first, then the tier's own wall against the 90s the post-merge
# cadence waits for (gt-ik4a1.4). The sweep (cmd/tier-sweep) runs packages one
# at a time, so this target, not the sweep, measures the tier's wall under
# make test-integration, where packages run together.
#
# Both commands also carry -count=1 (gt-gq4gl): the number decides the cadence
# switch (gt-ik4a1.4), and without it a second run on unchanged source is
# served from the Go test cache, so a wall measured from the cache can pass
# the 90s bar a cold run of the same tree would blow. The flag sits after
# $(INTEGRATION_GO_TEST) so a CI runner swap keeps it.
#
# Nothing here fails on wall: wall time varies with host load, and a red
# post-land run reverts landings (gt-z7qtk). TIERWALL_FLAGS=-max-wall=90s asks
# for that failure. Either way the target sets GT_TEST_DOCKER=1 and the same
# GT_TEST_DOLT_INIT_CONCURRENCY as test-integration, so it starts containers
# and belongs under `gt slot run`.
#
# The recipe runs under bash for `set -o pipefail`, which keeps go test's own
# failure red: without it the pipeline's exit status is tierwall's alone, and
# a go test that died before emitting a FAIL event would read green.
# TIERWALL_FLAGS is a variable only so a caller can add -max-wall.
TIERWALL_FLAGS ?=
test-integration-wall: SHELL := /bin/bash
test-integration-wall:
	@test -n "$(strip $(DOCKER_PKGS))" || { echo "test-integration-wall: internal/testpolicy/docker.txt lists no package; refusing to run go test over nothing" >&2; exit 1; }
	@set -o pipefail; { \
		GT_TEST_DOCKER=1 GT_TEST_DOLT_INIT_CONCURRENCY=8 $(INTEGRATION_GO_TEST) -json -count=1 -tags integration -timeout 20m ./...; \
		GT_TEST_DOCKER=1 GT_TEST_DOLT_INIT_CONCURRENCY=8 $(INTEGRATION_GO_TEST) -json -count=1 -timeout 20m $(DOCKER_PKGS); \
	} | go run ./internal/testpolicy/cmd/tierwall $(TIERWALL_FLAGS)

# test-makefile runs the shell tests alone: the same runner (SHELL_TESTS) that
# test-slow runs too, so a second copy cannot drift from it and make
# `make test-slow` run less than this target advertised (gt-tqxdd).
test-makefile:
	GT_TEST_DOCKER=0 $(SHELL_TESTS)
