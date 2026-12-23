// The segment schema (GET /api/segment-schema): the labels the segment card
// shows and, later, the options the group builder offers. It changes only
// with a server release, so it is loaded once per page and shared. A failed
// load is not cached: the next load() tries again.

import { reactive } from 'vue'
import { getSegmentSchema, toErrorBody } from '../api/client.ts'
import type { ErrorBody, SegmentSchema } from '../api/types.ts'

export interface SchemaState {
  schema: SegmentSchema | null
  loading: boolean
  error: ErrorBody | null
}

export interface SchemaLoader {
  state: SchemaState
  /** Resolves when the schema is loaded or the load failed; never rejects. */
  load: () => Promise<void>
}

export function createSchemaLoader(fetchSchema: () => Promise<SegmentSchema>): SchemaLoader {
  const state = reactive<SchemaState>({ schema: null, loading: false, error: null })
  let inflight: Promise<void> | null = null

  function load(): Promise<void> {
    if (state.schema !== null) return Promise.resolve()
    if (inflight !== null) return inflight
    state.loading = true
    state.error = null
    inflight = fetchSchema()
      .then((schema) => {
        state.schema = schema
      })
      .catch((err: unknown) => {
        state.error = toErrorBody(err)
      })
      .finally(() => {
        state.loading = false
        inflight = null
      })
    return inflight
  }

  return { state, load }
}

const shared = createSchemaLoader(() => getSegmentSchema())

export function useSegmentSchema(): SchemaLoader {
  return shared
}
