# Testing and verification (15% of the score, and the evidence behind every other claim)

"Show how you verified it instead of assuming it works."

## Requirements

- `make test` runs and passes on a clean machine with only Docker installed. The
  host needs no Go, Node, PHP, Python or Playwright, and no API key.
- Core flows and critical scenarios are tested, including every item in
  `delivery-reliability.md`, with both positive and negative cases.
- Everything is testable with mock services and no API key.
- The frontend-to-backend flow is tested as a whole.
- Following the README installs the app with no extra steps.

## Rules

- Tests run against real Postgres and other real infrastructure in containers,
  not against mocks of our own storage.
- A concurrency test really runs concurrently (several workers or goroutines). It
  asserts the property where it matters: what the provider actually received,
  not only our own database rows.
- Tests are deterministic: the mock provider has a seed and the clock is
  injectable. Fixed sleeps are not a substitute for synchronisation.
- Before saying "done", run the relevant tests and report the real outcome.
- At each milestone, run `docker compose up` from a clean state and walk the UI
  flow.
- The user reviews tests that AI wrote. An AI-only review is not verification.
- If a test is skipped or failing, say so in the session. If we ship it that way,
  it also goes in README "Known limitations".
