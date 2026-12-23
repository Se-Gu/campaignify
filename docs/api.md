# HTTP API

The API the web app uses. It is served same-origin behind nginx under `/api`.
There is no authentication (D16).

**This file is a contract** (Wave 0, frozen after Gate 0). Three other places
are kept identical to it:

- the wire types, [`backend/internal/httpapi/dto.go`](../backend/internal/httpapi/dto.go)
  and [`events.go`](../backend/internal/httpapi/events.go);
- their TypeScript mirror, [`web/src/api/types.ts`](../web/src/api/types.ts);
- one example of every response, in [`contracts/fixtures/`](../contracts/fixtures).
  A Go test decodes each fixture strictly into its wire type and requires the
  same JSON back.

## Conventions

- JSON bodies, UTF-8, `snake_case` field names. Timestamps are RFC 3339 in
  UTC, such as `2026-12-23T09:00:00Z`.
- IDs:
  - campaigns and messages use UUIDs;
  - users use integers.
- Counting rules:
  - lengths are Unicode **code points**;
  - SMS units are GSM-7 septets or UTF-16 code units (see
    [`content/types.go`](../backend/internal/content/types.go)).
- Every change to a campaign returns the whole campaign. The `version` field
  goes up on every segment or copy change.
- A request body must be sent as `Content-Type: application/json` (charset
  allowed), be valid UTF-8 and be at most 64 KiB; otherwise
  `400 invalid_request` (D24, D26).
- Request bodies are decoded **strictly**. A field the API doesn't define is
  rejected:
  - in a segment rule or copy, with `422 validation_failed`;
  - in any other request body, with `400 invalid_request`.

  The small bodies (create, approve, consent) match field names
  case-insensitively and keep the last of duplicate keys; the rule and copy
  decoders reject both (D26).

## Errors

Every error uses one shape:

```json
{ "error": { "code": "validation_failed", "message": "the segment rule is invalid",
             "fields": [ { "path": "groups[0].conditions[1].in_the_last_days",
                           "code": "out_of_range",
                           "message": "in_the_last_days must be between 1 and 365, got 400" } ] } }
```

| Status | `code` | When |
|---|---|---|
| 400 | `invalid_request` | malformed JSON, a body that is not `application/json`, not UTF-8 or over 64 KiB, bad path or query parameter |
| 404 | `not_found` | unknown campaign or user |
| 409 | `no_valid_segment` | content generation before a valid segment exists |
| 409 | `not_editable` | a change after approval |
| 409 | `not_ready` | approval without a valid segment and valid copy |
| 409 | `version_conflict` | approval of a version that is no longer current |
| 422 | `validation_failed` | invalid rule, copy or brief. `fields` lists every problem |
| 422 | `generation_failed` | model output still invalid after 2 repairs. Carries `fields`, `attempts` and `last_output` (the last output, for the human to fix) |
| 422 | `model_refused` | the model refused (`stop_reason: refusal`) |
| 502 | `model_max_tokens` | the output was cut off (`stop_reason: max_tokens`) |
| 502 | `model_unavailable` | the model API failed after the SDK's retries |
| 504 | `model_timeout` | the generation took longer than `LLM_TIMEOUT` |
| 500 | `internal` | our own failure, including one during generation (such as recording the attempt), and anything else. Details go to the log, never the response |

Every `fields[].code` is defined next to its validator:

- `validation.Code*`: `invalid_json`, `unknown_field`, `wrong_type`,
  `required`, `too_long`;
- `segment.Code*`;
- `content.Code*`.

Examples: `contracts/fixtures/http/error-*.json`.

## Campaigns

### `POST /api/campaigns`

Creates a draft. Body: `{"brief": "..."}`. The server strips control
characters from the brief, then checks that it is not empty and is at most
2,000 code points.

Responses:

- **201:** the campaign ([`campaign-draft.json`](../contracts/fixtures/http/campaign-draft.json)).
- **422:** the brief is invalid (`fields[].path` is `brief`).

### `GET /api/campaigns`

All campaigns, newest first:
[`campaign-list.json`](../contracts/fixtures/http/campaign-list.json).
`segment_name` is `""` before a segment exists.

### `GET /api/campaigns/{id}`

Responses:

- **200:** the campaign ([`campaign-ready.json`](../contracts/fixtures/http/campaign-ready.json)).
- **404:** no such campaign.

`segment.counts` is recomputed on every read, because consent can change.

Campaign fields:

| Field | Meaning |
|---|---|
| `status` | `draft` → `ready` (valid segment and valid copy) → `sending` (approved) → `completed` (every message final) |
| `segment` | `null` until a valid segment exists. Otherwise `{rule, rule_text, counts, placeholder_lengths}`. `rule_text` is written by our code from the rule, never by the model. `placeholder_lengths` maps each placeholder to its longest value among the reachable audience, in code points, so the composer's counters can show the worst case; like `counts`, it is recomputed on every read |
| `segment.counts` | `matched`, then per channel `reachable` (= the messages approval would create), `no_consent`, `invalid_address`, `duplicate_address`. Per channel these four add up to `matched` |
| `content` | `null` until valid copy exists. Otherwise `{sms, email_subject, email_body}`, templates with placeholders |
| `copy_stale` | `true` when the segment changed after the copy was written. The UI warns and offers to regenerate; approval is still allowed |
| `approved_version`, `approved_at`, `completed_at` | `null` until set |

### `POST /api/campaigns/{id}/segment/generate`

No body. Claude turns the brief into a rule (structured output), and our
validator checks it, with up to 2 repair attempts. Our code then renders
`rule_text` and counts the audience.

Responses:

- **200:** the campaign, with `segment` replaced and `version` + 1
  ([`campaign-segment.json`](../contracts/fixtures/http/campaign-segment.json)).
- **422:** `generation_failed`
  ([`error-generation-failed.json`](../contracts/fixtures/http/error-generation-failed.json)),
  or `model_refused`.
- **502 or 504:** a `model_*` error.
- **409:** `not_editable`.

### `PUT /api/campaigns/{id}/segment`

The group builder's whole rule is the body (a `Rule`, see below). It goes
through the same strict decoder and validator as the model's output.
`assumptions` and `unsupported` may be left out (default `[]`).

Responses:

- **200:** the campaign, recounted, with `version` + 1. `copy_stale` turns
  `true` when copy exists
  ([`campaign-stale.json`](../contracts/fixtures/http/campaign-stale.json)).
- **422:** `validation_failed`
  ([`error-validation-segment.json`](../contracts/fixtures/http/error-validation-segment.json)).
- **409:** `not_editable`.

### `POST /api/campaigns/{id}/content/generate` (SSE)

No body. It streams the copy for the current segment. See
[Content generation stream](#content-generation-stream).

Before the stream starts, the server can answer with a JSON error instead:

- **404:** no such campaign;
- **409:** `no_valid_segment`
  ([`error-no-valid-segment.json`](../contracts/fixtures/http/error-no-valid-segment.json))
  or `not_editable`.

### `PUT /api/campaigns/{id}/content`

Edited copy is the body (`{sms, email_subject, email_body}`). It goes through
the same validator as the model's output, with worst-case lengths for the
current audience.

Responses:

- **200:** the campaign, with `version` + 1.
- **422:** `validation_failed`
  ([`error-validation-content.json`](../contracts/fixtures/http/error-validation-content.json)).
- **409:** `no_valid_segment` or `not_editable`.

### `GET /api/campaigns/{id}/preview?n=3`

Renders the copy for up to `n` (1–10, default 3) real recipients in the
segment, in user ID order. A sample's `sms` or `email` is `null` when that
user isn't reachable on the channel. `measurement` gives the worst-case
lengths and SMS encoding for the whole audience: the same numbers as the
live counters.

Responses:

- **200:** [`preview.json`](../contracts/fixtures/http/preview.json).
- **409:** `no_valid_segment`, or no copy yet.

### `POST /api/campaigns/{id}/approve`

Body: `{"version": 3}`, the version the marketer reviewed. It runs in one
transaction:

1. `ready` becomes `sending` if the version matches;
2. the audience is snapshotted into `messages`;
3. one River job is inserted per message.

Responses:

- **200:**
  [`approve.json`](../contracts/fixtures/http/approve.json).
  `messages` counts what was enqueued per channel. A repeat of the same
  approval returns **the same body**, so a double-click is safe.
- **409:** `version_conflict` (the campaign changed since review;
  [`error-version-conflict.json`](../contracts/fixtures/http/error-version-conflict.json))
  or `not_ready`.

### `GET /api/campaigns/{id}/progress` (SSE)

The live delivery dashboard. See [Progress stream](#progress-stream).

## Segment schema

### `GET /api/segment-schema`

What the group builder may offer: limits, logic operators, condition types,
attributes (with the allowed values or bounds), events and operators, each
with a label. It is generated from the same reference data as the validator
and the model's output schema
([`segment/refdata.go`](../backend/internal/segment/refdata.go)), so the
builder can only offer what the server accepts.

Response: [`segment-schema.json`](../contracts/fixtures/http/segment-schema.json).

### The rule

```json
{
  "segment_name": "İstanbul sepeti terk edenler",
  "groups_operator": "and",
  "groups": [
    { "operator": "and",
      "conditions": [
        { "type": "attribute_text", "attribute": "city", "operator": "is", "values": ["İstanbul"] },
        { "type": "event", "event": "item_added_to_cart", "count_operator": "gte", "count": 1, "in_the_last_days": 30 },
        { "type": "event", "event": "purchase", "count_operator": "eq", "count": 0, "in_the_last_days": 30 } ] } ],
  "assumptions": ["…"],
  "unsupported": []
}
```

- `groups`: 1–3 groups, each with 1–10 conditions. `groups_operator` joins
  the groups and each group's `operator` joins its conditions.
- Conditions, by `type`:
  - `attribute_text`: `attribute` (city, country, language, gender),
    `operator` `is` or `is_not` (is one of / is none of), `values` (1–20
    distinct, from the schema).
  - `attribute_number`: `attribute` (age), `operator` (`eq`, `neq`, `gt`,
    `gte`, `lt`, `lte`), `value`.
  - `event`: `event`, `count_operator`, `count` (0–1000),
    `in_the_last_days` (1–365, a rolling window).
- A condition may hold only the fields of its type.
- Consent is not part of the rule. The server adds it to every audience query.

## Users

### `PATCH /api/users/{id}/consent`

For the consent-revocation scenario. Body: any of `gdpr_optin`, `sms_optin`,
`email_optin` (booleans); absent fields keep their value.

Responses:

- **200:** [`consent.json`](../contracts/fixtures/http/consent.json).
- **404:** no such user.

A message already queued to a user who lost consent ends as `dropped`
(`consent_revoked`) when the worker re-checks at send time.

## Operations

- **`GET /healthz`** (on the api, the worker and the mock provider): 200 while
  the process is up.
- **`GET /readyz`**: 200 when Postgres and Valkey respond within 2 s, else 503
  with `{"status":"unavailable","failed":["valkey"]}`.
- **`GET /metrics`**: Prometheus text format. The metrics are listed in
  architecture §6.6 and defined in
  [`platform/metrics.go`](../backend/internal/platform/metrics.go).

## Server-sent events

Each event is written as:

```
event: <name>
data: <one line of JSON>

```

Streams also send `: keepalive` comment lines every 15 s. The model can
think for a while before its first token, and proxies close idle
connections.

### Content generation stream

`POST /api/campaigns/{id}/content/generate` answers `200 text/event-stream`.
Because it is a POST, the browser reads it with `fetch` and a stream parser,
not `EventSource`. The events:

| Event | Data | Meaning |
|---|---|---|
| `content.delta` | `{attempt, field, text}` | append `text` to `field` (`sms`, `email_subject`, `email_body`) |
| `content.reset` | `{attempt, errors}` | discard everything streamed so far: the previous attempt failed validation for `errors`. Attempt `attempt`, a repair, starts now |
| `content.done` | `{campaign}` | the validated copy is saved. `campaign` is the whole campaign, with `version` + 1 |
| `content.error` | an error body | no valid copy. Same shape as an HTTP error body: `generation_failed` (with `fields`, `attempts` and `last_output` to edit), `model_refused`, `model_max_tokens`, `model_timeout`, `model_unavailable`, `internal` |

The stream has zero or more `content.delta` and `content.reset` events, then
exactly one `content.done` or `content.error`, then the response ends. When
the client disconnects, the generation is cancelled and nothing is saved.

Examples:

- [`content-generate.sse`](../contracts/fixtures/sse/content-generate.sse): an
  SMS that is too long, then a reset, then a valid repair;
- [`content-generate-error.sse`](../contracts/fixtures/sse/content-generate-error.sse):
  three invalid attempts.

### Progress stream

`GET /api/campaigns/{id}/progress` is opened with `EventSource`. The events:

| Event | Data |
|---|---|
| `progress` | `{campaign_id, status, channels[], recent_errors[], at}` |
| `progress.end` | `{}` |

How it is sent:

- The first `progress` snapshot is sent at once. After that, the server
  checks every 500 ms and sends a snapshot when it changed.
- `channels` lists `sms`, then `email`. Each holds `total`, `queued`,
  `sending`, `retrying`, `sent`, `failed`, `dropped` and `sent_last_5s` (the
  throughput). The statuses add up to `total`.
- `recent_errors` are retrying, failed or dropped messages, newest first, at
  most 10. Recipient addresses are never included.
- After the snapshot whose `status` is `completed`, the server sends
  `progress.end` and closes the stream. **The client must close its
  `EventSource` on `progress.end`**, or the browser reconnects.

Example: [`progress.sse`](../contracts/fixtures/sse/progress.sse).

## Fixture mode (web development without a backend)

`npm run dev:fixtures` serves the API from
[`contracts/fixtures/routes.json`](../contracts/fixtures/routes.json):

- each route maps a method and path to one JSON file or one SSE stream;
- `:id` matches one path segment;
- the first matching route wins.

Each route serves its happy-path example. Error fixtures are for tests.
