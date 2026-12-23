# Scope and priorities

The case rewards a solid core flow, not breadth. Extra features score nothing
while a core requirement is missing. A gap we state costs nothing; a gap we hide
counts against us.

## Core (must work end to end before anything else)

1. Brief -> segment rule from Claude (structured JSON) -> validated by the backend
   -> audience size shown.
2. SMS and email content streamed to the screen, within channel limits, with
   placeholders such as `{{first_name}}`.
3. The marketer previews, edits and approves.
4. Async queue -> mock provider. At most 100 msg/s per channel, no duplicate
   sends, retries.
5. Live send status, plus metrics and health endpoints.
6. `docker compose up` works with no `.env` (mock LLM when there is no key).
   `make test` passes with only Docker on the host and no key.
7. README.md, DECISIONS.md, CLAUDE.md, ai-sessions/.

## Order of work

1. A walking skeleton through the whole flow.
2. Harden reliability.
3. Evals and polish.
4. Bonus, only if time is left.

Finish one feature end to end (backend, frontend, test, docs) before starting
the next one.

## Bonus (optional; skipping it costs nothing)

Scheduled sending, A/B variants, content in the user's language, a CI pipeline.

## Rules

- Before building anything outside the core list, check it against this file
  and ask the user.
- When an item is deliberately skipped or left unfinished, add it to README
  "Known limitations" in the same commit. Never delete that section; keep it
  current.
