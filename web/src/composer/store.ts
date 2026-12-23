// State and actions of the composer: brief → segment → streamed copy → approve.
//
// It lives at module level, not in the view, because creating a campaign moves
// the URL from /campaigns/new to /campaigns/:id while the segment is still
// being generated; whether the router reuses the view or mounts a new one,
// the work in flight and its result survive.

import { reactive } from 'vue'
import {
  approveCampaign,
  createCampaign,
  generateSegment,
  getCampaign,
  isAbortError,
  streamContent,
  toErrorBody,
} from '../api/client.ts'
import type { ApproveResponse, CampaignResponse, ErrorBody } from '../api/types.ts'
import { initialContentState, reduceContent, type ContentStreamState } from './contentStream.ts'

interface Step {
  loading: boolean
  error: ErrorBody | null
}

const idle = (): Step => ({ loading: false, error: null })

interface ComposerState {
  campaign: CampaignResponse | null
  load: Step
  create: Step
  segment: Step
  content: Step & { stream: ContentStreamState | null }
  approve: Step & { result: ApproveResponse | null }
}

const state = reactive<ComposerState>({
  campaign: null,
  load: idle(),
  create: idle(),
  segment: idle(),
  content: { ...idle(), stream: null },
  approve: { ...idle(), result: null },
})

let contentAbort: AbortController | null = null
let loadAbort: AbortController | null = null
/** bumped by reset(): results of requests started before it are dropped */
let generation = 0

function busy(): boolean {
  return state.create.loading || state.segment.loading || state.content.loading || state.approve.loading
}

/** Cancels whatever is in flight and starts an empty composer. */
function reset() {
  generation++
  contentAbort?.abort()
  contentAbort = null
  loadAbort?.abort()
  loadAbort = null
  state.campaign = null
  state.load = idle()
  state.create = idle()
  state.segment = idle()
  state.content = { ...idle(), stream: null }
  state.approve = { ...idle(), result: null }
}

/**
 * Shows campaign `id`. Keeps the one in memory while work on it is in
 * flight (the URL just changed under us); otherwise fetches it fresh, since
 * consent changes the counts on every read.
 */
async function loadCampaign(id: string, force = false) {
  if (!force && state.campaign?.id === id && busy()) return
  if (state.campaign?.id !== id) reset()
  const gen = generation
  loadAbort?.abort()
  const ctrl = new AbortController()
  loadAbort = ctrl
  state.load = { loading: true, error: null }
  try {
    const c = await getCampaign(id, ctrl.signal)
    if (gen !== generation || ctrl.signal.aborted) return
    // A generation that started meanwhile has the newer campaign.
    if (!busy()) {
      state.campaign = c
      // An approval error was about the version we had; this one is new.
      if (force) state.approve = { ...idle(), result: null }
    }
    state.load = idle()
  } catch (err) {
    if (isAbortError(err) || gen !== generation) return
    state.load = { loading: false, error: toErrorBody(err) }
  } finally {
    if (loadAbort === ctrl) loadAbort = null
  }
}

/**
 * Creates the campaign and starts generating its segment. Returns the new
 * campaign's id (so the view can move the URL to it), or null on failure.
 */
async function submitBrief(brief: string): Promise<string | null> {
  if (state.create.loading) return null
  reset()
  const gen = generation
  state.create = { loading: true, error: null }
  try {
    const c = await createCampaign(brief)
    if (gen !== generation) return null
    state.campaign = c
    state.create = idle()
    void runSegment()
    return c.id
  } catch (err) {
    if (gen !== generation) return null
    state.create = { loading: false, error: toErrorBody(err) }
    return null
  }
}

/** Generates (or regenerates) the segment; on success, streams the copy for it. */
async function runSegment() {
  const c = state.campaign
  if (c === null || state.segment.loading) return
  cancelContent() // copy for the old segment is no longer wanted
  const gen = generation
  state.segment = { loading: true, error: null }
  try {
    const updated = await generateSegment(c.id)
    if (gen !== generation) return
    state.campaign = updated
    state.segment = idle()
  } catch (err) {
    if (gen !== generation) return
    state.segment = { loading: false, error: toErrorBody(err) }
    return
  }
  // Copy is written for the validated segment (architecture §5).
  await runContent()
}

/** Streams the copy for the current segment, replacing any earlier stream. */
async function runContent() {
  const c = state.campaign
  if (c === null || c.segment === null) return
  contentAbort?.abort()
  const ctrl = new AbortController()
  contentAbort = ctrl
  const gen = generation
  state.content = { loading: true, error: null, stream: initialContentState() }
  try {
    await streamContent(
      c.id,
      (ev) => {
        if (gen !== generation || ctrl.signal.aborted) return
        const next = reduceContent(state.content.stream ?? initialContentState(), ev)
        state.content.stream = next
        if (ev.type === 'content.done') state.campaign = ev.data.campaign
      },
      ctrl.signal,
    )
    if (gen !== generation || ctrl.signal.aborted) return
    state.content.loading = false
  } catch (err) {
    if (isAbortError(err) || gen !== generation || ctrl.signal.aborted) return
    state.content.loading = false
    state.content.error = toErrorBody(err)
  } finally {
    if (contentAbort === ctrl) contentAbort = null
  }
}

/** Stops a copy stream; the server cancels the generation and saves nothing. */
function cancelContent() {
  if (contentAbort === null) return
  contentAbort.abort()
  contentAbort = null
  state.content.loading = false
}

/**
 * Approves the version on screen. Safe to call twice: a second call while the
 * first is in flight does nothing, and the server answers a repeated approval
 * of the same version with the same body.
 */
async function approve(): Promise<ApproveResponse | null> {
  const c = state.campaign
  if (c === null || state.approve.loading || state.approve.result !== null) return null
  const gen = generation
  state.approve = { loading: true, error: null, result: null }
  try {
    const result = await approveCampaign(c.id, c.version)
    if (gen !== generation) return null
    state.approve = { loading: false, error: null, result }
    return result
  } catch (err) {
    if (gen !== generation) return null
    state.approve = { loading: false, error: toErrorBody(err), result: null }
    return null
  }
}

export function useComposer() {
  return {
    // Read it in templates; change it only through the actions below.
    state,
    reset,
    loadCampaign,
    submitBrief,
    runSegment,
    runContent,
    cancelContent,
    approve,
  }
}
