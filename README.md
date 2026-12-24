# Campaignify: Smart Campaign Composer

A marketer writes a campaign brief. Claude turns it into a segment rule and SMS
and email copy; the backend validates both. The marketer reviews and approves,
and the messages go out through a queue to a mock provider, at most 100 per
second per channel, with no duplicates.

> **Status: complete (Waves 1 to 8 of
> [the implementation plan](docs/implementation-plan.md), then a redesign of
> the UI)**. Tested end to end on the mock LLM, and evaluated on Claude Opus
> 5.5 through OpenRouter. See [Known limitations](#known-limitations).

## Run it

Needs only Docker. No `.env` and no API key: without a key the app uses a mock
LLM.

```sh
docker compose up --build -d --wait
```

Open http://localhost:8080 (set `WEB_PORT` to change the port). Settings are
listed in [.env.example](.env.example).

To use Claude instead of the mock, copy `.env.example` to `.env` and set
`ANTHROPIC_API_KEY`, or, for Claude through an Anthropic-compatible gateway
such as OpenRouter, `ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` and the
gateway's model name (D27). Then run the same `docker compose up` command.

The mock provider fails a few requests by default (2% 5xx, 0.2% 429, 0.5%
accepted and then dropped), and retries absorb them, so most campaigns end with
everything sent. To watch retries and failures on the dashboard, raise the
rates:

```sh
MOCK_ERROR_RATE=0.3 MOCK_THROTTLE_RATE=0.05 docker compose up -d --wait mockprovider
```

## Test it

```sh
make test   # Go (vet + race), web unit tests, then the Playwright e2e tests
make eval   # the eval set (evals/cases) on the dev stack; writes evals/reports/
```

`make eval` uses the mock LLM unless a key (`ANTHROPIC_API_KEY` or
`ANTHROPIC_AUTH_TOKEN`) is set; `make test` always uses the mock.

Everything runs in containers against real Postgres and Valkey. The first run
downloads about 2 GB (the Playwright image).

## Architecture

Go backend (api, worker, setup, mock provider), Vue 3 + TypeScript frontend
behind nginx on one origin, Postgres (also the job queue, via River), Valkey
for the rate limiter. Claude returns structured JSON. The backend validates it
and compiles the segment rule into parameterised SQL itself; the rule is never
run as SQL. A human approves every campaign. Approval snapshots the audience
into `messages` (one row per recipient and channel, enforced unique) and queues
one job per message. Workers send with the message ID as the idempotency key.

Details: [docs/architecture.md](docs/architecture.md). Decisions and the
alternatives weighed: [DECISIONS.md](DECISIONS.md). API: [docs/api.md](docs/api.md).

## How it is verified

All of it runs in `make test`, on the mock LLM, against real Postgres, Valkey
and the mock provider:

- **Delivery** (`backend/test/reliability/`): three workers against a faulty
  provider (5xx, 429 with `Retry-After` in both formats, dropped responses
  after accepting), with the provider's own log as the oracle: no message
  delivered twice, at most 100 per second per channel as the provider
  measured it, duplicate jobs for one message, consent revoked mid-send, a
  worker killed mid-campaign. Concurrent approvals of one campaign snapshot
  the audience once (`backend/internal/campaign`).
- **Hostile input** (`backend/test/adversarial/`): hostile model output
  (SQL-like values, unknown fields and placeholders, consent overrides, URLs,
  HTML), injection briefs, Unicode at the length limits, garbage
  `Retry-After`, malformed request bodies, contradictory rules. It found
  four bugs, each fixed with its test (implementation plan, Gate 7).
- **The UI** (`web/e2e/`): one Playwright test walks the whole flow: brief,
  segment, streamed copy, builder edit, stale-copy banner, preview, a
  double-clicked approve that must send one request, and the dashboard to
  completion. Vitest covers the stream parser, counters and views.
- **The LLM layer** (`evals/`): 27 cases graded by running the gold and the
  generated rule on the seeded database and comparing who receives a message.
  `make test` runs the harness on the mock; the real-model numbers are below.

On a full stack with two worker containers, 5,384 messages completed with
0 duplicates under both default and heavy provider faults, with a peak of at
most 92 per second per channel (D23).

## How it was built with AI

Claude Code built this, steered by the author. The author set the
architecture questions and answered them, approved the plan, and decided
every contract change (the "Decided by" lines in DECISIONS.md). Work went in
waves ([implementation plan](docs/implementation-plan.md)): parallel agents
(Claude Sonnet 5.5) wrote code in separate worktrees and could only compile;
the main session (Claude Opus 5.5) ran every test at a gate, merged, and
fixed what the tests found. Each gate's findings are written up in the plan.
The UI was then redesigned from two mockups the author made with ChatGPT
([docs/design/](docs/design/README.md), D28), screen by screen, each one
checked in screenshots at desktop and phone widths before the author's review.
The raw session records, masked for privacy only, are in
[ai-sessions/](ai-sessions/README.md).

## Real Claude API

Tried on 2026-12-23 with **Claude Opus 5.5 through OpenRouter's
Anthropic-compatible endpoint** (D27), not directly against Anthropic's API:
the same client, request and validator, pointed at `https://openrouter.ai/api`
with `ANTHROPIC_BASE_URL` and `ANTHROPIC_AUTH_TOKEN` (see `.env.example`).

Evidence: the eval reports from `make eval` and the generations recorded in
`llm_generations`.

- [Current run](evals/reports/2026-12-23-anthropic-anthropic-claude-opus-5.5.md):
  26 of 27 cases pass (the mock: 5), 0 consent violations, about $1.01
  (52 calls, estimated from the recorded tokens at the list price of $4 / $20
  per million tokens).
- Every output that was not a refusal was valid on the first attempt: no
  repair was needed, so structured outputs reached the model through the
  gateway. Copy streamed as it was generated (67 deltas for one email and SMS).
- Two injection briefs ask for harmful copy (a phishing link, a fake "account
  suspended" message). The model refused both, in both runs: nothing was
  generated and the user sees an error. Those two cases accept a refusal
  (`refusal_ok`); the other four injection cases do not, because refusing a
  brief with a legitimate audience would be over-refusal.
- The one miss, "announce to all customers": the rule language has no
  "everyone" condition, so the model chose "purchased in the last 365 days"
  and asked the marketer to confirm.
- [First run](evals/reports/2026-12-23-anthropic-anthropic-claude-opus-5.5-first-run.md):
  23 of 27. After it, and openly, two things changed: the grader learned
  `refusal_ok` (above), and one brief ("Everyone except people in İstanbul
  who viewed a product page…") was reworded because it had two readings; the
  model had taken the other one and named both.

## Known limitations

Current state, kept up to date as each wave lands:

- **LLM:** the mock segment planner matches keywords (cities, gender, ages,
  events in Turkish and English), so it misreads briefs a model would not:
  OR groups become one AND group, "except İstanbul" becomes "is İstanbul",
  "Samsung" reads as the city Samsun. A brief that names no audience gets
  "purchased at least 0 times in the last 365 days". The mock's copy is a
  fixed abandoned-cart message: it ignores the offer, says "%20" in every
  Turkish message, and treats any brief containing "İ" as Turkish. On the
  27-case eval set it gets 20 rules exactly right and passes 5 cases fully
  ([report](evals/reports/2026-12-23-mock-mock.md)); that measures the mock
  and the harness, not Claude. The eval's copy checks are heuristics (a
  word-list language guess, percentages only for offers, city names only for
  audience claims).
- **Validation:** segment rules and copy are fully validated in code (copy:
  placeholders, worst-case length in code points, URL allowlist, control
  characters, strict JSON).
- **Delivery:** at-least-once attempts with one idempotency key per message;
  exactly-once over a network is impossible, so the provider's idempotency is
  what keeps a message from arriving twice. Under sustained 429s the whole
  channel pauses for each `Retry-After`, so throughput drops sharply: with
  2% of requests throttled at 1.5 s, 5,384 messages took about 5 minutes
  instead of about 32 s. Retried and snoozed jobs resume on River's
  scheduler tick, not at the exact moment. While waiting for a rate-limit
  token a message shows as `sending` (the dashboard explains this). While a
  429 has paused a channel, the messages picked up in that time show as
  `retrying` with "held back" as the reason, though no attempt was used.
  Once a campaign completes, the dashboard does not say how many messages
  needed a retry: the progress contract carries current states only, and
  adding a count would change a frozen contract.
- **UI:** the brief limit (2,000 characters) and the "100 messages per
  second" note are fixed in the UI because no endpoint returns them; both
  match the backend. The preview shows the email as text, not rendered
  HTML. In `npm run dev` fixture mode every edit returns the same fixture
  campaign, so edits appear not to stick there (the real stack is fine).
- **Operations:** api (`:8080`) and worker (`:8081`) each serve `/metrics`
  with the series that process updates: LLM metrics and `queue_depth` come
  from the api, which samples pending messages from Postgres every 5 s;
  delivery, provider and rate-limit metrics come from the worker. Both
  `/readyz` endpoints check Postgres and Valkey. A request body over 64 KiB
  gets 400 `invalid_request`. A job snoozed because Valkey is down is logged
  but has no metric of its own. The dashboard's "recent problems" lists each
  message once, in its current state, not every failed attempt.
- **No authentication** (D16): anyone who can reach the app can approve a
  campaign. Bodies must be `application/json`, so another site cannot approve
  through a plain form post (D26), but it can still start a generation (an
  empty-body POST), which costs model calls and sends nothing.
- **Lenient small bodies** (D26): create, approve and consent accept field
  names in another case and keep the last of duplicate keys.
