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
  getPreview,
  isAbortError,
  streamContent,
  toErrorBody,
  updateContent,
  updateSegment,
} from '../api/client.ts'
import type {
  ApproveResponse,
  CampaignResponse,
  Content,
  ErrorBody,
  PreviewResponse,
  Rule,
} from '../api/types.ts'
import { describeChanges } from './changes.ts'
import { initialContentState, reduceContent, type ContentStreamState } from './contentStream.ts'

interface Step {
  loading: boolean
  error: ErrorBody | null
}

const idle = (): Step => ({ loading: false, error: null })

/** How many recipients the preview renders. */
export const PREVIEW_SAMPLES = 3

/** An approval refused because the campaign changed after it was reviewed. */
export interface ApproveConflict {
  /** the version the marketer approved */
  reviewed: number
  /** the version the server has now, already loaded on screen */
  current: number
  /** what differs, in words (describeChanges) */
  changes: string[]
}

interface ComposerState {
  campaign: CampaignResponse | null
  load: Step
  create: Step
  segment: Step
  /** saving the group builder's rule (PUT …/segment); error.fields are the 422 field errors */
  segmentSave: Step
  content: Step & { stream: ContentStreamState | null }
  /** saving edited copy (PUT …/content); error.fields are the 422 field errors */
  contentSave: Step
  /** the copy rendered for sample recipients; `data` is kept while a refresh loads */
  preview: Step & { data: PreviewResponse | null; version: number | null }
  approve: Step & { result: ApproveResponse | null; conflict: ApproveConflict | null }
}

const state = reactive<ComposerState>({
  campaign: null,
  load: idle(),
  create: idle(),
  segment: idle(),
  segmentSave: idle(),
  content: { ...idle(), stream: null },
  contentSave: idle(),
  preview: { ...idle(), data: null, version: null },
  approve: { ...idle(), result: null, conflict: null },
})

let contentAbort: AbortController | null = null
let loadAbort: AbortController | null = null
let previewAbort: AbortController | null = null
/** bumped by reset(): results of requests started before it are dropped */
let generation = 0

function busy(): boolean {
  return (
    state.create.loading ||
    state.segment.loading ||
    state.segmentSave.loading ||
    state.content.loading ||
    state.contentSave.loading ||
    state.approve.loading
  )
}

/** Cancels whatever is in flight and starts an empty composer. */
function reset() {
  generation++
  contentAbort?.abort()
  contentAbort = null
  loadAbort?.abort()
  loadAbort = null
  previewAbort?.abort()
  previewAbort = null
  state.campaign = null
  state.load = idle()
  state.create = idle()
  state.segment = idle()
  state.segmentSave = idle()
  state.content = { ...idle(), stream: null }
  state.contentSave = idle()
  state.preview = { ...idle(), data: null, version: null }
  state.approve = { ...idle(), result: null, conflict: null }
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
      if (force) state.approve = { ...idle(), result: null, conflict: null }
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
 * Approves `version`, the one the marketer reviewed (the button shows it).
 * Safe to call twice: a second call while the first is in flight does
 * nothing, and the server answers a repeated approval of the same version
 * with the same body.
 *
 * On version_conflict nothing was approved: the current campaign is loaded
 * and `approve.conflict` says what changed since the review.
 */
async function approve(version?: number): Promise<ApproveResponse | null> {
  const c = state.campaign
  if (c === null || state.approve.loading || state.approve.result !== null) return null
  const reviewed = version ?? c.version
  const gen = generation
  state.approve = { loading: true, error: null, result: null, conflict: null }
  try {
    const result = await approveCampaign(c.id, reviewed)
    if (gen !== generation) return null
    state.approve = { loading: false, error: null, result, conflict: null }
    return result
  } catch (err) {
    if (gen !== generation) return null
    const error = toErrorBody(err)
    if (error.code === 'version_conflict') {
      await reloadAfterConflict(c, reviewed, error, gen)
    } else {
      state.approve = { loading: false, error, result: null, conflict: null }
    }
    return null
  }
}

/** Keeps approve.loading set until the fresh campaign is in, so a click cannot slip in between. */
async function reloadAfterConflict(before: CampaignResponse, reviewed: number, error: ErrorBody, gen: number) {
  try {
    const fresh = await getCampaign(before.id)
    if (gen !== generation) return
    state.campaign = fresh
    state.approve = {
      loading: false,
      error,
      result: null,
      conflict: { reviewed, current: fresh.version, changes: describeChanges(before, fresh) },
    }
  } catch {
    if (gen !== generation) return
    // The reload failed: the error stays, and its retry reloads.
    state.approve = { loading: false, error, result: null, conflict: null }
  }
}

/** Replaces the campaign with the server's answer to an edit; what was said about the old version no longer applies. */
function adoptEdit(updated: CampaignResponse) {
  state.campaign = updated
  state.approve = { ...idle(), result: null, conflict: null }
  state.segment = idle()
}

/**
 * Saves the group builder's rule. True on success (the campaign, recounted,
 * replaces the old one). On 422 the field errors are in segmentSave.error.
 */
async function saveSegment(rule: Rule): Promise<boolean> {
  const c = state.campaign
  if (c === null || busy()) return false
  const gen = generation
  state.segmentSave = { loading: true, error: null }
  try {
    const updated = await updateSegment(c.id, rule)
    if (gen !== generation) return false
    adoptEdit(updated)
    state.segmentSave = idle()
    return true
  } catch (err) {
    if (gen !== generation) return false
    state.segmentSave = { loading: false, error: toErrorBody(err) }
    return false
  }
}

/** Saves edited copy. True on success; on 422 the field errors are in contentSave.error. */
async function saveContent(content: Content): Promise<boolean> {
  const c = state.campaign
  if (c === null || busy()) return false
  const gen = generation
  state.contentSave = { loading: true, error: null }
  try {
    const updated = await updateContent(c.id, content)
    if (gen !== generation) return false
    adoptEdit(updated)
    state.content.stream = null // the saved copy shows, not the last stream
    state.content.error = null
    state.contentSave = idle()
    return true
  } catch (err) {
    if (gen !== generation) return false
    state.contentSave = { loading: false, error: toErrorBody(err) }
    return false
  }
}

function clearSegmentSaveError() {
  if (!state.segmentSave.loading) state.segmentSave = idle()
}

function clearContentSaveError() {
  if (!state.contentSave.loading) state.contentSave = idle()
}

/**
 * Renders the saved copy for sample recipients. A refresh replaces an
 * earlier one in flight; the old preview stays on screen (marked loading)
 * until the new one arrives.
 */
async function loadPreview() {
  const c = state.campaign
  if (c === null || c.segment === null || c.content === null) {
    clearPreview()
    return
  }
  previewAbort?.abort()
  const ctrl = new AbortController()
  previewAbort = ctrl
  const gen = generation
  state.preview = { loading: true, error: null, data: state.preview.data, version: state.preview.version }
  try {
    const data = await getPreview(c.id, PREVIEW_SAMPLES, ctrl.signal)
    if (gen !== generation || ctrl.signal.aborted) return
    state.preview = { loading: false, error: null, data, version: c.version }
  } catch (err) {
    if (isAbortError(err) || gen !== generation || ctrl.signal.aborted) return
    state.preview = { loading: false, error: toErrorBody(err), data: null, version: null }
  } finally {
    if (previewAbort === ctrl) previewAbort = null
  }
}

function clearPreview() {
  previewAbort?.abort()
  previewAbort = null
  state.preview = { ...idle(), data: null, version: null }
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
    saveSegment,
    saveContent,
    clearSegmentSaveError,
    clearContentSaveError,
    loadPreview,
    clearPreview,
    approve,
  }
}
