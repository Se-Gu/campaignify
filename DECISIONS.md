# Decisions

Significant design decisions, with the alternatives and the reasons. The design
itself is [docs/architecture.md](docs/architecture.md).

Each entry has a **Decided by** line. It records whether the user accepted
Claude's recommendation or overrode it. When a decision changes, its entry is
updated.

## D1. Backend in Go

- **Context:** The case allows PHP or Go. The backend needs:
  - a long-running concurrent worker;
  - SSE streams;
  - a mock provider that accepts a message and then drops the connection.
- **Decision:** Go. One module and one image, with separate binaries: `api`,
  `worker`, `mockprovider`, `setup` and `eval`.
- **Alternatives:** PHP with Laravel, which has queues, Redis throttling and
  migrations built in.
- **Why:**
  - The standard library covers the worker, SSE and connection hijacking.
  - `go test -race` gives real concurrency tests.
  - Insider runs Go.
- **Consequences:** More hand-written plumbing than a framework gives.
- **Decided by:** the user, on Claude's recommendation (2026-12-23).

## D2. River as the queue, with `messages` as the source of truth

- **Context:**
  - An async queue sits between approval and sending.
  - Duplicate sends and retry behaviour are graded.
  - The user prefers not to reinvent the wheel.
- **Decision:** [River](https://riverqueue.com/docs), a Go job queue on the same
  Postgres. Each fact lives in one place:
  - `messages` holds *what happened* to each message;
  - River's job (args `{message_id}`) holds *when to try next*.

  Three of River's documented features keep the two consistent:
  - approval inserts the jobs in the same transaction as the messages
    (`InsertManyFastTx`);
  - final outcomes commit together with the job's completion (`JobCompleteTx`);
  - workers are idempotent, because River runs a job at least once and
    possibly twice at the same time after a rescue.
- **Alternatives:**
  - A hand-rolled queue on `messages` (`FOR UPDATE SKIP LOCKED` plus leases).
    This was Claude's first recommendation.
  - RabbitMQ, Kafka or SQS. A dual write between the database and the broker
    would need an outbox anyway.
- **Why:**
  - River brings claiming, retry scheduling, snoozing and stuck-job rescue,
    tested elsewhere.
  - The pattern above answers the concern behind the first recommendation:
    duplicated state between the job and the message.
  - The graded logic stays in our code: outcome classification, `Retry-After`,
    idempotency, consent re-check and the rate limiter.
- **Consequences:**
  - River is pre-1.0, so the version is pinned.
  - Its defaults are overridden: rescue after 60 s instead of 1 h, our attempt
    limit instead of 25, our backoff instead of attempt⁴ seconds.
  - On the last attempt the worker must mark the message `failed` itself.
  - River's unique-job guard expires with completed-job retention (24 h by
    default), so it is not relied on. The `UNIQUE` constraint on `messages` is
    the guarantee.
  - Retry maths is tested as our own functions (`NextRetry` on the injected
    clock and random source). River v0.51.3's test time generator
    (`Config.Test.Time`) was checked in Wave 5: its documentation promises
    only in-process timing maths and stubbed timestamps, not the scheduling
    of retries and snoozes, and its stub lives in an unpinned module. No test
    relies on it. Tests call the worker directly for retry and snooze paths,
    and use a real client with millisecond backoffs where a job must finish.
  - Snoozed and retried jobs come back on River's scheduler tick, not at the
    exact moment, which adds idle time after short pauses (measured at
    Gate 5, below).
  - Open-source River has no rate limit, hence D4.
- **Decided by:** the user. Claude checked River's docs in response to the
  user's question and withdrew its recommendation of a hand-rolled queue.

## D3. At-least-once attempts, one idempotency key per message

- **Context:**
  - Exactly-once delivery over a network is impossible.
  - The case includes a provider that accepts a message and then loses the
    response.
- **Decision:**
  - The message ID is the provider's `Idempotency-Key`, reused on every retry
    and rerun.
  - `UNIQUE (campaign_id, channel, recipient)` is enforced in the database.
  - Every message update is conditional. Final statuses never change.
  - Approval is a compare-and-set on the campaign version.
- **Alternatives:**
  - deduplication in application code only;
  - a new key per attempt.
- **Why:** Constraints and idempotency still hold under parallel workers,
  double approval and job reruns, not only on the happy path.
- **Consequences:**
  - The mock provider must implement idempotency; Insider's public API
    documents none.
  - A real provider without idempotency keys would need a status lookup
    before each retry.
- **Decided by:** proposed by Claude and not contested in review.

## D4. Rate limit with GCRA in Valkey

- **Context:** At most 100 messages per second per channel, across all workers.
- **Decision:**
  - One GCRA key per channel in Valkey (`go-redis` + `redis_rate`).
  - Burst 1, pacing 95/s by default.
  - A channel pause key, set from `Retry-After`.
  - Workers stop sending while Valkey is down.
- **Alternatives:**
  - a Postgres advisory-lock leader per channel: no extra container, but idle
    workers and a split-brain window during handover;
  - a Postgres token bucket: a hot-row lock on every send;
  - a per-worker share of 100/N, which breaks when N changes.
- **Why:**
  - One shared budget, however many workers run.
  - Evenly paced grants.
- **Consequences:**
  - One more container.
  - The limit counts messages, as the case says. Insider counts SMS parts,
    which would be a one-line change.
- **Decided by:** the user, on Claude's recommendation.

## D5. Retry policy

- **Context:** The provider returns 5xx, times out, drops connections, and
  sends 429 with `Retry-After` in seconds or as an HTTP date.
- **Decision:**
  - **Outcomes are classified** as success, retryable (5xx, timeout, connection
    error, 429) or permanent (other 4xx).
  - **Backoff** is exponential with full jitter: base 1 s, cap 60 s, 5 attempts
    and a 1 h deadline by default. It runs as the worker's `NextRetry`.
  - **`Retry-After`** is parsed in both formats. Negative or past values mean
    now, and values are capped at 5 min. It sets a channel pause and snoozes
    the job, which uses no attempt but is bounded by the deadline.
- **Alternatives:** River's default policy: attempt⁴ seconds, 25 attempts.
- **Why:**
  - Bounded.
  - Honours the provider.
  - Testable with an injected clock.
- **Consequences:** A long 429 storm ends in `failed` at the deadline instead
  of retrying forever.
- **Decided by:** proposed by Claude and not contested. Snoozing replaced
  rescheduling when River was chosen (D2).

## D6. An ambiguous final attempt ends in `failed`

- **Context:** Retries can run out after a timeout or a dropped connection,
  when the provider may have accepted the message.
- **Decision:**
  - The status is `failed`.
  - `last_error` records that the provider may have accepted the message.
  - The message is never resent under a new key.
- **Alternatives:** a separate final status, `unknown`. This was Claude's
  recommendation.
- **Why:**
  - One status fewer in the UI, metrics and tests.
  - Closer to Insider's status set (Sent, Delivered, Undelivered, Dropped).
- **Consequences:**
  - `failed` sometimes means "may have been delivered". Only `last_error` tells
    the cases apart.
  - The UI offers no manual resend, which could reach someone twice.
- **Decided by:** the user, overriding Claude's recommendation.

## D7. Consent: audience snapshot at approval, re-checked at send

- **Context:** Never send on a channel the user hasn't opted into, including
  when consent is revoked after approval.
- **Decision:**
  - A user is reachable on a channel when `gdpr_optin`, the channel opt-in and
    a valid address all hold.
  - The audience is snapshotted at approval.
  - Consent is checked again at send time. A revoked user becomes
    `dropped (consent_revoked)`.
  - Consent granted after approval doesn't add anyone.
  - Consent fields are not in the rule schema the model sees.
- **Alternatives:**
  - checking only at approval;
  - re-evaluating the whole audience at send time.
- **Why:**
  - It matches Insider, which checks the latest consent status before sending.
  - The model cannot select users without consent, because that capability
    doesn't exist.
- **Consequences:** A revocation after the provider has accepted the message
  can't be recalled.
- **Decided by:** proposed by Claude and not contested.

## D8. Segment rule: Insider-style condition groups, compiled to parameterised SQL

- **Context:**
  - The brief is untrusted.
  - The rule must never run as SQL.
  - Structured outputs don't allow recursive schemas.
- **Decision:**
  - **Shape:** up to 3 condition groups, AND/OR inside and between them, no
    recursion.
  - **Conditions** are typed: text attribute, number attribute, or event
    count in the last N days.
  - **Enumerations** come from reference data.
  - **Validation and compilation** are ours, in Go. The compiler uses a
    whitelisted column map, binds every value as a parameter, and always
    appends the reachability predicates.
- **Alternatives:**
  - the model writes SQL;
  - a recursive boolean tree;
  - free text.
- **Why:**
  - The output shape is constrained by the API.
  - Every safety property is enforced in code.
  - It matches Insider's segment builder.
- **Consequences:** Briefs that need deeper nesting, or attributes we don't
  have, are reported in `unsupported`, never approximated.
- **Decided by:** proposed by Claude and not contested.

## D9. SMS limit: 160 code points after worst-case rendering

- **Context:**
  - The case says SMS at most 160 characters.
  - Turkish letters force UCS-2, where one real SMS part holds 70.
- **Decision:**
  - Enforce 160 Unicode code points for SMS and 80 for the subject, against
    the worst-case rendered placeholders.
  - Show the GSM-7 or UCS-2 encoding and the part count, without enforcing
    them.
- **Alternatives:** enforce one real part (160 GSM-7, 70 UCS-2).
- **Why:**
  - Exactly the case's rule.
  - Turkish copy rarely fits in 70.
- **Consequences:** A valid Turkish SMS can cost 3 parts. The UI makes that
  visible.
- **Decided by:** the user, on Claude's recommendation.

## D10. Model: Opus 5.5, switch only on eval evidence

- **Decision:** `claude-opus-5-5` by default, set by `ANTHROPIC_MODEL`.
  Replace it with a cheaper model only when the eval shows equal rule and copy
  accuracy.
- **Alternatives:** Sonnet 5.5 from the start, which is faster and half the
  price.
- **Why:** Start from the most capable model, and let measurements justify a
  cheaper one.
- **Consequences:**
  - Slower and pricier generations.
  - Thinking can't be turned off on Opus 5.5, so effort is the speed lever.
- **Decided by:** the user, on Claude's recommendation.

## D11. Copy is generated after the segment

- **Context:** The first proposal generated the segment and the copy in
  parallel, from the brief alone. In review, Claude flagged the weak point:
  the copy could mention audience traits the validated rule doesn't select.
- **Decision:**
  - The copy prompt gets the brief (untrusted) plus `rule_text`, which our code
    renders from the validated rule.
  - The campaign stores the `rule_text` the copy was written for. When the
    segment changes, the UI warns and offers to regenerate, without blocking
    approval.
- **Alternatives:** parallel generation from the brief.
- **Why:**
  - The copy can only claim what the audience really is.
  - It matches the case's flow order: see the segment, then watch the copy.
- **Consequences:**
  - The copy starts streaming only after the segment call returns.
  - Content generation needs a valid segment.
- **Decided by:** the user, on Claude's recommendation. This reversed Claude's
  own first proposal.

## D12. Full segment group builder, driven by the backend's schema

- **Context:**
  - The marketer must be able to edit before approving.
  - The frontend is 20% of the score.
- **Decision:**
  - The marketer can add or remove groups and conditions, set the operators,
    and pick fields, operators and values.
  - The builder takes its options from `GET /api/segment-schema`. That
    endpoint comes from the same definition as the validator and the model's
    output schema.
  - Every save is validated on the server and recounted.
- **Alternatives:**
  - editing values and removing conditions only (Claude's recommendation);
  - regenerating only.
- **Why:**
  - The fullest answer to "edit before approve".
  - One schema definition keeps the UI, the validator and the model aligned.
- **Consequences:** Roughly double the segment UI work and its tests.
- **Decided by:** the user, overriding Claude's recommendation.

## D13. English UI, copy in the brief's language

- **Decision:**
  - The UI and docs are in English.
  - The copy follows the brief's language.
  - The seed data uses Turkish names and cities.
- **Alternatives:**
  - always-Turkish copy (the first proposal);
  - a Turkish UI.
- **Why:**
  - Any reviewer can read the UI.
  - The Unicode and SMS encoding paths are still exercised.
- **Consequences:** The mock LLM and the content checks handle Turkish and
  English briefs.
- **Decided by:** the user, on Claude's recommendation.

## D14. SSE for live updates; an in-process mock LLM

- **Decision:**
  - **SSE:** a POST stream for copy generation, and an EventSource for
    delivery progress.
  - **Mock LLM:** implements the same `llm.Client` interface, emits raw JSON
    text deltas, and is used automatically when `ANTHROPIC_API_KEY` is empty.
- **Alternatives:**
  - for live updates: WebSocket (bidirectional is not needed), or polling
    (copy needs streaming anyway);
  - for the mock: a fake Anthropic HTTP server, which would test the SDK
    rather than our code.
- **Why:**
  - The simplest transport for one-way streams.
  - Every test and the no-key demo exercise the real streaming, validation and
    repair code.
- **Consequences:**
  - nginx must not buffer SSE.
  - The mock proves the wiring, not model quality. The eval with a real key
    does that.
- **Decided by:** proposed by Claude and not contested.

## D15. Containers and dependencies

Each one has a reason:

- **Containers:**
  - `postgres`: source of truth and queue (D2).
  - `valkey`: the shared rate limiter (D4).
  - `mockprovider`: the case requires a mock provider.
  - `web` (nginx): serves the SPA and proxies the API on one origin.
  - `api` and `worker` (×2, so multi-worker behaviour is always exercised).
  - `setup`: one-shot migrations and seed.
- **Go** (Go 1.27.5; every module pinned in `backend/go.mod` before parallel
  work, see `backend/internal/platform/deps.go`):
  - `github.com/jackc/pgx/v5` v5.13.0: the database driver, needed for
    hand-written dynamic SQL.
  - `github.com/riverqueue/river` and `riverdriver/riverpgxv5` v0.51.3: the
    queue (D2), with `rivermigrate` for its tables and `rivertest` for job
    assertions.
  - `github.com/redis/go-redis/v9` v9.24.1 and `github.com/go-redis/redis_rate/v10`
    v10.0.1: the rate limiter (D4). `redis_rate` is small and has been stable
    since 2023; it is built for go-redis v9.
  - `github.com/anthropics/anthropic-sdk-go/v2` v2.27.0: the Claude API.
  - `github.com/prometheus/client_golang` v1.25.0: `/metrics`.
  - `github.com/google/uuid` v1.6.0: typed campaign and message IDs (the
    message ID is the provider idempotency key).
  - `go.yaml.in/yaml/v3` v3.0.6: the eval cases (`evals/cases/*.yaml`),
    which hold multi-line Turkish briefs that are easier to review in YAML
    than in JSON. It is the maintained continuation of `gopkg.in/yaml.v3`,
    which was archived in 2025.
  - Tests use the standard library only (no assertion library).
- **Web:**
  - Vue 3, vue-router, Vite and TypeScript.
  - Vitest for unit tests.
  - Playwright in its official Docker image, so the host needs only Docker.
- **Decided by:** proposed by Claude. River was added with D2. The yaml
  module replaced the archived one when the dependencies were pinned
  (Wave 0).

## D16. No authentication

- **Decision:** a single-tenant demo, with no authentication or authorisation.
- **Why:** It is outside the case's scope, and time goes to the graded core.
- **Consequences:**
  - It goes into README "Known limitations" when the README is written.
  - Production would need authentication, an approver role and an audit trail
    of who approved.
- **Decided by:** proposed by Claude and not contested.

## D17. Contract changes at Gate 1

Three changes to the Wave 0 contracts, found while merging Wave 1.

- **Reachability fragments are NULL-safe** (`segment/rule.go`).
  - **Context:** the valid-address fragments matched a regex directly against
    `phone_number`/`email`, which may be NULL. NULL ~ regex is NULL, so such a
    user fell out of every count bucket instead of counting as
    `invalid_address`. Sending was never affected: NULL is not true.
  - **Decision:** wrap both in `coalesce(…, false)` in the contract, so the
    compiler and the worker's send-time re-check share the fix.
  - **Alternative:** keep the fix in the compiler only. Rejected: the worker
    would have to remember the same trap.
- **`generation` has an `internal` error kind.**
  - **Context:** failing to record an attempt in `llm_generations` was
    reported as `upstream`, so the API said "model unavailable" for our own
    database failure.
  - **Decision:** add `ErrInternal`, mapped to the API's existing `internal`
    code (500). No new HTTP error code.
- **Provider requests carry `campaign_id`; a duplicate is one message under
  two keys** (`providerapi`, `mockprovider`, `delivery`).
  - **Context:** the oracle counted "same recipient and same copy under two
    keys". Two legitimate campaigns with identical copy showed up as 68 and 74
    duplicates on the first walk-through.
  - **Decision:** requests carry `campaign_id`, and a duplicate is the same
    (campaign, channel, recipient) accepted under two keys. The copy is not
    part of the key, so a re-rendered body under a new key is still caught.
  - **Alternatives:** compare copy only within a time window (guesswork); or
    trust our own `messages` table (not an independent oracle).
  - **Consequences:** a real provider would not need the field; it is a test
    aid. One message per (campaign, channel, recipient) is already a database
    constraint, so this key matches what "the same message" means.
- **Decided by:** proposed by Claude at Gate 1; approved by the user.


## D18. The seed keeps its age by shifting events to an anchor

- **Context:** time-window rules ("viewed in the last 7 days") need events
  dated relative to now. A seed written once on a long-lived volume ages, and
  the demo audience shrinks to nothing.
- **Decision:** the seed writes one anchor event (user 1,
  `product_detail_page_view`, product `SEED-ANCHOR`) at the seed time. Each
  later `setup` run inserts nothing and moves every event forward by
  now − anchor, in one transaction, as an exact microsecond interval (no DST
  drift). Data the seed did not write (no anchor) is left alone and logged.
- **Alternatives:** reseed on every start (drops campaigns and messages that
  point at users); store events as offsets and compute dates in queries (the
  segment compiler would need a special case for seed data).
- **Why:** one UPDATE keeps the data's shape and every foreign key, and the
  compiler stays unaware of seeding.
- **Consequences:** birthdays and `created_at` are not shifted, so ages move
  by a year per real year, which is harmless for a demo. A volume seeded by
  the Wave 1 seed has no anchor and needs `docker compose down -v` once. At
  millions of events the UPDATE would be slow; a real system has real events
  and no seed.
- **Decided by:** proposed by the W2-seed agent, checked at Gate 2.

## D19. Agents run on Sonnet 5.5 from Wave 3

- **Context:** Waves 0–2 ran every agent on Opus 5.5 at medium effort.
- **Decision:** from Wave 3 on, every agent and subagent runs on Sonnet 5.5
  at medium effort. The main session (planning, gates, merges, reviews) is
  unchanged. This is about the coding agents only; the product's own model is
  D10 and does not change.
- **Alternatives:** keep Opus 5.5 for agents.
- **Why:** the user's call. The cards are narrow, the contracts are frozen,
  and every branch passes the gate's tests before it merges, so a smaller,
  faster model fits the work.
- **Consequences:** more fixes may land at the gate; the gate's tests and
  review are what catch them. The three Wave 3 agents first spawned on Opus
  were stopped before they had written anything and spawned again.
- **Decided by:** the user.

## D20. Segment responses carry the placeholder lengths

- **Context:** the composer's live counters must show the worst-case length
  (SMS 160, subject 80) with every placeholder filled by its longest real
  value. Those maxima depend on the audience and were only computed inside
  content generation; no response carried them, so the browser could count
  only fallbacks and under-reported. Found by W3-web at Gate 3.
- **Decision:** `SegmentResponse` gains `placeholder_lengths`
  (`{first_name, last_name, city}` in code points over the reachable
  audience), computed by `segment.Engine.PlaceholderMaxLengths` on every
  read, next to the counts. No schema change.
- **Alternatives:** put a `measurement` in the `content.done` event (counters
  stay approximate while streaming and while editing); keep the counters
  approximate and say so (weak on the "live limits" requirement); store the
  lengths with the segment (goes stale when consent changes, needs a
  migration).
- **Why:** exact counters from the moment the segment appears, with one more
  aggregate query per read on an indexed audience query that already runs
  for the counts.
- **Consequences:** every campaign read runs one extra query. At large
  audiences both queries would move to a cache keyed by rule and consent
  version. The backend still enforces the limit; the counters only mirror it.
- **Decided by:** proposed by Claude at Gate 3; approved by the user.

## D21. A prompt version freezes once something cites it

- **Context:** W2 and W3 edited `segment.v1.md` and `content.v1.md` in place,
  so `llm_generations` rows from mock runs say `v1` for two different texts.
- **Decision:** a prompt file may be edited in place until an eval report or
  a real-API run cites its version. From then on any change is a new file
  (`v2`), and the old one stays.
- **Why:** before anything cites it, a version label has no reader to
  mislead; after, results must be traceable to the exact text.
- **Decided by:** proposed by Claude at Gate 3.

## D22. Edits and approval: what a human edit means

- **Context:** Wave 4 added segment and copy edits, and approval re-reads
  the campaign. Three behaviours were open.
- **Decisions:**
  - A copy edit records the current `rule_text` as the one the copy was
    written for, so it clears the stale-copy flag: the marketer has seen the
    new segment and adjusted the copy (architecture §5).
  - Approval re-validates the segment and the copy inside its transaction,
    against the placeholder lengths of the audience at that moment. Consent
    or user data can change between writing and approving; copy that no
    longer fits the 160/80 worst case is refused with `not_ready`.
  - A preview request before copy exists returns 409 `not_ready`.
- **Alternatives:** keep the stale flag until a regeneration (makes the
  marketer regenerate copy they already fixed); trust the validation done at
  edit time (a consent change could push the worst case over the limit after
  review).
- **Consequences:** approval runs one more aggregate query. Duplicate
  approvals are stopped twice over: the compare-and-set on the campaign row
  and the unique constraint on messages (checked at Gate 4 by removing the
  status condition from the compare-and-set: the repeat-approval test
  failed, and the concurrent test still held through the constraint).
- **Decided by:** proposed by the W4-backend agent; checked and accepted by
  Claude at Gate 4.

## D23. Delivery details settled in Wave 5

- **Context:** the Wave 5 worker had to fix several details the architecture
  left open, and the gate found one transport behaviour that broke a rule.
- **Decisions:**
  - **No transparent HTTP resends.** Go's `http.Transport` resends a request
    carrying an `Idempotency-Key` when a reused connection dies before any
    response. That resend skipped the rate limiter and the backoff, and hid
    the ambiguous outcome. The worker clears `GetBody`, so the error reaches
    the classifier and River retries with the same key. Found at Gate 5 by
    the accept-then-drop test (one attempt seen where two were expected).
  - **Order of checks:** pause, then `sending`, then a limiter token, then
    the pause again, then consent and address, then render and POST. Consent
    is checked after the token so a revocation during the wait is honoured.
  - **Drop reasons:** `consent_revoked` (no consent or no user) and
    `address_invalid`.
  - **Ambiguity note:** a message that ends `failed` after an error that came
    after the request was written records "the provider may have accepted
    the message".
  - **Abandoned messages:** a finalise pass fails non-final messages whose
    River job is discarded or cancelled with no live job, so a worker killed
    on the last attempt cannot leave a campaign unfinished.
  - **Limiter down:** the job snoozes 2 s without using an attempt, bounded
    by the deadline (fail closed, never send unpaced).
- **Measured at Gate 5** (two worker containers, 5,384 messages):
  - default faults (2% 5xx, 0.2% 429, 0.5% drops): completed in 90 s, peak
    91/92 per second, 0 rate violations, 0 duplicates;
  - harsh faults (5% 5xx, 2% 429 at 1.5 s, 3% drops): completed in about
    5 minutes, peak 89/88, 0 violations, 0 duplicates.
- **Consequences:** a shared pause per 429 is the safe reading of
  `Retry-After` but costs throughput when 429s are frequent. The next step
  past this would be to pause only for the provider's stated window per
  channel with a cap on overlapping pauses, or to adapt the rate down.
- **Decided by:** proposed by the W5-delivery agent; the transport fix by
  Claude at Gate 5.

## D24. Operations details settled in Wave 6

- **Context:** architecture §6.6 lists the metrics and health checks but not
  which process produces each one, how queue depth is measured, or how large
  a request body may be.
- **Decisions:**
  - **Each process exports what it updates.** api and worker register the
    same metric set; LLM metrics come from the api (the worker never talks to
    the LLM), delivery and rate-limit metrics from the worker.
  - **Queue depth is sampled by the api** from Postgres every 5 s: messages
    still `queued`, `sending` or `retrying` in campaigns that are `sending`.
    A channel with nothing pending is set to 0. Only one sampler runs, so two
    worker replicas do not report the same queue twice.
  - **LLM metrics are counted in `generation`**, once per attempt, so repairs
    show up. The labels stay bounded (kind, outcome, validation code).
  - **Body limit 64 KiB**, rejected before any handler runs, as 400
    `invalid_request`: the frozen API has no 413. The largest legitimate body
    is an edited copy of a few KB.
  - **Recent errors** show each failing message once, in its current state,
    newest change first, at most 10. There is no attempt log to read from.
  - **No metric for limiter-down snoozes:** adding one would change the
    frozen metric list. The snooze is logged and `/readyz` reports Valkey
    down.
- **Alternatives:** count queue depth from the worker's own transitions (no
  polling, but every replica would need to agree on a shared gauge); a 413
  for large bodies (needs a contract change for little gain).
- **Consequences:** the sampler is one aggregate query every 5 s whose cost
  grows with the messages pending in sending campaigns. Past that, keep a
  counter per channel in Valkey, updated on each transition. The recent
  errors panel cannot show the history of one message's retries.
- **Decided by:** the W6-backend agent proposed these; Claude accepted them at
  Gate 6. The `generation` change was outside the card's owned paths and was
  accepted at review because metrics belong where attempts are made.

## D25. A testid for the segment Edit button

- **Context:** the Wave 7 end-to-end test selects elements only through the
  frozen `web/src/testids.ts`. The segment card's Edit button, which opens
  the group builder, had no testid, only `data-action="edit-segment"`.
- **Decision:** add `segmentEdit: 'segment-edit'` to the contract and to the
  button. The change only adds an entry; no existing id changes.
- **Alternatives:** select the button by its role and label in the test. That
  breaks the testids-only rule, and the polish card could reword the button
  while the test is being written.
- **Consequences:** one more id that UI changes must keep.
- **Decided by:** the user, on Claude's recommendation, before Wave 7's e2e
  and polish cards started.

## D26. Request bodies must be JSON; two leniencies kept

- **Context:** the Wave 7 adversarial suite showed the API accepted a body
  labelled `text/plain`, as a form, or with no Content-Type, including on
  `POST /approve`. A page on another site can send those without a CORS
  preflight, so, with no authentication (D16), any site the marketer visits
  could approve a campaign. The suite also showed that the small request
  bodies (create, approve, consent) accept a field name in another case and
  duplicate keys, which is how `encoding/json` behaves.
- **Decisions:**
  - A request with a body must be `Content-Type: application/json`, or it
    gets `400 invalid_request` before any handler runs. Browsers cannot send
    that type cross-site without a preflight, which the same-origin API
    never answers.
  - A body that is not valid UTF-8 is a 400 (JSON is UTF-8 by definition;
    `encoding/json` would turn the bytes into U+FFFD).
  - Case-variant names and duplicate keys stay accepted in the small bodies.
    The rule and copy decoders already reject both.
- **Alternatives:** a CSRF token (needs sessions we do not have); checking
  `Origin` (also good, and the next step with authentication); a token pass
  that rejects duplicate keys and case variants (about 40 lines for bodies
  where neither lets a request do more than a normal one).
- **Consequences:** a client must set the header; ours does. A request with
  an empty body (the generate endpoints) needs no Content-Type, so a
  cross-site page can still start a generation, which costs model calls but
  sends nothing. Authentication and an `Origin` check would close that.
- **Decided by:** the user, on Claude's recommendation, at Gate 7.

## D27. Claude through an Anthropic-compatible gateway (OpenRouter)

- **Context:** the user has no Anthropic API key, only an OpenRouter key.
  OpenRouter serves Claude models and accepts the Anthropic Messages format
  at `https://openrouter.ai/api`, with the key as a Bearer token. The client
  ignored `ANTHROPIC_BASE_URL` on purpose and only sent an API key.
- **Decision:** two optional settings, `ANTHROPIC_BASE_URL` and
  `ANTHROPIC_AUTH_TOKEN` (sent as `Authorization: Bearer`, the alternative to
  `ANTHROPIC_API_KEY`; setting both is a config error). The model name is the
  gateway's (`anthropic/claude-opus-5.5`). Same SDK, same request, same
  validator and repair loop: only the address and the credential change.
- **Alternatives:** the OpenAI-compatible chat API that OpenRouter and other
  vendors offer (a second client with weaker structured-output guarantees);
  a non-Claude model such as DeepSeek (cheaper, but no evidence about Claude,
  which the case asks for).
- **Consequences:** a gateway adds a hop we do not control: it may drop or
  rename request fields. Structured outputs, effort and streaming worked in
  the first real call (segment and copy valid on the first attempt, copy
  streamed in 67 deltas), but our validator stays the guarantee. Reports and
  the README say "via OpenRouter", never "the Anthropic API".
- **Decided by:** the user, on Claude's recommendation.


## D28. Frontend visual system: tokens, Geist and Lucide, no CSS framework

- **Context:** the user judged the first UI weak and brought two mockups made
  with ChatGPT (`docs/design/`). ChatGPT also proposed React, Tailwind and
  Radix to build them.
- **Decision:** stay on Vue 3 with plain CSS. One token sheet
  (`web/src/styles.css`) holds every colour, size and gap; components use
  only tokens. Two runtime dependencies: `@fontsource-variable/geist` (the
  mockups' typeface, self-hosted so the app still needs no network) and
  `@lucide/vue` (icons; `lucide-vue-next` is deprecated in its favour). The
  mockup's orange (#ff4d00) gives white text 3.3:1, below WCAG AA, so the
  action colour is the same hue at 4.6:1 (#d4400a). The home page holds the
  brief box and the list; `/campaigns/new` redirects to it.
- **Alternatives:** React (the case requires Vue, and it would discard the
  tested UI); Tailwind (what it would add here is a token set, which CSS
  custom properties already give with no build step); Radix or its Vue port
  Reka UI (we have one dialog, served by the native `<dialog>`, and no menus);
  pre-styled component kits (their defaults are what the redesign moves away
  from).
- **Consequences:** discipline is by rule and review, not by a framework that
  makes stray values impossible; `.claude/rules/frontend.md` states the rules
  and requires a screenshot comparison per screen. The example briefs on the
  home page are checked against the seed, so a first try reaches people.
- **Decided by:** the user chose the direction and the redesign-first order;
  Claude recommended the stack, and the user accepted it.
