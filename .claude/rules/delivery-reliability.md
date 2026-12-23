# Delivery reliability (backend reliability: 20% of the score)

The happy path is not enough. The system must behave in a controlled,
predictable way when things fail.

## Requirements

- **Consent:** never send to a user on a channel they have not opted into. Decide
  and document what happens when consent is revoked after approval.
- **No duplicates:** the same message never reaches the same person twice. This
  holds when the same approval arrives twice and when several workers run.
- **Rate limit:** at most 100 messages per second per channel, and this holds
  across multiple workers.
- **Queue:** an async queue sits between approval and sending.
- **Provider faults:** the mock provider sometimes returns errors, delays and
  429s. Every 429 carries a `Retry-After` header, in seconds or as an HTTP date,
  and the retry strategy honours it.
- **Lost response:** the design covers the provider accepting a message and the
  connection dropping before the response arrives.
- **Observability:** live send status, a metrics endpoint and a health-check
  endpoint.

## Rules

- Exactly-once delivery over a network is impossible. We build at-least-once
  attempts plus idempotency: one stable key per message, reused on every retry.
  The docs say this plainly.
- The database enforces uniqueness through constraints, not only application
  checks.
- State transitions are conditional updates (compare-and-set). Concurrent
  requests or workers cannot both win.
- Classify every provider outcome:
  - success;
  - retryable: 5xx, timeout, connection error, 429;
  - permanent: other 4xx.

  An unknown outcome is retried with the same idempotency key, never a new one.
- Retries have a bounded attempt count and use exponential backoff with jitter.
  `Retry-After` overrides the backoff. Parse both formats. Handle invalid,
  negative and past values safely, and cap absurd ones.
- Check consent again at send time, not only when the audience is selected.
- Every requirement above has an automated test that fails on regression.
  Cover:
  - multiple workers;
  - double approval;
  - both `Retry-After` formats;
  - drop after accept;
  - consent revocation;
  - the rate ceiling as measured at the provider.
- Code that computes delays takes an injectable clock.
