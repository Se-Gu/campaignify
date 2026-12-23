// The HTTP client. Same-origin: every path is relative to /api on the page's
// own host (nginx in production, the Vite fixture middleware in development),
// so there is no CORS setup and nothing secret in the bundle.

import {
  SSE_EVENTS,
  type ApproveResponse,
  type CampaignListResponse,
  type CampaignResponse,
  type ContentDeltaEvent,
  type ContentDoneEvent,
  type ContentErrorEvent,
  type ContentResetEvent,
  type Content,
  type ErrorBody,
  type ErrorResponse,
  type PreviewResponse,
  type Rule,
  type SegmentSchema,
} from './types.ts'
import { readSseStream } from './sse.ts'

const BASE = '/api'

/** A failed request. status is 0 when no HTTP response arrived. */
export class ApiError extends Error {
  readonly status: number
  readonly body: ErrorBody

  constructor(status: number, body: ErrorBody) {
    super(body.message)
    this.name = 'ApiError'
    this.status = status
    this.body = body
  }
}

export function isAbortError(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError'
}

/** Turns anything thrown by a request into an ErrorBody the UI can show. */
export function toErrorBody(err: unknown): ErrorBody {
  if (err instanceof ApiError) return err.body
  return { code: 'internal', message: 'Something went wrong. Please try again.' }
}

function isErrorResponse(v: unknown): v is ErrorResponse {
  if (typeof v !== 'object' || v === null) return false
  const e = (v as { error?: unknown }).error
  return (
    typeof e === 'object' &&
    e !== null &&
    typeof (e as { code?: unknown }).code === 'string' &&
    typeof (e as { message?: unknown }).message === 'string'
  )
}

async function errorFromResponse(res: Response): Promise<ApiError> {
  let parsed: unknown
  try {
    parsed = await res.json()
  } catch {
    parsed = undefined
  }
  if (isErrorResponse(parsed)) return new ApiError(res.status, parsed.error)
  return new ApiError(res.status, {
    code: 'internal',
    message: `The server answered ${res.status} ${res.statusText}`.trim(),
  })
}

async function send(path: string, init: RequestInit = {}): Promise<Response> {
  let res: Response
  try {
    res = await fetch(BASE + path, init)
  } catch (err) {
    if (isAbortError(err)) throw err
    throw new ApiError(0, {
      code: 'internal',
      message: 'Could not reach the server. Check your connection and try again.',
    })
  }
  if (!res.ok) throw await errorFromResponse(res)
  return res
}

async function requestJson<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  headers.set('Accept', 'application/json')
  if (init.body !== undefined) headers.set('Content-Type', 'application/json')
  const res = await send(path, { ...init, headers })
  return (await res.json()) as T
}

const campaignPath = (id: string) => `/campaigns/${encodeURIComponent(id)}`

export function listCampaigns(signal?: AbortSignal): Promise<CampaignListResponse> {
  return requestJson('/campaigns', { signal })
}

export function getCampaign(id: string, signal?: AbortSignal): Promise<CampaignResponse> {
  return requestJson(campaignPath(id), { signal })
}

export function createCampaign(brief: string): Promise<CampaignResponse> {
  return requestJson('/campaigns', { method: 'POST', body: JSON.stringify({ brief }) })
}

export function generateSegment(id: string): Promise<CampaignResponse> {
  return requestJson(`${campaignPath(id)}/segment/generate`, { method: 'POST' })
}

/** What a segment rule may contain, with a label for every name (docs/api.md, Segment schema). */
export function getSegmentSchema(signal?: AbortSignal): Promise<SegmentSchema> {
  return requestJson('/segment-schema', { signal })
}

export function approveCampaign(id: string, version: number): Promise<ApproveResponse> {
  return requestJson(`${campaignPath(id)}/approve`, {
    method: 'POST',
    body: JSON.stringify({ version }),
  })
}

/**
 * Saves the group builder's whole rule. 200: the recounted campaign. 422
 * validation_failed carries `fields` with paths into the rule; 409
 * not_editable after approval.
 */
export function updateSegment(id: string, rule: Rule): Promise<CampaignResponse> {
  return requestJson(`${campaignPath(id)}/segment`, { method: 'PUT', body: JSON.stringify(rule) })
}

/**
 * Saves edited copy through the server's validator. 200: the campaign, with
 * the version bumped. 422 validation_failed carries `fields` whose paths are
 * "sms", "email_subject" or "email_body".
 */
export function updateContent(id: string, content: Content): Promise<CampaignResponse> {
  return requestJson(`${campaignPath(id)}/content`, { method: 'PUT', body: JSON.stringify(content) })
}

/** The copy rendered for up to `n` real recipients (409 while there is no segment or no copy yet). */
export function getPreview(id: string, n: number, signal?: AbortSignal): Promise<PreviewResponse> {
  return requestJson(`${campaignPath(id)}/preview?n=${encodeURIComponent(String(n))}`, { signal })
}

/** The progress stream's URL, for EventSource (docs/api.md, Progress stream). */
export function progressUrl(id: string): string {
  return `${BASE}${campaignPath(id)}/progress`
}

// ---- Content generation stream --------------------------------------------

export type ContentStreamEvent =
  | { type: typeof SSE_EVENTS.contentDelta; data: ContentDeltaEvent }
  | { type: typeof SSE_EVENTS.contentReset; data: ContentResetEvent }
  | { type: typeof SSE_EVENTS.contentDone; data: ContentDoneEvent }
  | { type: typeof SSE_EVENTS.contentError; data: ContentErrorEvent }

const CONTENT_EVENTS: ReadonlySet<string> = new Set([
  SSE_EVENTS.contentDelta,
  SSE_EVENTS.contentReset,
  SSE_EVENTS.contentDone,
  SSE_EVENTS.contentError,
])

/**
 * Turns one raw SSE event into a typed content event; null for events this
 * client does not know (ignored, so the server can add events later).
 * Throws if a known event carries data that is not a JSON object.
 */
export function toContentEvent(name: string, data: string): ContentStreamEvent | null {
  if (!CONTENT_EVENTS.has(name)) return null
  const parsed: unknown = JSON.parse(data)
  if (typeof parsed !== 'object' || parsed === null) {
    throw new Error(`${name}: expected a JSON object`)
  }
  return { type: name, data: parsed } as ContentStreamEvent
}

/**
 * POSTs to the content generation endpoint and calls onEvent for each event
 * as it arrives. Rejects with ApiError when the server answers with a JSON
 * error before the stream starts (404, 409), or when the stream ends without
 * content.done or content.error. Aborting the signal disconnects, which
 * cancels the generation on the server.
 */
export async function streamContent(
  id: string,
  onEvent: (ev: ContentStreamEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const res = await send(`${campaignPath(id)}/content/generate`, {
    method: 'POST',
    headers: { Accept: 'text/event-stream' },
    signal,
  })
  const type = res.headers.get('Content-Type') ?? ''
  if (!type.startsWith('text/event-stream') || res.body === null) {
    throw new ApiError(res.status, {
      code: 'internal',
      message: 'The server did not answer with an event stream.',
    })
  }
  let finished = false
  await readSseStream(
    res.body,
    (raw) => {
      const ev = toContentEvent(raw.event, raw.data)
      if (ev === null) return
      if (ev.type === SSE_EVENTS.contentDone || ev.type === SSE_EVENTS.contentError) {
        finished = true
      }
      onEvent(ev)
    },
    signal,
  )
  if (!finished) {
    throw new ApiError(0, {
      code: 'internal',
      message: 'The connection closed before the copy was finished. Please try again.',
    })
  }
}
