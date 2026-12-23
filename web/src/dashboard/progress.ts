// Folds progress stream events into the dashboard's per-channel counters.
// Each `progress` event is a full snapshot (docs/api.md, Progress stream), so
// the latest one replaces the previous; nothing is summed across events.

import type { Channel, ChannelProgress, ProgressResponse } from '../api/types.ts'

export interface ProgressState {
  snapshot: ProgressResponse | null
  /** progress.end arrived: the campaign is complete and the stream is over */
  ended: boolean
}

export type ProgressEvent = { type: 'progress'; data: ProgressResponse } | { type: 'progress.end' }

export function initialProgressState(): ProgressState {
  return { snapshot: null, ended: false }
}

export function reduceProgress(state: ProgressState, ev: ProgressEvent): ProgressState {
  if (state.ended) return state
  if (ev.type === 'progress.end') return { ...state, ended: true }
  // Snapshots carry their time; never let an older one overwrite a newer one.
  const prev = state.snapshot
  if (prev !== null && Date.parse(ev.data.at) < Date.parse(prev.at)) return state
  return { ...state, snapshot: ev.data }
}

/** What one channel card shows. "skipped" is the API's `dropped`. */
export interface ChannelSummary {
  channel: Channel
  total: number
  /** queued or sending right now */
  pending: number
  sent: number
  retrying: number
  failed: number
  skipped: number
  /** messages in a final state (sent, failed, skipped) */
  finished: number
  /** finished / total, 0..1; 1 for an empty channel */
  fraction: number
  /** messages per second over the last 5 s */
  perSecond: number
}

export function summarize(cp: ChannelProgress): ChannelSummary {
  const finished = cp.sent + cp.failed + cp.dropped
  return {
    channel: cp.channel,
    total: cp.total,
    pending: cp.queued + cp.sending,
    sent: cp.sent,
    retrying: cp.retrying,
    failed: cp.failed,
    skipped: cp.dropped,
    finished,
    fraction: cp.total === 0 ? 1 : Math.min(1, finished / cp.total),
    perSecond: cp.sent_last_5s / 5,
  }
}

const CHANNEL_ORDER: Channel[] = ['sms', 'email']

/** One summary per channel, SMS first; a channel missing from the snapshot counts as empty. */
export function channelSummaries(snapshot: ProgressResponse | null): ChannelSummary[] {
  return CHANNEL_ORDER.map((channel) => {
    const cp = snapshot?.channels.find((c) => c.channel === channel)
    return summarize(
      cp ?? {
        channel,
        total: 0,
        queued: 0,
        sending: 0,
        retrying: 0,
        sent: 0,
        failed: 0,
        dropped: 0,
        sent_last_5s: 0,
      },
    )
  })
}
