# Campaignify (Smart Campaign Composer)

Brief → Claude-generated segment rule and SMS/email copy → human approval →
rate-limited, idempotent delivery to a mock provider. Design:
[docs/architecture.md](docs/architecture.md). Why: [DECISIONS.md](DECISIONS.md).
Work order: [docs/implementation-plan.md](docs/implementation-plan.md).

## Commands (host needs only Docker)

```sh
docker compose up --build -d --wait   # app on http://localhost:8080 (WEB_PORT); no .env needed, mock LLM
make test                             # Go vet + race, web unit, e2e; exit code is the result
make test-go PKG=./internal/content/...
make test-web                         # typecheck + vitest
make e2e                              # Playwright smoke + full flow; first run pulls a ~2 GB image
make eval                             # eval set on the dev stack (mock unless a key is set, D27)
make check                            # offline gofmt + compile + type-check, no tests (seconds)
make doc Q='github.com/anthropics/anthropic-sdk-go/v2 OutputConfigParam'  # offline Go docs
```

Each checkout gets its own test project, so two worktrees can run `make test`
at once. Never run npm on the host; it runs only in containers.

## Where things live

- `backend/cmd/{api,worker,mockprovider,setup,eval}`: one binary each.
- `backend/internal/`: `platform` (config, clock, logs, metrics, health),
  `store` (pgx, migrations, transactions), `testenv` (per-test database and
  Valkey prefix), domain packages (`segment`, `content`, `llm`, `generation`,
  `campaign`, `delivery`, `ratelimit`, `progress`, `mockprovider`), and the
  HTTP layer `httpapi`.
- `backend/test/reliability/`: end-to-end delivery suite (three workers,
  faults, provider as the oracle); `make test-go PKG=./test/reliability/...`.
- `backend/test/adversarial/`: hostile inputs at every trust boundary.
- `evals/cases/` (eval set), `evals/reports/` (committed run reports).
- `docs/design/`: mockups for the frontend redesign, and where the app departs from them.
- `scripts/`: `wave-check.sh` (a branch touched only its owned paths),
  `sessions/sessions.py` (masked export of session records),
  `claude-isolated.sh`.
- `contracts/fixtures/`: frozen HTTP/SSE examples and content golden vectors.
  `docs/api.md` describes them; `web/src/api/types.ts` mirrors the DTOs.
- `web/`: Vue 3 + TypeScript; `web/vite-plugins/fixtures.ts` serves the API
  from fixtures in dev.

## Rules the code does not make obvious

- The segment rule is never SQL. Only `segment` compiles it into parameterised SQL.
- Final message statuses (`sent`, `failed`, `dropped`) are immutable; a DB
  trigger enforces it. Every state change is a conditional update.
- The worker never talks to the LLM, and the LLM layer never touches SQL.
- A change to a frozen contract needs the user's approval and a DECISIONS.md entry.
- Parallel agents only write code and run only `make check` and `make doc`:
  no tests, no downloads. The main session runs tests at the gate (implementation plan §2).
- Project rules: `.claude/rules/`. Isolation of session records is a red line
  (`.claude/rules/ai-collaboration.md`).
