# Podium build / test orchestration.
#
# Most targets dispatch to `go` and the tools under `tools/`.
#
# Conventions:
#   GOFLAGS extra flags forwarded to `go test`.

SHELL := /bin/bash

GO    ?= go

# Build-time version metadata. Override on the command line:
#   make build VERSION=v0.1.0
# A release pipeline that pushes binaries should set all three.
# The default is the git describe output as a Semantic Versioning version:
# v0.8.0-3-gabc1234-dirty becomes 0.8.0+3.gabc1234.dirty, so a build after a
# tag compares equal to the tag under the client version floor (§7.2.3) and
# a min_server_version pin instead of reading as a pre-release below it.
VERSION ?= $(shell (git describe --tags --dirty --always 2>/dev/null || echo dev) | \
	sed -E 's/^v//; s/-([0-9]+)-g([0-9a-f]+)/+\1.g\2/; s/-dirty$$/.dirty/; s/^([0-9]+\.[0-9]+\.[0-9]+)\.dirty$$/\1+dirty/')
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# RELEASE_DATE is empty unless a release pipeline sets it. The age of the
# embedded public-good Sigstore root counts from it (§4.7.11), so a build
# from a checkout leaves it empty and its embedded root has an unknown age.
RELEASE_DATE ?=

# -ldflags injects the values into internal/buildinfo at link time.
LDFLAGS := -X 'github.com/lennylabs/podium/internal/buildinfo.Version=$(VERSION)' \
           -X 'github.com/lennylabs/podium/internal/buildinfo.Commit=$(COMMIT)' \
           -X 'github.com/lennylabs/podium/internal/buildinfo.Date=$(DATE)' \
           -X 'github.com/lennylabs/podium/internal/buildinfo.ReleaseDate=$(RELEASE_DATE)'

.PHONY: help test test-live test-live-external test-live-kind test-auth-dex bench build \
        lint golangci-lint update-golden \
        speccov speccov-uncovered speccov-drift speccov-report \
        doccov doccov-report doccov-check \
        coverage coverage-budget coverage-per-package coverage-gate \
        matrix matrix-list matrix-audit matrix-scaffold \
        services-up services-down services-logs services-status \
        dex-up dex-down \
        docs-build docs-dev docs-check \
        tools clean

help:
	@echo "Podium make targets:"
	@echo "  test             Run the full Go test suite"
	@echo "  test-live        Run the suite with env vars pointing at docker-compose services"
	@echo "  test-live-external  Run the suite against managed vector/embedding services (PODIUM_LIVE_EXTERNAL=1)"
	@echo "  test-live-kind   Run the Helm chart upgrade from v0.4.0 on a kind cluster (PODIUM_LIVE_KIND=1)"
	@echo "  test-auth-dex    Bring up the bundled Dex and run the live device-code login e2e"
	@echo "  bench            Run §7.1 latency benchmarks (informational)"
	@echo "  lint             Run golangci-lint at the pinned GOLANGCI_LINT_VERSION"
	@echo "  golangci-lint    Install the pinned golangci-lint into ./bin/"
	@echo "  update-golden    Re-run tests with UPDATE_GOLDEN=1"
	@echo "  speccov          Print spec-section coverage report"
	@echo "  speccov-uncovered  Print spec sections with no citing test"
	@echo "  speccov-drift    Fail if any test cites a missing spec section"
	@echo "  doccov-report    Print runnable doc pages with their manifest disposition"
	@echo "  doccov-check     Fail if a runnable doc page lacks a covering test or waiver"
	@echo "  coverage         Run tests with -coverprofile and print summary"
	@echo "  coverage-budget  Assert overall coverage >= COVERAGE_MIN (default 50)"
	@echo "  coverage-per-package  Print per-package coverage breakdown"
	@echo "  coverage-gate    Run all coverage checks the CI runs"
	@echo "  matrix-audit     Audit spec-table coverage (§6.7.1, §6.10, etc.)"
	@echo "  matrix-list      List the documented spec matrices"
	@echo "  matrix-scaffold  Print Go test stubs for missing matrix cells"
	@echo "  services-up      Start Postgres + MinIO (+ bucket) for live tests"
	@echo "  services-down    Stop the local services (keeps volumes)"
	@echo "  services-logs    Tail logs from the local services"
	@echo "  services-status  Show the local service container status"
	@echo "  dex-up           Start only the bundled Dex IdP (issuer http://localhost:5556/dex)"
	@echo "  dex-down         Stop and remove the bundled Dex IdP"
	@echo "  build            Build podium, podium-server, podium-mcp into ./bin/ with version metadata"
	@echo "  tools            Build the helper binaries to ./bin/"
	@echo "  clean            Remove build artifacts"

# ----- Test lanes ------------------------------------------------------------

# Optional env file (gitignored) supplying the credentials the integration and
# live tests read: Postgres, S3, the managed vector backends, the embedding
# providers, and the live-lane switches. Copy test.env.example to test.env and
# fill in the services you have. LOAD_TEST_ENV sources it into the recipe shell
# when present so a single file drives every lane below; each recipe's own
# assignments still win, and a missing file is a no-op (CI uses its injected
# secrets instead). The test/e2e and test/integration suites also load it
# directly through internal/testenv, so `go test ./test/...` without make picks
# it up too. Override the path with `make test TEST_ENV_FILE=/path/to/env`.
TEST_ENV_FILE ?= test.env
LOAD_TEST_ENV = set -a; [ -f "$(TEST_ENV_FILE)" ] && . "./$(TEST_ENV_FILE)"; set +a;

# Single-lane test target: the entire Go suite runs in one invocation.
# Tier 2 integration tests gate themselves on PODIUM_LIVE_* env vars and
# are skipped by default. Use `make test-live` to opt in.
test:
	$(LOAD_TEST_ENV) $(GO) test $(GOFLAGS) -count=1 ./...

# Run the full suite with env vars pointing at the local docker-compose
# services (see docker-compose.yml + `make services-up`). Tests that
# exercise real Postgres / S3 take the live path; everything else runs
# unchanged. Override any of LIVE_* below to point at a different
# backend (managed Postgres, real S3, etc.).
#
# Sigstore live tests stay manual; see RELEASING.md for the env vars
# to set when validating signing changes before a release.
LIVE_POSTGRES_DSN ?= postgres://podium:podium@localhost:5432/podium?sslmode=disable
LIVE_S3_ENDPOINT  ?= http://localhost:9000
LIVE_S3_BUCKET    ?= podium
LIVE_S3_KEY       ?= minioadmin
LIVE_S3_SECRET    ?= minioadmin
LIVE_S3_USE_SSL   ?= false

test-live:
	$(LOAD_TEST_ENV) PODIUM_POSTGRES_DSN="$(LIVE_POSTGRES_DSN)" \
	PODIUM_S3_ENDPOINT="$(LIVE_S3_ENDPOINT)" \
	PODIUM_S3_BUCKET="$(LIVE_S3_BUCKET)" \
	PODIUM_S3_ACCESS_KEY_ID="$(LIVE_S3_KEY)" \
	PODIUM_S3_SECRET_ACCESS_KEY="$(LIVE_S3_SECRET)" \
	PODIUM_S3_USE_SSL="$(LIVE_S3_USE_SSL)" \
	$(GO) test $(GOFLAGS) -p 1 -count=1 ./...

# Run the full suite against managed vector backends (Pinecone, Weaviate
# Cloud, Qdrant Cloud) and embedding providers (OpenAI, Cohere, Voyage,
# Ollama). PODIUM_LIVE_EXTERNAL=1 is the master switch; each managed
# vector/embedding live test additionally gates on its own per-service
# credentials and skips with a reason when they are absent, so a partial
# credential set runs only the subset it can reach. Per-service credentials
# are read from the ambient environment (CI injects them from secrets; set
# them in your shell for local runs). The vars are forwarded explicitly
# below so the credential surface this lane consumes is legible; an unset
# var stays empty and its sub-suite skips.
#
# PODIUM_VECTOR_BACKEND and PODIUM_EMBEDDING_PROVIDER are deliberately NOT
# forwarded. Both are read with os.LookupEnv (serverboot.go), so a var set to
# the empty string is an explicit §13.12 choice ("disable embedding
# generation; search degrades to BM25-only"), distinct from unset. Forwarding
# `PODIUM_VECTOR_BACKEND="$$PODIUM_VECTOR_BACKEND"` when the operator left it
# unset injects an empty-but-set value, which the zero-flag standalone tests
# (TestConfigZeroFlag_*) see as "embeddings off" and the sqlite-vec + ollama
# default never engages. make exports the ambient environment to recipes
# anyway, so an operator who does pin a backend in their shell still has it
# applied; leaving these two off keeps an unset var unset.
#
# Postgres and S3 are forwarded too so the pgvector depth tests and the
# managed-stack e2e take their live paths when a stack is running (the
# release workflow sets these to its service values).
#
# -p 1 serializes package test binaries. Several packages (pkg/store,
# pkg/vector, test/integration, test/e2e) drive the one shared Postgres
# database and reset global state (store.Postgres.ResetForTest drops every org
# schema and truncates public.tenants). go test runs package binaries in
# parallel by default, so without -p 1 one package's reset wipes another
# package's rows mid-test. The release/nightly workflows avoid this by running
# the Postgres-backed packages as separate serial steps; this single-invocation
# lane needs -p 1 to get the same isolation. Tests inside one package stay
# parallel.
test-live-external:
	$(LOAD_TEST_ENV) PODIUM_LIVE_EXTERNAL=1 \
	PODIUM_EMBEDDING_MODEL="$$PODIUM_EMBEDDING_MODEL" \
	PODIUM_PINECONE_API_KEY="$$PODIUM_PINECONE_API_KEY" \
	PODIUM_PINECONE_INDEX="$$PODIUM_PINECONE_INDEX" \
	PODIUM_PINECONE_HOST="$$PODIUM_PINECONE_HOST" \
	PODIUM_PINECONE_NAMESPACE="$$PODIUM_PINECONE_NAMESPACE" \
	PODIUM_PINECONE_INFERENCE_MODEL="$$PODIUM_PINECONE_INFERENCE_MODEL" \
	PODIUM_PINECONE_SELFEMBED_INDEX="$$PODIUM_PINECONE_SELFEMBED_INDEX" \
	PODIUM_PINECONE_CONTROL_PLANE="$$PODIUM_PINECONE_CONTROL_PLANE" \
	PODIUM_WEAVIATE_URL="$$PODIUM_WEAVIATE_URL" \
	PODIUM_WEAVIATE_API_KEY="$$PODIUM_WEAVIATE_API_KEY" \
	PODIUM_WEAVIATE_COLLECTION="$$PODIUM_WEAVIATE_COLLECTION" \
	PODIUM_WEAVIATE_VECTORIZER="$$PODIUM_WEAVIATE_VECTORIZER" \
	PODIUM_WEAVIATE_SELFEMBED_COLLECTION="$$PODIUM_WEAVIATE_SELFEMBED_COLLECTION" \
	PODIUM_QDRANT_URL="$$PODIUM_QDRANT_URL" \
	PODIUM_QDRANT_API_KEY="$$PODIUM_QDRANT_API_KEY" \
	PODIUM_QDRANT_COLLECTION="$$PODIUM_QDRANT_COLLECTION" \
	PODIUM_QDRANT_INFERENCE_MODEL="$$PODIUM_QDRANT_INFERENCE_MODEL" \
	PODIUM_QDRANT_SELFEMBED_COLLECTION="$$PODIUM_QDRANT_SELFEMBED_COLLECTION" \
	OPENAI_API_KEY="$$OPENAI_API_KEY" \
	PODIUM_OPENAI_MODEL="$$PODIUM_OPENAI_MODEL" \
	PODIUM_OPENAI_BASE_URL="$$PODIUM_OPENAI_BASE_URL" \
	PODIUM_OPENAI_ORG="$$PODIUM_OPENAI_ORG" \
	COHERE_API_KEY="$$COHERE_API_KEY" \
	PODIUM_COHERE_MODEL="$$PODIUM_COHERE_MODEL" \
	VOYAGE_API_KEY="$$VOYAGE_API_KEY" \
	PODIUM_VOYAGE_MODEL="$$PODIUM_VOYAGE_MODEL" \
	PODIUM_OLLAMA_URL="$$PODIUM_OLLAMA_URL" \
	PODIUM_OLLAMA_MODEL="$$PODIUM_OLLAMA_MODEL" \
	PODIUM_POSTGRES_DSN="$$PODIUM_POSTGRES_DSN" \
	PODIUM_S3_ENDPOINT="$$PODIUM_S3_ENDPOINT" \
	PODIUM_S3_BUCKET="$$PODIUM_S3_BUCKET" \
	PODIUM_S3_ACCESS_KEY_ID="$$PODIUM_S3_ACCESS_KEY_ID" \
	PODIUM_S3_SECRET_ACCESS_KEY="$$PODIUM_S3_SECRET_ACCESS_KEY" \
	PODIUM_S3_USE_SSL="$$PODIUM_S3_USE_SSL" \
	$(GO) test $(GOFLAGS) -p 1 -count=1 ./...

# ----- Local services for live tests ---------------------------------------

# Honors `docker compose` (v2) by default; set DOCKER_COMPOSE=docker-compose
# to use the legacy v1 CLI.
DOCKER_COMPOSE ?= docker compose

# docker-compose.yml pins container names such as podium-postgres, so only
# one stack of them can exist on a host. Compose names its project after the
# directory by default, and a git worktree or a clone in a directory not named
# podium would then start a second project whose containers collide with the
# first one's names. Fixing the project name makes every checkout's targets
# manage the one stack, its containers and its volumes, which is the project a
# checkout named podium already uses. An explicit COMPOSE_PROJECT_NAME wins.
COMPOSE_PROJECT_NAME ?= podium
export COMPOSE_PROJECT_NAME

# Live tests only need Postgres + MinIO + the bucket bootstrap. Naming
# them explicitly keeps `make services-up` from building the registry
# image and starting Dex (the full evaluation stack `docker compose up -d`
# brings up; see docker-compose.yml).
services-up:
	$(DOCKER_COMPOSE) up -d postgres minio bootstrap
	@echo "Services starting; check status with: make services-status"

services-down:
	$(DOCKER_COMPOSE) down

services-logs:
	$(DOCKER_COMPOSE) logs -f

services-status:
	$(DOCKER_COMPOSE) ps

# ----- Bundled Dex IdP for the device-code login e2e ------------------------

# `make services-up` deliberately excludes Dex; the device-code login e2e is
# the only test that needs it, so it gets its own targets. Dex has no
# dependencies and stores to an ephemeral SQLite file, so `dex-up` alone is
# enough to exercise `podium login`. The issuer is reached from the host at
# http://localhost:5556/dex (the compose file maps container port 5556).
dex-up:
	$(DOCKER_COMPOSE) up -d dex
	@echo "Dex starting at http://localhost:5556/dex; readiness is probed by the test."

dex-down:
	$(DOCKER_COMPOSE) rm -sf dex

# Bring up the bundled Dex and run the live device-code login e2e against it.
# The test (test/e2e/dex_login_test.go) drives the real `podium login`
# RFC 8628 device-code flow against Dex (http://localhost:5556/dex),
# programmatically completes the device approval as the static user, and
# asserts login obtains a token and prints the issued sub/email. It self-skips
# when Dex is unreachable, so this target is the supported way to run it.
# PODIUM_LIVE_DEX=1 marks the opt-in for parity with the other live lanes; the
# test gates on Dex reachability regardless. -run pins the single test so the
# rest of the suite is not pulled in.
test-auth-dex: dex-up
	$(LOAD_TEST_ENV) PODIUM_LIVE_DEX=1 $(GO) test $(GOFLAGS) -count=1 -run TestDexLogin ./test/e2e/...

# Run the chart's §13.4 upgrade procedure from v0.4.0 on a kind cluster. The
# test (test/chart/kind_upgrade_test.go) builds the current image and the
# v0.4.0 image from a git worktree, creates the kind cluster podium-live,
# walks the upgrade procedure in docs/deployment/operations/upgrade-notes.md, and deletes the
# cluster, the worktree, and both images. It needs docker with a running
# daemon, kind, kubectl, helm, and git, and it skips without PODIUM_LIVE_KIND=1.
test-live-kind:
	PODIUM_LIVE_KIND=1 $(GO) test $(GOFLAGS) -count=1 -timeout 120m -run TestChart_KindUpgradeFromV040 -v ./test/chart/

# Run the §7.1 latency benchmark suite. Output is informational;
# CI does not gate on absolute numbers because cloud runners vary.
bench:
	$(GO) test -bench=. -benchmem -benchtime=10x -run=^$$ ./test/bench/...

# ----- Coverage / spec traceability -----------------------------------------

speccov: speccov-report

speccov-report: tools
	@./bin/speccov report

speccov-uncovered: tools
	@./bin/speccov uncovered

speccov-drift: tools
	@./bin/speccov drift

# ----- Doc-example coverage -------------------------------------------------

doccov: doccov-check

doccov-report: tools
	@./bin/doccov report

doccov-check: tools
	@./bin/doccov check

COVERAGE_MIN ?= 50

coverage: tools
	@./bin/coverage report

coverage-budget: tools
	@./bin/coverage budget -min $(COVERAGE_MIN)

coverage-per-package: tools
	@./bin/coverage per-package

# ----- Matrix audit ---------------------------------------------------------

matrix: matrix-audit

matrix-audit: tools
	@./bin/matrix audit

matrix-list: tools
	@./bin/matrix list

matrix-scaffold: tools
	@./bin/matrix scaffold

coverage-gate: lint speccov-drift matrix-audit doccov-check coverage-budget

# ----- Lint / golden / tools / clean ----------------------------------------

# golangci-lint is pinned and installed into a versioned directory under bin/,
# so `make lint` runs the same release locally and in CI regardless of what is
# on PATH. Bumping GOLANGCI_LINT_VERSION installs the new release on the next
# run. The install builds with the local Go toolchain, which keeps the linter
# able to load packages that need the go.mod Go version.
GOLANGCI_LINT_VERSION ?= v2.14.0
GOLANGCI_LINT := bin/golangci-lint-$(GOLANGCI_LINT_VERSION)/golangci-lint

$(GOLANGCI_LINT):
	@mkdir -p $(dir $@)
	GOBIN=$(CURDIR)/$(dir $@) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

golangci-lint: $(GOLANGCI_LINT)

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run

update-golden:
	UPDATE_GOLDEN=1 $(GO) test $(GOFLAGS) -count=1 ./...

# ---- documentation site ----------------------------------------------------
# The site generator reads the markdown under docs/ and writes site/dist. It
# needs Node 20 or later; npm ci is run on demand so a first build works from a
# clean checkout.

site/node_modules:
	cd site && npm ci

docs-build: site/node_modules
	cd site && npm run build

docs-dev: site/node_modules
	cd site && npm run dev

docs-check: site/node_modules
	cd site && npm run check && npm test

build:
	@mkdir -p bin
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/podium ./cmd/podium
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/podium-server ./cmd/podium-server
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/podium-mcp ./cmd/podium-mcp

tools:
	@mkdir -p bin
	$(GO) build -o bin/speccov ./tools/speccov
	$(GO) build -o bin/matrix ./tools/matrix
	$(GO) build -o bin/coverage ./tools/coverage
	$(GO) build -o bin/doccov ./tools/doccov

clean:
	rm -rf bin coverage.out
