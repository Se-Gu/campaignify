# Campaignify: Smart Campaign Composer

A marketer writes a campaign brief. Claude turns it into a segment rule and SMS
and email copy; the backend validates both. The marketer reviews and approves,
and the messages go out through a queue to a mock provider, at most 100 per
second per channel, with no duplicates.

> **Status: walking skeleton (Wave 1 of
> [the implementation plan](docs/implementation-plan.md)).** The whole flow runs
> end to end on the mock LLM, without depth yet. See
> [Known limitations](#known-limitations).

## Run it

Needs only Docker. No `.env` and no API key: without a key the app uses a mock
LLM.

```sh
docker compose up --build -d --wait
```

Open http://localhost:8080 (set `WEB_PORT` to change the port). Settings are
listed in [.env.example](.env.example).

## Test it

```sh
make test   # Go (vet + race), web unit tests, then the Playwright e2e test
```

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

## Real Claude API

Not tried yet. With `ANTHROPIC_API_KEY` set, segment generation uses the
Anthropic client (structured output, stop-reason checks, repair loop), but it
has only been exercised against a local fake server in tests. Copy streaming
is built in Wave 3; until then a keyed run fails the copy step with an error
instead of falling back to the mock.

## Known limitations

Current state, kept up to date as each wave lands:

- **LLM:** the mock segment planner matches keywords (cities, gender, ages,
  events in Turkish and English), so it misreads briefs a model would not
  (a brief that names no audience gets "purchased at least 0 times in the
  last 365 days", which reads oddly). Copy is still a fixed mock. No eval set.
- **Validation:** segment rules are fully validated. Copy is checked for length
  in code points only (no worst-case placeholder length, URL allowlist or
  control characters yet), and its JSON field names are still matched
  case-insensitively.
- **Delivery:** happy path only. No rate limiter, no retries or provider fault
  handling, no `Retry-After`, no consent re-check at send time. A send that
  fails stays `sending`, and its campaign never completes.
- **Mock provider:** no faults yet.
- **UI:** no editing, preview or group builder yet; copy counters count the
  template, not the worst case with placeholders filled in.
- **Operations:** no `/metrics` endpoint yet; `/readyz` checks Postgres only.
- **Seed:** a volume seeded before Wave 2 holds the old 30-user seed; run
  `docker compose down -v` once to get the 5,000-user seed.
- **No authentication** (D16): anyone who can reach the app can approve a
  campaign.
