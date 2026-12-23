// Folds content generation events into what the copy cards show.
// Pure, so the recorded streams in contracts/fixtures/sse can drive it in tests.

import type {
  CampaignResponse,
  ContentField,
  ContentResetEvent,
  ErrorBody,
} from '../api/types.ts'
import type { ContentStreamEvent } from '../api/client.ts'

export type ContentText = Record<ContentField, string>

export interface ContentStreamState {
  /** the attempt being streamed; 0 before the first event */
  attempt: number
  /** the text streamed so far for the current attempt */
  text: ContentText
  /** every reset so far: why earlier attempts were thrown away */
  resets: ContentResetEvent[]
  /** set by content.done: the saved campaign */
  done: CampaignResponse | null
  /** set by content.error */
  error: ErrorBody | null
}

export const emptyText = (): ContentText => ({ sms: '', email_subject: '', email_body: '' })

export function initialContentState(): ContentStreamState {
  return { attempt: 0, text: emptyText(), resets: [], done: null, error: null }
}

/** True once the stream has ended with content.done or content.error. */
export function isFinished(s: ContentStreamState): boolean {
  return s.done !== null || s.error !== null
}

export function reduceContent(
  state: ContentStreamState,
  ev: ContentStreamEvent,
): ContentStreamState {
  // The protocol ends with exactly one done or error; ignore anything after.
  if (isFinished(state)) return state
  switch (ev.type) {
    case 'content.delta': {
      const { attempt, field, text } = ev.data
      if (attempt < state.attempt) return state // a late delta from a discarded attempt
      // A newer attempt without a reset should not happen; start it clean anyway.
      const base = attempt > state.attempt ? emptyText() : state.text
      if (!(field in base)) return state // an unknown field: show nothing rather than guess
      return { ...state, attempt, text: { ...base, [field]: base[field] + text } }
    }
    case 'content.reset':
      return {
        ...state,
        attempt: ev.data.attempt,
        text: emptyText(),
        resets: [...state.resets, ev.data],
      }
    case 'content.done': {
      const content = ev.data.campaign.content
      return {
        ...state,
        // Show what was saved, which is the source of truth, not our concatenation.
        text: content ? { ...content } : state.text,
        done: ev.data.campaign,
      }
    }
    case 'content.error':
      return { ...state, error: ev.data }
  }
}
