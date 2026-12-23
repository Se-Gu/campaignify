// Opens the progress stream with EventSource (docs/api.md, architecture §10).
// EventSource reconnects by itself after a dropped connection, and the server
// starts every connection with a full snapshot, so a reconnect loses nothing.
// The stream must be closed on progress.end, or the browser reconnects to a
// finished campaign forever.

import { onBeforeUnmount, ref, shallowRef, watch, type Ref } from 'vue'
import { progressUrl } from '../api/client.ts'
import { SSE_EVENTS, type ProgressResponse } from '../api/types.ts'
import { initialProgressState, reduceProgress, type ProgressState } from './progress.ts'

export type ConnectionState = 'connecting' | 'open' | 'reconnecting' | 'closed' | 'failed'

export function useProgress(id: Ref<string>) {
  const state = shallowRef<ProgressState>(initialProgressState())
  const connection = ref<ConnectionState>('connecting')
  const error = ref<string | null>(null)
  let source: EventSource | null = null

  function close() {
    source?.close()
    source = null
  }

  function fail(message: string) {
    close()
    connection.value = 'failed'
    error.value = message
  }

  function connect() {
    close()
    state.value = initialProgressState()
    connection.value = 'connecting'
    error.value = null

    const es = new EventSource(progressUrl(id.value))
    source = es
    es.onopen = () => {
      if (source === es) connection.value = 'open'
    }
    es.addEventListener(SSE_EVENTS.progress, (e) => {
      if (source !== es) return
      let data: ProgressResponse
      try {
        data = JSON.parse((e as MessageEvent<string>).data) as ProgressResponse
      } catch {
        fail('The server sent a progress update this page could not read.')
        return
      }
      connection.value = 'open'
      state.value = reduceProgress(state.value, { type: 'progress', data })
    })
    es.addEventListener(SSE_EVENTS.progressEnd, () => {
      if (source !== es) return
      state.value = reduceProgress(state.value, { type: 'progress.end' })
      close()
      connection.value = 'closed'
    })
    es.onerror = () => {
      if (source !== es) return
      // CLOSED means the browser gave up (e.g. a 404 or a non-SSE answer);
      // otherwise it is already reconnecting.
      if (es.readyState === EventSource.CLOSED) {
        fail('Lost the connection to the live status. The campaign may not exist, or the server is unreachable.')
      } else {
        connection.value = 'reconnecting'
      }
    }
  }

  watch(id, connect, { immediate: true })
  onBeforeUnmount(close)

  return { state, connection, error, retry: connect }
}
