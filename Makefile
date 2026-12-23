# Everything runs in containers: the host needs only Docker.
#   make up / down       the app (docker-compose.yml), http://localhost:$${WEB_PORT:-8080}
#   make test            Go (vet + race), then web unit, then e2e; exit code is the result
#   make test-go PKG=./internal/segment/...
#   make test-web | e2e | eval
#   make check           offline gofmt + compile + type-check, no tests (what agents run)
#   make doc Q='<pkg> [symbol]'  offline Go docs for a pinned dependency

SHELL := /bin/sh

# One test project per checkout, so two worktrees can run `make test` at once.
TEST_PROJECT ?= campaignify-test-$(shell printf '%s' '$(CURDIR)' | cksum | cut -d ' ' -f 1)
PKG ?= ./...

TEST_COMPOSE := docker compose -p $(TEST_PROJECT) -f docker-compose.test.yml
SHARED_VOLUMES := campaignify-gomod campaignify-gobuild campaignify-npm
APP_SERVICES := setup api worker mockprovider web

# Runs $(1) in the test project, then always tears the project down (also on
# failure or Ctrl-C) and exits with $(1)'s status.
define in_test_project
	@trap '$(TEST_COMPOSE) down -v --remove-orphans -t 5 >/dev/null 2>&1' EXIT; \
	for v in $(SHARED_VOLUMES); do docker volume create $$v >/dev/null || exit 1; done; \
	$(1)
endef

RUN_GO  := PKG='$(PKG)' $(TEST_COMPOSE) run --rm gotest
# Compile and type-check only, offline: no databases, no tests, no downloads
# (GOPROXY=off, npm --offline). The one command parallel agents may run.
RUN_CHECK := $(TEST_COMPOSE) run --rm --no-deps -T -e GOPROXY=off gotest sh -c 'test -z "$$(gofmt -l . | tee /dev/stderr)" && go build ./... && go build -tags tools ./internal/platform/ && go vet ./...' \
	&& $(TEST_COMPOSE) run --rm --no-deps -T webtest sh -c 'npm ci --offline --no-progress >/dev/null && npm run typecheck'
RUN_DOC := $(TEST_COMPOSE) run --rm --no-deps -T -e GOPROXY=off -e GOFLAGS='-mod=readonly -tags=tools' gotest go doc $(Q)
RUN_WEB := $(TEST_COMPOSE) run --rm webtest
# Pull the Playwright image (about 2 GB) before anything starts, so a slow
# first pull shows progress and a failed one exits non-zero at once. Only when
# missing: later runs need no registry access.
RUN_E2E := $(TEST_COMPOSE) pull --policy missing e2e && $(TEST_COMPOSE) build $(APP_SERVICES) && $(TEST_COMPOSE) run --rm e2e

.PHONY: up down test test-go test-web e2e eval check doc

up:
	docker compose up --build

down:
	docker compose down -v

test:
	$(call in_test_project,$(RUN_GO) && $(RUN_WEB) && $(RUN_E2E))

test-go:
	$(call in_test_project,$(RUN_GO))

test-web:
	$(call in_test_project,$(RUN_WEB))

e2e:
	$(call in_test_project,$(RUN_E2E))

check:
	$(call in_test_project,$(RUN_CHECK))

# Go package docs, offline, from the module cache in the container, e.g.
#   make doc Q='github.com/anthropics/anthropic-sdk-go/v2 OutputConfigParam'
doc:
	@test -n "$(Q)" || { echo "usage: make doc Q='<package> [symbol]'" >&2; exit 2; }
	$(call in_test_project,$(RUN_DOC))

# Runs the eval set (evals/cases) against the dev stack's seeded database and
# writes evals/reports/<date>-<provider>-<model>.md. It uses the dev stack's
# environment: the mock LLM without ANTHROPIC_API_KEY, Claude with it. Runs as
# the host user so the report lands writable in the checkout.
eval:
	docker compose run --rm --build --user "$$(id -u):$$(id -g)" \
		-v "$(CURDIR)/evals:/evals" -e EVAL_CASES=/evals/cases -e EVAL_REPORTS=/evals/reports \
		api /app/eval
