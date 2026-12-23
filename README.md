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

Not tried yet. The Anthropic client is built in a later wave; until then
setting `ANTHROPIC_API_KEY` makes the api refuse to start rather than fall
back to the mock silently.

## Known limitations

Current state, kept up to date as each wave lands:

- **LLM:** the mock returns the same rule and copy whatever the brief says.
  No Anthropic client yet, no repair loop for invalid model output, and no
  eval set.
- **Validation:** copy is checked for length in code points only (no worst-case
  placeholder length, URL allowlist or control characters yet). JSON field
  names are matched case-insensitively, so `"Segment_Name"` is accepted.
- **Delivery:** happy path only. No rate limiter, no retries or provider fault
  handling, no `Retry-After`, no consent re-check at send time. A send that
  fails stays `sending`, and its campaign never completes.
- **Mock provider:** no faults yet. Its duplicate counter also counts the same
  copy sent to one person by two different campaigns.
- **UI:** no editing, preview or group builder yet; copy counters count the
  template, not the worst case with placeholders filled in.
- **Operations:** no `/metrics` endpoint yet; `/readyz` checks Postgres only.
- **Seed:** runs only on an empty database, and its events are dated from that
  first run, so on a long-lived volume the "last 30 days" audience shrinks.
  `docker compose down -v` resets it.
- **No authentication** (D16): anyone who can reach the app can approve a
  campaign.
