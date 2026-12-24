# Implementation plan: one feature per wave, parallel agents inside it

> **Status: agreed with the user (2026-12-23).** The plan implements the locked
> [architecture](architecture.md) and [DECISIONS.md](../DECISIONS.md), and
> changes nothing in them.

## 1. How the waves work

- **One feature per wave.** As `.claude/rules/scope-and-priorities.md`
  requires, a feature is finished end to end before the next one starts:
  backend, frontend, tests and docs.
  - Wave 1 is the walking skeleton: the thinnest real path through every core
    feature.
  - Waves 2–6 each make one core feature complete.
  - Wave 7 runs the evals and polishes.
  - Wave 8 prepares the submission.

  If time runs out after a wave, every feature built so far works. The
  remaining ones go into README "Known limitations".
- **Parallel inside a wave.** A feature is split by layer, for example domain
  package, LLM path, API, web. Each part goes to an agent that owns its own
  paths. All agents build against contracts frozen in Wave 0, so none waits
  for another or changes another's inputs, tests or result.
- **A gate closes each wave.** The main session, with the user:
  1. merges the agents' branches;
  2. wires whatever crosses ownership (the `cmd/*` binaries);
  3. verifies;
  4. records.

  The next wave starts only after its gate passes.
- **Agent configuration, as the user decided:**
  - every spawned agent and subagent runs on **Claude Sonnet 5.5 at medium
    effort** (Agent tool: `model: sonnet`, `effort: medium`). Waves 0–2 ran on
    Opus 5.5; the user switched from Wave 3 on (D19);
  - each runs in its own git worktree (`isolation: worktree`);
  - all agents of a wave are spawned in one message;
  - **agents only write code.** They run no tests and no downloads (images,
    modules, packages). The exceptions are `make check`, an offline compile
    and type-check that takes seconds, and `make doc`, offline Go docs for
    the pinned dependencies. The main session does everything else:
    downloads as background tasks, tests at the gate. Waiting on agents that
    test and download stalled Wave 0 for over 20 minutes.

  Medium effort means less exploration per agent. So the cards spell out the
  paths, the sections to read and the required tests, and agents stop and
  report rather than guess.

```mermaid
flowchart LR
  W0["Wave 0<br/>foundation + contracts"] --> W1["Wave 1<br/>walking skeleton"]
  W1 --> W2["Wave 2 · F1<br/>segment + audience"]
  W2 --> W3["Wave 3 · F2<br/>streamed copy"]
  W3 --> W4["Wave 4 · F3<br/>edit, preview, approve"]
  W4 --> W5["Wave 5 · F4<br/>delivery"]
  W5 --> W6["Wave 6 · F5<br/>live status + ops"]
  W6 --> W7["Wave 7<br/>evals + polish"]
  W7 --> W8["Wave 8<br/>submission"]
```

| Wave | Feature | Agents in parallel (Sonnet 5.5, medium effort) |
|---|---|---|
| 0 | Foundation and contracts | main session: contracts ‖ `W0-infra` |
| 1 | Walking skeleton | `W1-gen-path` · `W1-send-path` · `W1-api-path` · `W1-web` |
| 2 | F1: brief → validated segment → audience counts | `W2-segment` · `W2-llm-segment` · `W2-seed` · `W2-web` |
| 3 | F2: streamed copy within limits, with placeholders | `W3-content` · `W3-llm-content` · `W3-web` |
| 4 | F3: preview, edit (group builder), approve | `W4-backend` · `W4-web-builder` · `W4-web-flow` |
| 5 | F4: queue → provider at ≤100/s, no duplicates, retries | `W5-delivery` · `W5-ratelimit` · `W5-mockprovider` · `W5-reliability` |
| 6 | F5: live status, metrics, health | `W6-backend` · `W6-web` |
| 7 | Evals and polish | `W7-eval` · `W7-e2e` · `W7-adversarial` · `W7-web-polish` |
| 8 | Submission | main session + user |

## 2. Rules that keep agents from interfering

Every agent follows all of these.

1. **Exclusive ownership.** Each card lists the paths the agent owns, and
   everything else is read-only for it.
   - Ownership can change between waves, never within one.
   - At the gate, `scripts/wave-check.sh` rejects a branch that changed a
     path outside its card.
2. **Contracts are frozen.**
   - The files listed under W0-contracts are read-only from Gate 0 on.
   - If a contract is wrong or incomplete, the agent stops and reports. It
     never copies a contract type, adds an adapter, or works around it
     locally.
   - The main session decides with the user, changes the contract, and tells
     the affected agents.
3. **Dependencies are frozen.**
   - `go.mod`/`go.sum` and `web/package.json` plus its lockfile are complete
     after Wave 0.
   - Go dependencies are pinned by blank imports in
     `internal/platform/deps.go`, so `go mod tidy` cannot drop them.
   - Agents never run `go get`, `go mod tidy` or `npm install <pkg>`. Needing a
     new dependency is a contract change.
4. **The schema is frozen.** Wave 0 writes every migration.
5. **Own worktree, own branch.**
   - Agents make small commits whose messages say why.
   - They never touch `main` and never rewrite history.
   - The gate merges with `git merge --no-ff`.
6. **Agents write code and tests; the main session runs them.**
   - Agents write the tests their card requires, but never run them.
   - The only commands an agent runs are `make check` (`gofmt`, `go build`,
     a build of every pinned dependency, and `go vet`, which type-checks the
     tests too, all with `GOPROXY=off`; then the web type-check with
     `npm ci --offline`) and `make doc Q='<package> [symbol]'` (offline
     `go doc` for a pinned dependency, such as the Anthropic SDK). No
     databases, no tests, no downloads. Nothing else: no other `make` target,
     `docker`, `go` or `npm` command, and no reading outside the repository
     (the module cache included: use `make doc`).
   - The main session keeps the shared caches complete before a wave
     (`go mod download` into the module cache volume), so both commands work
     offline.
   - The main session pre-pulls images and dependencies as background tasks,
     and runs each branch's tests at the gate (`make test-go PKG=…`,
     `make test-web`, then the full `make test` on `main`).
   - Test runs stay isolated: a Compose project named after the checkout, no
     host ports, a fresh database and Valkey key prefix per test.
7. **Shared golden files instead of shared code.** Where two agents must agree,
   both test against the same files in `contracts/fixtures/`:
   - Go content validation and the web counters;
   - the API and the web client;
   - the segment schema and the group builder.
8. **Docs belong to the gate.** Agents do not edit any of these; the gate
   updates them for the finished feature:
   - `README.md`, `CLAUDE.md`, `DECISIONS.md`;
   - `docs/`;
   - `.claude/`.

### Agent brief

The main session starts each agent with this brief, filled in from its card:

> You are agent `<card>` in wave `<N>` of `docs/implementation-plan.md`. Read
> your card, `CLAUDE.md`, the architecture sections and rule files the card
> lists, and the contract files.
>
> Work only inside the paths you own. Stop and report, instead of working
> around it, when:
> - a contract is wrong or missing something;
> - you need a dependency;
> - you need to touch a path you don't own;
> - the code and `docs/architecture.md` disagree.
>
> Only write code and tests. The commands you may run are `make check`
> (offline compile and type-check, a few seconds; run it before each commit
> and fix what it reports) and `make doc Q='<package> [symbol]'` (offline Go
> docs for a pinned dependency). Do not run tests, any other `make` target, Docker,
> `go`, `npm` or any download; the main session runs the tests at the gate.
> Nothing executes your code before the gate, so read it carefully. Make small
> commits whose messages say why.

### Agent report

Each agent's report contains:

- the files it changed;
- the tests it wrote, and what each one proves (not run: the gate runs them);
- the last `make check` result;
- a review focus: the 2–4 places most likely to be wrong;
- contract problems it hit;
- anything it did not finish.

### Every gate

1. Run `scripts/wave-check.sh` on each branch.
2. Run each branch's own tests (`make test-go PKG=…`, `make test-web`) and
   fix what fails, then merge it with `--no-ff`.
3. Wire what crosses ownership (the `cmd/*` binaries) and fix integration
   problems.
4. `make test` is green on `main`.
5. From a clean `docker compose down -v && docker compose up`, with no `.env`,
   walk the flow built so far in the browser. **The user walks it too.**
6. **The user reviews each agent's tests and review focus.**
7. Update the docs for the finished feature: README (including Known
   limitations) and `CLAUDE.md`.
8. Export the sessions, run the check, commit, and push on the user's go.

## 3. Wave 0: foundation and contracts

Wave 0 runs in three steps:

1. The main session commits `backend/go.mod`, `go.sum` and
   `internal/platform/deps.go` to `main`, with every Go dependency.
2. `W0-infra` starts from that commit.
3. The main session writes the contracts while `W0-infra` works.

### W0-contracts (main session, with the user)

**Owns. These files are the contracts and stay frozen after Gate 0:**

- `backend/go.mod`, `backend/go.sum`, `backend/internal/platform/**`;
- `backend/internal/store/**`: database pool, migrations, transaction helper;
- `backend/internal/testenv/**`: per-test databases and Valkey prefixes;
- the shared leaf packages `channel`, `validation`, `jobs` (River job args)
  and `providerapi` (the provider's wire types), all files;
- the domain contract files:
  - `segment/rule.go`, `segment/refdata.go`, `segment/schema_contract_test.go`;
  - `content/types.go`, `content/golden_contract_test.go`;
  - `llm/client.go`;
  - `ratelimit/limiter.go`;
  - `generation/service.go`;
  - `campaign/service.go`;
  - `httpapi/dto.go`, `httpapi/events.go`, `httpapi/contract_test.go`;

  all under `backend/internal/`;
- `contracts/fixtures/**`;
- `docs/api.md`;
- `web/src/api/types.ts`, `web/src/testids.ts`.

How the contracts let agents of one wave work in parallel:

- `segment` and `content` expose an `Engine` interface. Consumers in the
  same wave (`campaign`, `generation`, `delivery`) test against a fake, and
  the gate wires the real implementation.
- Job args (`jobs`) and the provider's wire types (`providerapi`) are leaf
  packages, so the api never imports the worker and the mock provider never
  imports our delivery code.
- Each contract file states what is frozen. The implementer of an `Engine`
  adds files to the package and asserts `var _ Engine = (*impl)(nil)`.

**Builds:**

- **`platform`:**
  - config from environment variables, with defaults so that Compose runs
    without `.env`;
  - a `Clock` (real and fake);
  - a JSON `slog` logger;
  - the metrics registry;
  - the Valkey client.
- **`store`:**
  - the `pgx` pool;
  - embedded migrations for every table in architecture §4;
  - River's migrations (`rivermigrate`);
  - a transaction helper.

  Domain SQL lives in the domain packages, not in `store`.
- **`testenv`:** a fresh, migrated database per test (cloned from a template
  built once across test processes) and a private Valkey key prefix per test.
- **Domain contracts: types and interfaces only, no logic.**
  - `segment`: rule types (§7.1), enumerations and reference data (cities),
    limits, error codes, the `Engine` interface, the reachability SQL
    fragments, and `Schema()` (the builder schema, data only).
  - `content`: `Content`, the placeholder whitelist, limits, error codes,
    the measurement types, the `Engine` interface.
  - `validation`: `FieldError`, shared by every validator.
  - `llm`:
    - the `Client` interface;
    - `Request` (task, system prompt, messages, JSON schema, max tokens),
      `Response` and `Stream`;
    - typed errors for `refusal` and `max_tokens`.
  - `ratelimit`: the `Limiter` interface (`Wait`, `Pause`, `PausedUntil`,
    `Ready`) and the key names.
  - `jobs`: River job args (`SendMessage{MessageID}`, `FinaliseCampaigns`);
    `providerapi`: the provider's wire types (§8).
  - `generation.Service`, called by `campaign`. It takes the brief, the rule
    and the placeholder lengths, returns validated output or errors, and
    records `llm_generations`. It never writes `campaigns`.
  - `campaign.Service`, the only thing `httpapi` calls.
  - `httpapi`: request/response DTOs and SSE event types.
- **`docs/api.md`:**
  - every endpoint in §9, with request and response examples;
  - the error shape;
  - SSE event names and payloads;
  - the progress snapshot.
- **`contracts/fixtures/`:**
  - a JSON response per endpoint;
  - SSE streams for content generation (including a reset and a repair) and
    for progress;
  - the segment-schema response;
  - content golden vectors: text and placeholders, mapped to code points,
    worst-case length, encoding, parts and errors.
- **Web contract files:**
  - `web/src/api/types.ts`, mirroring `dto.go`;
  - `web/src/testids.ts`, the `data-testid` names that both the web and the
    e2e test use.
- **Doc updates:**
  - D15 completed with the exact dependency list, including `yaml.v3` for the
    eval cases and the web test libraries;
  - architecture §12 updated for `contracts/`, `store/migrations` and the
    test folders.

### W0-infra

**Owns:**

- `backend/Dockerfile`, `web/Dockerfile`, `web/nginx.conf`;
- `docker-compose.yml`, `docker-compose.test.yml`, `Makefile`, `.env.example`;
- `scripts/wave-check.sh`;
- the web scaffold:
  - `web/package.json` and its lockfile;
  - the Vite, TypeScript and Vitest configs;
  - `web/index.html`;
  - the app shell (`main.ts`, router, empty views);
- `backend/cmd/*/main.go` stubs.

**Reads:**

- architecture §2, §3, §11, §12, D14, D15;
- `.claude/rules/testing-and-verification.md`.

**Builds:**

- **Images:** one backend image for all binaries (multi-stage). A web image:
  Vite build served by nginx, with an `/api` proxy and SSE left unbuffered.
- **`docker-compose.yml`:**
  - services: postgres, valkey, setup, api, worker ×2, mockprovider, web;
  - healthchecks;
  - no `.env` needed.
- **`docker-compose.test.yml`:**
  - a Go test runner (`-race`), a Node test runner, Playwright's official
    image, Postgres and Valkey;
  - no host ports;
  - the Compose project named after the worktree;
  - Go and npm cache volumes shared across projects.
- **`Makefile` targets:** `up`, `down`, `test`, `test-go PKG=…`, `test-web`,
  `e2e`, `eval`.
- **Stubs:** each binary serves `/healthz` and `/readyz`. `setup` runs and
  exits 0.
- **Web scaffold:**
  - every web dependency;
  - a fixture mode for the Vite dev server that serves `contracts/fixtures` as
    the API, so the web can be built before the backend exists.
- **`scripts/wave-check.sh <branch> <owned path>…`:** lists the files the
  branch changed outside the owned paths, and exits 1 if there are any.

**Done when** (checked by the main session at Gate 0; this agent started
before the "agents only write code" rule and ran some of these itself):

- `docker compose up` with no `.env` brings every service to healthy, and the
  app shell loads through nginx;
- `make test` runs the Go and Vitest suites in containers and passes;
- two `make test` runs at once, in two worktrees, both pass.

### Gate 0

1. Merge `W0-infra`. `make test` is green, and Compose comes up healthy with no
   `.env`.
2. **The user reviews every contract file.** This is the most leveraged review
   in the project: every later agent builds on these files.
3. Write `CLAUDE.md`: commands, map, project rules.
4. Export the sessions, commit, and push.

## 4. Wave 1: walking skeleton

**Goal:** the thinnest real path through all five core features, using the
real components, with no depth yet.

**Acceptance at the gate:** from a clean `docker compose up`, in the browser:

1. write a brief;
2. see a rule and an audience count;
3. watch copy stream in;
4. approve;
5. watch messages reach `sent` at the mock provider;
6. see the dashboard counts update.

### W1-gen-path

- **Owns:**
  - `backend/internal/{llm,segment,content,generation,seed}/**`, except the
    contract files;
  - `backend/cmd/setup/**`;
  - `backend/prompts/**`.
- **Reads:**
  - architecture §5, §7.1–§7.3, §7.6;
  - `generation.Service`, `llm.Client`, the segment and content contracts.
- **Builds the thin version of each:**
  - **mock LLM:** returns one fixed valid rule (the case's sample brief) and
    fixed copy, as raw JSON text chunks, through the injected clock;
  - **segment:** strict decoding; a compiler for the condition types of the
    sample brief (city, event count in the last N days) with reachability;
    `Count`; a minimal `rule_text`;
  - **content:** the code-point length check only;
  - **generation:** a single attempt, no repair;
  - **seed:** a tiny deterministic dataset; `setup` runs the migrations and
    the seed.
- **Tests must include:**
  - the sample brief's rule compiles to SQL with bind parameters only, and
    returns the exact count on the tiny dataset;
  - the mock stream reassembles into valid JSON;
  - the seed is idempotent.

### W1-send-path

- **Owns:**
  - `backend/internal/{delivery,mockprovider}/**`, except the contract files;
  - `backend/cmd/mockprovider/**`.
- **Reads:**
  - architecture §6.2, §8;
  - the `jobs` and `providerapi` contracts, `content.Engine` (rendering; use a
    fake in tests until Gate 1 wires the real one).
- **Builds:**
  - **delivery:** a River send worker, happy path only:
    1. load the message;
    2. POST with `Idempotency-Key` = message ID;
    3. `sent` + `JobCompleteTx`;
    4. a periodic finaliser;
  - **mock provider:** the endpoints, a required `Idempotency-Key` with replay,
    and the admin stats. No faults yet.
- **Tests must include:**
  - a queued message ends `sent`, and the provider records one delivery;
  - a replayed key returns the original response.

### W1-api-path

- **Owns:** `backend/internal/{campaign,progress,httpapi}/**`, except the
  contract files.
- **Reads:**
  - architecture §5, §6.1, §6.6, §9;
  - `docs/api.md`;
  - `campaign.Service`, `generation.Service`.
- **Builds:**
  - **campaign:**
    - create;
    - segment and content generation through `generation.Service`;
    - approve in one transaction: compare-and-set, messages insert, River
      jobs;
  - **progress:** snapshots;
  - **httpapi:** thin handlers for the flow, the content POST-SSE, the progress
    SSE, `/healthz`.
- **Tests must include:**
  - approve inserts one message and one job per reachable recipient (real
    Postgres and River, a scripted `generation.Service`);
  - responses match `contracts/fixtures`.

### W1-web

- **Owns:** `web/src/**`, except the contract files.
- **Reads:**
  - architecture §5, §10;
  - `docs/api.md`, `contracts/fixtures`;
  - rules: frontend.
- **Builds:** a minimal composer and dashboard, built in fixture mode:
  - the brief;
  - a segment card with counts;
  - streaming copy cards;
  - approve;
  - a dashboard with live counts.
- **Tests must include:**
  - SSE parsing gives the same result however the recorded streams are split.

### Gate 1

Every-gate steps, plus:

- the main session wires `cmd/api` and `cmd/worker`;
- check that the agents' transcripts from the worktrees are where
  `sessions.py export` finds them.

**Found at Gate 1 and carried into later cards** (the Wave 2 items are now
written into the cards themselves):

- `W2-segment` (and the content decoder in `W3-content`): strict decoding
  must match JSON field names exactly; `encoding/json` matches them
  case-insensitively, so `"Segment_Name"` is accepted today. Needs a test.
- `W2-seed`: the seed runs only on an empty database and dates events from
  that first run, so the "last N days" audience shrinks on a long-lived
  volume. Date events from the current time on start, or document the reset.
- `W2-llm-segment`: with `ANTHROPIC_API_KEY` set, the api refuses to start
  until the Anthropic client exists.
- `W5-delivery`: a send that fails stays `sending` and its campaign never
  completes (the happy path only, by design in Wave 1).

Fixed at Gate 1 with the user's approval (D17): NULL-safe reachability
fragments, an `internal` generation error kind, and `campaign_id` on provider
requests so the duplicate oracle counts only one message under two keys.

## 5. Wave 2 · F1: brief → validated segment → audience counts

### W2-segment

- **Owns:** `backend/internal/{segment,campaign,httpapi}/**`, except the
  contract files. Its campaign and httpapi work is limited to the segment
  endpoint.
- **Reads:**
  - architecture §6.5, §7.1, §7.2, §10;
  - D8, D12;
  - rules: llm-integration, testing-and-verification.
- **Builds:**
  - strict decoding that rejects unknown fields and matches field names
    exactly (`encoding/json` matches them case-insensitively, so
    `"Segment_Name"` is accepted today; found at Gate 1), plus every semantic
    check of §7.2, each with a specific `FieldError`;
  - the full compiler:
    - every condition type;
    - a whitelisted attribute-to-column map;
    - bind parameters only;
    - `EXISTS` / `NOT EXISTS` / count subqueries;
    - reachability always appended;
    - `statement_timeout`;
  - `Count` for matched, SMS-reachable and email-reachable;
  - `PlaceholderMaxLengths`: the longest real value per placeholder in the
    audience;
  - the full `rule_text` renderer;
  - the structured-output JSON Schema:
    - non-recursive;
    - no `minLength`/`maxLength` or numeric limits;
    - enumerations from the reference data;
    - `additionalProperties: false`;
  - `Engine.OutputSchema()` from the same reference data as `Schema()`
    (the builder schema already exists from Wave 0);
  - the segment endpoint returns counts, assumptions and unsupported items.
- **Tests must include:**
  - every validation rule, positive and negative;
  - a field name in the wrong case is rejected as `unknown_field`;
  - exact counts on a hand-built dataset in real Postgres;
  - `campaign/real_engine_test.go` (approval with the real engine) keeps
    passing;
  - a fuzz test showing that no rule value ever appears in the SQL text;
  - no rule can select a user without consent on that channel;
  - every option `Schema()` offers validates (the Wave 0 contract test
    already pins `Schema()` to `contracts/fixtures/http/segment-schema.json`);
  - the JSON Schema uses only keywords that structured outputs accept.

### W2-llm-segment

- **Owns:**
  - `backend/internal/{llm,generation}/**`, except the contract files;
  - `backend/prompts/segment.*`.
- **Reads:**
  - architecture §7.4–§7.6;
  - D10, D14;
  - rules: llm-integration;
  - the pinned SDK, `github.com/anthropics/anthropic-sdk-go/v2` v2.27.0,
    through `make doc` (for example `MessageNewParams`, `OutputConfigParam`,
    `ThinkingConfigParamUnion`, `StopReason`).
- **Builds:**
  - **the Anthropic client's non-streaming call:**
    - structured output via `output_config.format`;
    - model, effort and timeouts from config;
    - `max_tokens` and `refusal` turned into typed errors before parsing;
    - no assistant prefill;
    - the key never logged;
    - **API facts for `claude-opus-5-5`** (the model ID still comes only from
      `ANTHROPIC_MODEL`):
      - `client.Messages.New` with `MessageNewParams{Model, MaxTokens,
        System, Messages, OutputConfig{Format, Effort}, Thinking}`; the
        format is a JSON schema from `segment.Engine.OutputSchema()`;
      - thinking cannot be disabled on this model (a 400): send adaptive
        thinking, and control depth with `OutputConfig.Effort` from
        `ANTHROPIC_EFFORT`, set explicitly (the model's default is medium);
      - no `temperature`/`top_p`/`top_k`, and no assistant prefill (both 400);
      - check `StopReason` (`refusal`, `max_tokens`) before reading content;
      - `Stream` stays unbuilt until Wave 3 and returns a clear error, so with
        a key set the api starts and segments work, and copy generation fails
        loudly rather than falling back to the mock;
  - **the mock:**
    - a deterministic keyword planner for Turkish and English briefs;
    - scriptable faults: invalid JSON, refusal, `max_tokens`, timeout;
  - **`segment.v1.md`:** the brief goes in `<brief>` tags and is declared to be
    data;
  - **the repair loop:** up to 2 repairs, each with the exact errors;
  - **a record of every attempt** in `llm_generations`.
- **Tests must include:**
  - invalid JSON, then a repair, then valid output;
  - three failures give an error, and nothing invalid is ever returned as
    valid;
  - `refusal` and `max_tokens` are never parsed;
  - every attempt is recorded with its prompt version and model;
  - the Anthropic client against a local server (`httptest` plus the SDK's
    base-URL option) that replays hand-written responses in the API's
    documented format, with no key; the request it receives has the
    configured model and effort, adaptive thinking and the output schema;
  - with `ANTHROPIC_API_KEY` set, `llm.New` returns the Anthropic client
    (today it refuses to start the api; found at Gate 1).

### W2-seed

- **Owns:** `backend/internal/seed/**`, `backend/cmd/setup/**`.
- **Reads:**
  - architecture §4, §6.5, §7.1;
  - D13.
- **Builds:** the full deterministic seed, from a fixed seed and an anchor time
  taken from the clock:
  - about 5,000 users with Turkish names and cities;
  - a mix of consent: GDPR off, channel opt-outs, invalid addresses, and
    shared phones and emails;
  - events of all three types, spread over a year;
  - idempotent re-runs that keep the data's age: on a re-run, events are
    shifted forward by the time since the first run, so the "last N days"
    audience does not shrink on a long-lived volume (found at Gate 1). The
    schema is frozen, so derive the first run's anchor from the seeded data.
- **Tests must include:**
  - the same seed gives the same data (compared by hash);
  - a second run adds nothing;
  - a re-run 48 hours later (fake clock) gives the same audience counts for
    the sample rule;
  - the sample brief's audience is non-empty, and the consent rules exclude
    some users.

### W2-web

- **Owns:** `web/src/**`, except the contract files.
- **Reads:**
  - architecture §10;
  - D11, D13;
  - rules: frontend.
- **Builds the segment card:**
  - the rule as readable chips;
  - counts per channel after consent;
  - excluded counts;
  - assumptions and unsupported warnings;
  - regenerate;
  - loading, error and empty states.
- **Tests must include:**
  - the card renders every fixture case;
  - every state is covered.

### Gate 2

Every-gate steps. Results: all four branches passed `make check` and their
tests; after the merge `make test` was green (Go packages, web 98, e2e 1). A
clean `docker compose up` seeded 5,000 users; five briefs through the API and
one through the UI gave plausible audiences, and the injection brief produced
only allowed fields with its asks listed as unsupported.

Fixed at the gate: the SDK sends the key as `Authorization: Bearer` (the
agent's test expected `X-Api-Key`), and Vue dropped the space before a
condition's time window in the segment chips.

**Carried into later cards:**

- `W3-content`: the content decoder still matches field names
  case-insensitively; give it the same strict decoding as `segment`.
- `W3-llm-content`: `Stream` returns `ErrStreamNotBuilt`; build it on the
  stable Messages endpoint (no server-side refusal fallback, as for segments).
- `W7-eval` / `W7-web-polish`: the keyword mock reads a brief with no
  audience as "purchased at least 0 times in the last 365 days", which is
  correct but reads oddly; and keyword matching has false hits (a product
  name containing a city name). Cover both in eval cases.

## 6. Wave 3 · F2: streamed copy within limits, with placeholders

### W3-content

- **Owns:** `backend/internal/{content,campaign,httpapi}/**`, except the
  contract files. Its campaign and httpapi work is limited to the content
  endpoint.
- **Reads:**
  - architecture §5, §7.3;
  - D9, D11;
  - rules: llm-integration.
- **Builds:**
  - a placeholder parser for `{{name}}` and `{{name|fallback}}`, checked
    against the whitelist;
  - the renderer;
  - worst-case length in code points;
  - SMS encoding and part count;
  - the full validator;
  - the email HTML rendering with escaping;
  - **the content endpoint:**
    - 409 without a valid segment;
    - placeholder lengths from `segment`;
    - stores `content_rule_text`.
- **Tests must include:**
  - every content golden vector;
  - a negative case for every rule;
  - a fuzz test of the renderer: it never panics and escaping always holds;
  - the 409 path;
  - strict decoding: exact field names, duplicate keys, unknown fields
    (found at Gate 2).

### W3-llm-content

- **Owns:**
  - `backend/internal/{llm,generation}/**`, except the contract files;
  - `backend/prompts/content.*`.
- **Reads:**
  - architecture §5, §7.3–§7.6;
  - D11, D13;
  - rules: llm-integration.
- **Builds:**
  - **the Anthropic client's streaming call;**
  - **the mock:** chunked streams, plus faults (a too-long SMS then a fixed
    one, refusal, `max_tokens`, timeout);
  - **the incremental JSON field extractor;**
  - **`content.v1.md`:**
    - the brief goes in `<brief>` tags;
    - the prompt includes our `rule_text`;
    - the copy is in the brief's language;
  - **content generation:**
    1. `content.delta` events;
    2. validation;
    3. on failure, `content.reset` and a repair;
    4. finally `content.done` or `content.error`;
    5. every attempt recorded.
- **Tests must include:**
  - the extractor gives the same result however the input is split, including
    inside escapes and multi-byte characters;
  - a too-long SMS, then a reset, then a fixed one;
  - repairs stop at 2;
  - streamed attempts are recorded.

### W3-web

- **Owns:** `web/src/**`, except the contract files.
- **Reads:**
  - architecture §10;
  - rules: frontend;
  - the content golden vectors.
- **Builds the streaming copy cards:**
  - live counters (160 and 80, worst-case);
  - SMS encoding and parts;
  - reset and repair shown;
  - errors with retry.
- **Tests must include:**
  - the counters equal every content golden vector;
  - stream rendering, including a reset.

### Gate 3

Every-gate steps. All three branches passed wave-check; W3-web and
W3-llm-content passed their tests first time. Fixed at the gate:

- W3-content: a test left its fake generator failing for the last step.
- W3-web's placeholder parser disagreed with the Go one on single braces and
  on the fallback of an unknown placeholder; aligned with tests.
- After the merge, a W3-llm-content test asserted the order of the strict
  decoder's errors rather than the presence of `invalid_json`.
- D20 (approved by the user): `SegmentResponse` carries
  `placeholder_lengths`, so the counters show the real worst case.
- D21: prompt versions freeze once an eval or a real-API run cites them.

`make test` green on main (Go, web 169, e2e 1). A clean compose up: copy
streamed in 23 deltas in the brief's language, the counters showed the worst
case with real lengths (SMS 92/160, template 106), sending completed, no
console errors.

**Carried into later cards:**

- `W4-backend`: `campaign.Deps` needs the content engine for `UpdateContent`
  (a `Deps` change and `cmd/*` wiring at Gate 4).
- `W7-web-polish`: label the counters so a worst case shorter than the
  template does not confuse; show what happens when a stream fails after
  deltas were shown.
- `W7-eval`: the mock copy ignores the offer in the brief.

## 7. Wave 4 · F3: preview, edit, approve

At the start of the wave, the main session freezes the group builder's
component interface: its props and events, in
`web/src/components/segment-builder/contract.ts`. Both web agents can then
work in parallel.

### W4-backend

- **Owns:** `backend/internal/{campaign,httpapi}/**`, except the contract
  files.
- **Reads:**
  - architecture §5, §6.1, §6.5, §9;
  - D3, D11, D12;
  - rules: delivery-reliability.
- **Builds:**
  - `PUT …/segment`, taking a whole rule from the builder;
  - `PUT …/content`, through the same validators, with the version bumped;
  - stale-copy data;
  - `GET …/preview` for sample recipients;
  - `GET /api/segment-schema`;
  - approve hardened: 200 with the same result on a repeat, 409 on a stale
    version, full rollback;
  - the consent PATCH;
  - brief cap and control-character stripping.
- **Tests must include:**
  - 20 concurrent approvals give one audience and one job per message;
  - a stale version gives 409;
  - a failure after the message insert rolls back both the messages and the
    jobs;
  - recipients are normalised and deduplicated;
  - an invalid edit is rejected with field errors.

### W4-web-builder

- **Owns:** `web/src/components/segment-builder/**`, except `contract.ts`.
- **Reads:**
  - architecture §10;
  - D12;
  - rules: frontend;
  - the segment-schema fixture.
- **Builds the group builder:**
  - add and remove groups (up to 3) and conditions (up to 10);
  - set the AND/OR operators;
  - pick fields, operators and values from the schema;
  - mirror the validation for instant feedback;
  - full keyboard use.
- **Tests must include:**
  - it offers exactly the schema fixture;
  - the limits are enforced;
  - validation mirroring.

### W4-web-flow

- **Owns:** `web/src/**`, except the contract files and the builder folder.
- **Reads:**
  - architecture §5, §10;
  - D11;
  - rules: frontend.
- **Builds:**
  - the builder embedded through its contract;
  - copy editing;
  - the stale-copy banner, with regenerate;
  - the preview;
  - approve: disabled while in flight, tied to the version reviewed, 409
    handled.
- **Tests must include:**
  - stale-copy detection;
  - a double click on approve sends one request;
  - the 409 path.

### Gate 4

Every-gate steps. The builder contract (`contract.ts`) was frozen before the
wave. All three branches passed wave-check; W4-backend and W4-web-builder
passed their tests first time. Fixed at the gate: W4-web-flow's view tests
never unmounted, so leftover views refetched the preview (14 requests where
2 were expected). `cmd/api` now passes one content engine to both
generation and campaign. D22 records the edit and approval behaviour.

`make test` green on main (Go, web 260, e2e 1). Clean compose up, through the
API: a segment edit recounted (11 → 18) and flagged the copy stale; invalid
edits returned field errors at the right path; a stale approve got 409; two
simultaneous approves returned the same result. Through the UI: builder
edit, copy edit with live counters, preview of real recipients, one approve
request from a double click, sending completed, no console errors.

**Carried into later cards:**

- `W7-e2e`: the Edit button has no testid (`data-action="edit-segment"`);
  adding `segmentEdit` to `testids.ts` is a contract change for the user.
- `W7-web-polish`: replace `window.confirm`; consider rendering the email
  HTML in a sandboxed frame in the preview.
- The builder mirror hard-codes the note limits (10 notes, 300 characters)
  because the schema does not carry them.

## 8. Wave 5 · F4: queue → provider at ≤100/s, no duplicates, retries

`W5-reliability` writes its suite alongside the other three agents. The suite
must fail against the skeleton, which proves it can catch the bugs it targets,
and pass at the gate.

### W5-delivery

- **Owns:** `backend/internal/delivery/**`, except the contract files;
  `backend/cmd/worker/**`.
- **Reads:**
  - architecture §6.2, §6.3, §6.5;
  - D2, D3, D5–D7;
  - rules: delivery-reliability, testing-and-verification.
- **Builds:**
  - **River setup:**
    - queues `sms` and `email`;
    - `JobTimeout` 30 s;
    - `RescueStuckJobsAfter` 60 s;
    - attempts and deadline from config;
  - **the full send worker** of §6.2;
  - **the outcome classifier:** an error is ambiguous when it came after the
    request was written, detected with `httptrace`;
  - **the `Retry-After` parser:** both formats; negative or past values mean
    now; garbage is ignored; capped at 5 min;
  - **`NextRetry`:** exponential backoff with full jitter, using the injected
    clock and random source. River v0.51.3 has a test time generator
    (`river.Config.Test.Time`); check whether it drives retry and snooze
    scheduling before relying on it, and record the finding in D2;
  - **the rest of §6:**
    - snoozing;
    - conditional updates;
    - last-attempt handling;
    - the deadline;
    - the consent re-check;
    - metrics.
- **Tests must include:**
  - unit tables for the classifier, `Retry-After` and the backoff bounds;
  - with a scripted local provider stand-in:
    - every outcome path;
    - the last attempt ends `failed`, with the ambiguity noted;
    - a rerun of a finished message sends nothing;
    - a snooze uses no attempt and stops at the deadline;
    - consent revoked gives `dropped`.

### W5-ratelimit

- **Owns:** `backend/internal/ratelimit/**`, except `limiter.go`.
- **Reads:**
  - architecture §6.4;
  - D4.
- **Builds:**
  - GCRA via `redis_rate`, burst 1, 95/s by default;
  - `Wait`;
  - the channel pause;
  - `Ready`;
  - failure closed when Valkey is unreachable.
- **Tests must include:**
  - three instances, with many goroutines, never grant more than 100 in any
    one-second window per channel;
  - a pause is shared and expires;
  - Valkey unreachable gives errors.

### W5-mockprovider

- **Owns:** `backend/internal/mockprovider/**`, `backend/cmd/mockprovider/**`.
- **Reads:**
  - architecture §8;
  - D3.
- **Builds the rest of §8:**
  - 422 on the same key with a different payload;
  - seeded faults:
    - latency;
    - 5xx;
    - 429 with `Retry-After` alternating seconds and HTTP date;
    - accept-then-drop, by hijacking the connection;
  - the per-channel ceiling, with `rate_violation`;
  - the remaining admin endpoints.
- **Tests must include:**
  - every fault reproduces from its seed;
  - a drop records the message and closes the connection without a response;
  - concurrent requests with one key give exactly one delivery.

### W5-reliability

- **Owns:** `backend/test/reliability/**` (new).
- **Reads:**
  - `.claude/rules/delivery-reliability.md`;
  - architecture §6, §8.
- **Builds:** the end-to-end suite:
  - real Postgres, Valkey and River;
  - the mock provider, in-process;
  - three worker instances in one test.
- **Tests must include** (each one fails on regression):
  - zero duplicates at the provider under faults;
  - the provider's measured peak one-second rate is at most 100 per channel;
  - accept-then-drop is delivered once;
  - 429 with seconds and with an HTTP date: no request arrives before the
    `Retry-After` moment, and every worker honours the pause;
  - a worker killed mid-send still gives one delivery;
  - consent revoked after enqueue gives `dropped`, and the provider never
    receives the message;
  - attempts used up on an ambiguous error give `failed`, with the note.

### Gate 5

Every-gate steps, plus:

- the suite was red before the merge and is green after it;
- any test that exposes a bug in another package is fixed in that package.

**Gate 5 result.** Before the wave, the main session fixed the limiter's
constructor (`ratelimit.New`) so the worker and the suite could wire it in
parallel. All four branches passed wave-check and their own tests first
time; mutation-checked: burst = rate made the ceiling test fail (189 grants in
a second). The reliability suite failed 7 of 9 tests against the skeleton
and passed after the merge, twice. Fixed at the gate:

- the worker let `net/http` resend dropped requests on its own (D23);
- the suite's consent-while-retrying test waited for a state the rate limit
  never allows (all messages retrying at once).

On a clean stack with two worker containers, 5,384 messages completed under
default and harsh faults with 0 duplicates and a peak of at most 92/s
(D23). UI walk passed.

**Carried into later cards:**

- `W6-backend`: a metric for limiter-down snoozes; `queue_depth`.
- `W7-web-polish`: a message waiting for a token shows as `sending`.

## 9. Wave 6 · F5: live status, metrics, health

### W6-backend

- **Owns:** `backend/internal/{progress,httpapi}/**`, except the contract
  files.
- **Reads:**
  - architecture §6.6, §9.
- **Builds:**
  - the full progress snapshot: per channel and status, throughput over the
    last 5 s, recent errors;
  - the progress SSE: every 500 ms, sent only on change, ending after
    `completed`;
  - `/metrics` with every metric of §6.6;
  - `/readyz` checking Postgres and Valkey;
  - body size limits.
- **Tests must include:**
  - the snapshot figures;
  - change-only emission;
  - the stream ends at `completed`;
  - `/readyz` fails when a dependency is down.

### W6-web

- **Owns:** `web/src/**`, except the contract files.
- **Reads:** architecture §10; rules: frontend.
- **Builds:**
  - the dashboard: per-channel sent, retrying, failed and dropped counts,
    throughput and recent errors, live;
  - the campaign list.
- **Tests must include:**
  - the dashboard against the recorded progress stream;
  - every state is covered.

### Gate 6

Every-gate steps.

**Gate 6 result.** Both branches passed wave-check. W6-backend passed its
tests first time. W6-web had 14 failing dashboard tests with one cause: the
spec read the recorded stream through jsdom's `URL`, which `readFileSync`
refuses; fixed on the branch with Node's `URL`. W6-backend also edited
`generation` (outside its owned paths) to count LLM attempts; accepted (D24).
The main session wired `/metrics` into api and worker, the Valkey check into
the api's `/readyz`, and the queue-depth sampler into the api. `make test`
green.

On a clean stack, a whole-base campaign (5,384 messages) showed
`queue_depth` falling from the api, worker delivery metrics and progress
snapshots with throughput, then completed with 0 duplicates and a peak of
93/91 per second. Stopping Valkey turned `/readyz` to 503; starting it again
restored 200. UI walk passed: dashboard, campaign list, link to a dashboard,
0 console errors.

**Carried into Wave 7:**

- `W7-web-polish`: links use the browser's default blue; a completed
  campaign still shows its last throughput ("1 msg/s"); unknown routes such
  as `/campaigns` render a blank page.

## 10. Wave 7: evals and polish

### W7-eval

- **Owns:** `evals/**`, `backend/cmd/eval/**`, `backend/internal/eval/**`
  (new).
- **Reads:**
  - architecture §7.5, §7.6;
  - D10;
  - rules: llm-integration.
- **Builds:**
  - **At least 20 cases**, covering:
    - basic briefs;
    - variations;
    - ambiguity;
    - unsupported asks;
    - injection, one case per pattern claimed in §7.5.
  - **The grader:**
    - runs the gold rule and the generated rule on the seeded database and
      compares the audiences;
    - checks the content.
  - **The runner,** with the mock or with Anthropic, and a report in
    `evals/reports/`.
  - **`make eval`.** A mock run is part of `make test`.
- **Tests must include:**
  - two equivalent rules written differently score the same;
  - a wrong city scores lower.

### W7-e2e

- **Owns:** `web/e2e/**`, `web/playwright.config.ts`.
- **Reads:**
  - architecture §5, §6, §10;
  - rules: frontend, testing-and-verification.
- **Builds:** one Playwright test of the full flow, on the mock LLM with 2
  workers:
  1. brief;
  2. segment and counts;
  3. streamed copy;
  4. builder edit;
  5. stale-copy banner, then regenerate;
  6. preview;
  7. approve with a double click;
  8. the dashboard reaches `completed`.

  Selectors come only from `testids.ts`, and there are no fixed sleeps.

### W7-adversarial

- **Owns:** `backend/test/adversarial/**` (new).
- **Reads:**
  - architecture §7.2, §7.3, §7.5, §8;
  - rules: llm-integration, delivery-reliability.
- **Builds tests only:**
  - hostile mock output: SQL-like values, unknown fields and placeholders,
    consent fields, nesting, URLs, HTML;
  - injection briefs;
  - Unicode edge cases;
  - `Retry-After` garbage;
  - malformed HTTP bodies;
  - contradictory rules and rules at the limits.
- **Output:** a failing test is a finding. Each one is merged together with
  its fix in the owning package.

### W7-web-polish

- **Owns:** `web/src/**`, except the contract files.
- **Reads:** rules: frontend.
- **Builds:**
  - visual polish;
  - an audit of every async step's loading, error and empty states;
  - accessibility;
  - a responsive layout.
- **Constraints:**
  - `data-testid` values stay unchanged;
  - Vitest stays green.

### Gate 7

Every-gate steps, plus:

- `make eval` runs on the mock and its report is committed;
- each adversarial finding is merged with its fix in the owning package.

**Gate 7 result.** Before the wave, the main session added the
`segment-edit` testid (D25, approved by the user). All four branches passed
wave-check.

- **W7-e2e** passed first time, twice. A mutation check (all three
  double-approve guards removed) made it fail with two approve requests.
- **W7-web-polish** passed its 317 web tests first time; after it merged,
  the e2e test still passed.
- **W7-eval** had one failing test, and it exposed a grader flaw: audiences
  keyed by user ID "lost" a recipient when a wider rule moved a shared
  address to another user. Scores now compare recipient addresses. `make
  eval` could not run (no database with `--no-deps`, no cases in the image,
  report not writable) and was rewired. Mock run: 20 of 27 rules exact,
  5 cases pass, all 6 injection audiences exact, 0 consent violations.
- **W7-adversarial** failed in 13 test groups. Six tests asserted the wrong
  thing and were corrected (Retry-After date resolution, setup, body size,
  an escaped string, error codes). Four findings were fixed in their packages:
  - `segment`: `eq X` with `neq X` was not a contradiction;
  - `content`: internationalised domains with a path were not links;
  - `httpapi`: invalid UTF-8 bodies were accepted;
  - `httpapi`: bodies of any Content-Type were accepted, so another site
    could approve with a form post (D26, approved by the user).

  Duplicate keys and case-variant names in the small bodies stay accepted
  (D26).

`make test` green (adversarial 21 s, reliability 37 s, web 317, e2e 2). On a
clean stack, the UI walk at 1280 and 375 px wide: no horizontal overflow, the
discard dialog (focus on "Keep editing", Escape keeps editing, focus returns
to Edit), "—" for a completed campaign's rate, `/campaigns` redirects,
unknown paths show "Page not found", 0 console errors.

**Carried into Wave 8:**

- a real-API eval run (needs the user's key and approval of the cost), and
  the README's real-API section updated with its evidence;
- the README "Delivery" note that a message waiting for a token shows as
  `sending` (the dashboard now explains it).

## 11. Wave 8: submission (main session and user)

- **Docs:**
  - `README.md`: setup, architecture summary, Known limitations, and real-API
    evidence;
  - `CLAUDE.md`;
  - the `.claude/rules/` files.

  Each must match the code.
- **Real API:** the user runs `make eval` with their own key, and the report
  is committed with the command and its output.
- **A fresh clone,** with only Docker on the host:
  - `docker compose up` with no `.env`;
  - `make test`.
- **Last:**
  1. the final session export;
  2. `.claude/rules/submission-checklist.md`.

**Wave 8 result (2026-12-23).**

- **Real API:** the user had no Anthropic key, only an OpenRouter key, so
  the eval ran on Claude Opus 5.5 through OpenRouter's Anthropic-compatible
  endpoint (D27): 26 of 27, reports in `evals/reports/`.
- **Fresh clone** over HTTPS with no credentials (so the repo is public), no
  `.env`: app images built with `--no-cache`, `docker compose up --wait`
  healthy, the UI and API answered and a segment was generated on the mock;
  `make test` green (Go including adversarial and reliability, web 317, e2e
  2). Docker's base images and shared caches were already on the machine.
- **Secrets:** no key patterns and no `.env` in the git history; the real
  gateway key appears in neither the history, `ai-sessions/` nor the raw
  transcripts (checked by count, never printed).
- **Docs:** README gained setup for Claude, "How it is verified" and "How it
  was built with AI"; README, CLAUDE.md, the architecture and the rules were
  checked against the code.

**Redesign (after Wave 8, 2026-12-24).** The user judged the first UI weak
and brought two ChatGPT mockups (`docs/design/`). The main session rebuilt the
three screens on a token sheet (D28): the home page (brief box over the
campaign list), the review page (details left, preview right, an approval
bar), and the sending page. Each screen was checked in screenshots at 1600 px
and 375 px, with the mock LLM and with a provider failing 30% of requests, and
stopped for the user's review. Two earlier bugs surfaced and were called out:
a timing gap in the consent-while-retrying test (fixed in its own commit), and
the dashboard showing an empty reason for messages held back by a 429 pause.
`make test` green after the last screen.

**Optional bonus wave:** only on the user's go, after Wave 8.

## 12. Risks

| Risk | Mitigation |
|---|---|
| A contract is wrong | The agent stops and reports, so the cost is one paused agent, not code that diverges. The likeliest spots: the `llm.Client` stream shape, the boundary between `generation` and `campaign`, the SSE payloads. |
| Medium effort misses something subtle | Precise cards; required tests named in every card; the user reviews the tests at every gate; adversarial tests in Wave 7. |
| One package is owned by different agents in different waves | Its tests stay in the package, so a later owner breaking an earlier behaviour turns `make test` red. |
| River's behaviour when two concurrent runs of one job report different results is not documented | `W5-delivery` and `W5-reliability` test it first. |
| Agents hand over code that was never run | `make check` catches compile and type errors in the agent's own loop; the gate runs each branch's tests before merging and fixes failures there; cards name the required tests; the contract tests and fixtures catch drift between packages. |
| The subagents' transcripts are not found by the export | Checked at Gate 1. |
