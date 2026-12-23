# Everything runs in containers: the host needs only Docker.
#   make up / down       the app (docker-compose.yml), http://localhost:$${WEB_PORT:-8080}
#   make test            Go (vet + race), then web unit, then e2e; exit code is the result
#   make test-go PKG=./internal/segment/...
#   make test-web | e2e | eval
#   make check           offline compile + type-check, no tests (what agents run)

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
RUN_CHECK := $(TEST_COMPOSE) run --rm --no-deps -T -e GOPROXY=off gotest sh -c 'test -z "$$(gofmt -l . | tee /dev/stderr)" && go build ./... && go vet ./...' \
	&& $(TEST_COMPOSE) run --rm --no-deps -T webtest sh -c 'npm ci --offline --no-progress >/dev/null && npm run typecheck'
RUN_WEB := $(TEST_COMPOSE) run --rm webtest
# Pull the Playwright image (about 2 GB) before anything starts, so a slow
# first pull shows progress and a failed one exits non-zero at once. Only when
# missing: later runs need no registry access.
RUN_E2E := $(TEST_COMPOSE) pull --policy missing e2e && $(TEST_COMPOSE) build $(APP_SERVICES) && $(TEST_COMPOSE) run --rm e2e

.PHONY: up down test test-go test-web e2e eval check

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

# Runs the eval binary (a stub until Wave 7, which exits 2). It goes through
# the dev stack's network and environment, so a set ANTHROPIC_API_KEY is used.
eval:
	docker compose run --rm --build --no-deps api /app/eval
